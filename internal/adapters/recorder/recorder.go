// Package recorder captures the microphone with pw-record, which streams
// raw PCM to stdout. The level meter and the WAV file are built here.
package recorder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

const (
	// SampleRate is what every speech-to-text provider accepts; mono s16le.
	SampleRate = 24000
	// BytesPerSecond is the PCM byte rate at SampleRate (16-bit mono).
	BytesPerSecond = SampleRate * 2
	// minAudio rejects accidental taps.
	minAudio = 300 * time.Millisecond
	// meterChunk is the level window: 50 ms.
	meterChunk = BytesPerSecond / 20
)

// ErrTooShort reports a recording shorter than minAudio.
var ErrTooShort = errors.New("recording too short")

// PWRecord implements ports.Recorder.
type PWRecord struct {
	// Command overrides the capture command. It must write raw s16le mono
	// 24 kHz PCM to stdout and stop on SIGINT.
	Command     []string
	MaxDuration time.Duration
}

var _ ports.Recorder = PWRecord{}

func (p PWRecord) argv() []string {
	if len(p.Command) > 0 {
		return p.Command
	}
	return []string{"pw-record", "--raw", "--rate", fmt.Sprint(SampleRate), "--channels", "1", "--format", "s16", "--latency", "50ms", "-"}
}

// Start launches the capture at once.
func (p PWRecord) Start(ctx context.Context) (ports.Recording, error) {
	argv := p.argv()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr := &tail{}
	cmd.Stderr = stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", argv[0], err)
	}
	r := &recording{cmd: cmd, stderr: stderr, done: make(chan struct{}), started: time.Now()}
	go r.read(out)
	go r.supervise(ctx, p.MaxDuration)
	return r, nil
}

type recording struct {
	cmd     *exec.Cmd
	stderr  *tail
	started time.Time
	level   atomic.Uint64 // float64 bits
	done    chan struct{}

	mu       sync.Mutex
	pcm      []byte
	changed  *sync.Cond
	ended    bool
	readErr  error
	waitErr  error
	canceled bool
	stopOnce sync.Once
}

// read collects PCM until the recorder closes stdout, then reaps it.
func (r *recording) read(out io.Reader) {
	buf := make([]byte, meterChunk)
	for {
		n, err := io.ReadFull(out, buf)
		if n > 0 {
			r.level.Store(math.Float64bits(Level(buf[:n])))
			r.mu.Lock()
			r.pcm = append(r.pcm, buf[:n]...)
			if r.changed != nil {
				r.changed.Broadcast()
			}
			r.mu.Unlock()
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
				r.mu.Lock()
				r.readErr = err
				r.mu.Unlock()
			}
			break
		}
	}
	err := r.cmd.Wait()
	r.mu.Lock()
	r.waitErr = err
	r.ended = true
	if r.changed != nil {
		r.changed.Broadcast()
	}
	r.mu.Unlock()
	r.level.Store(0)
	close(r.done)
}

// supervise stops at the time limit and kills on ctx end.
func (r *recording) supervise(ctx context.Context, max time.Duration) {
	var limit <-chan time.Time
	if max > 0 {
		t := time.NewTimer(max)
		defer t.Stop()
		limit = t.C
	}
	select {
	case <-r.done:
	case <-limit:
		r.finish()
	case <-ctx.Done():
		r.Cancel()
	}
}

// finish asks the recorder to end (SIGINT) and kills it if it ignores that.
func (r *recording) finish() {
	r.signal(syscall.SIGINT)
	select {
	case <-r.done:
	case <-time.After(2 * time.Second):
		r.signal(syscall.SIGKILL)
		<-r.done
	}
}

// signal reaches the recorder's process group while it runs. Once reaped,
// its pid may belong to another process: checking done narrows that window
// to the moment between the reap and close(done).
func (r *recording) signal(sig syscall.Signal) {
	select {
	case <-r.done:
		return
	default:
	}
	if r.cmd.Process != nil {
		_ = syscall.Kill(-r.cmd.Process.Pid, sig)
	}
}

func (r *recording) Level() float64        { return math.Float64frombits(r.level.Load()) }
func (r *recording) Done() <-chan struct{} { return r.done }

// PCM returns an independent reader starting at the first captured sample.
func (r *recording) PCM() io.Reader {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed == nil {
		r.changed = sync.NewCond(&r.mu)
	}
	return &pcmReader{recording: r}
}

type pcmReader struct {
	recording *recording
	offset    int // protected by recording.mu
}

func (p *pcmReader) Read(b []byte) (int, error) {
	r := p.recording
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(b) == 0 {
		return 0, nil
	}
	for {
		if r.canceled {
			return 0, io.EOF
		}
		if p.offset < len(r.pcm) {
			n := copy(b, r.pcm[p.offset:])
			p.offset += n
			return n, nil
		}
		if r.ended {
			return 0, io.EOF
		}
		r.changed.Wait()
	}
}

func (r *recording) Cancel() {
	r.mu.Lock()
	r.canceled = true
	if r.changed != nil {
		r.changed.Broadcast()
	}
	r.mu.Unlock()
	r.signal(syscall.SIGKILL)
}

// Stop asks the recorder to finish (SIGINT), waits for the last samples and
// returns them as a WAV file.
func (r *recording) Stop() (domain.Audio, error) {
	r.stopOnce.Do(r.finish)
	<-r.done
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.canceled {
		return domain.Audio{}, domain.ErrCanceled
	}
	d := time.Duration(len(r.pcm)) * time.Second / BytesPerSecond
	if len(r.pcm) == 0 {
		if r.readErr != nil {
			return domain.Audio{}, r.readErr
		}
		if r.waitErr != nil {
			return domain.Audio{}, fmt.Errorf("recorder produced no audio (%v): %s", r.waitErr, r.stderr.String())
		}
		return domain.Audio{}, fmt.Errorf("recorder produced no audio: %s", r.stderr.String())
	}
	if d < minAudio {
		return domain.Audio{}, ErrTooShort
	}
	return domain.Audio{Data: WAV(r.pcm), Filename: "nefervox.wav", MIMEType: "audio/wav", Duration: d}, nil
}

// Level maps the RMS of s16le samples to [0, 1] on a -60..0 dBFS scale,
// which matches how loud speech looks.
func Level(pcm []byte) float64 {
	n := len(pcm) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < n; i++ {
		v := float64(int16(uint16(pcm[2*i])|uint16(pcm[2*i+1])<<8)) / 32768
		sum += v * v
	}
	rms := math.Sqrt(sum / float64(n))
	if rms <= 0 {
		return 0
	}
	db := 20 * math.Log10(rms)
	return min(1, max(0, (db+60)/60))
}

// WAV wraps mono s16le PCM at SampleRate in a RIFF header.
func WAV(pcm []byte) []byte {
	var b bytes.Buffer
	b.Grow(44 + len(pcm))
	le32 := func(v uint32) { b.Write([]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}) }
	le16 := func(v uint16) { b.Write([]byte{byte(v), byte(v >> 8)}) }
	b.WriteString("RIFF")
	le32(uint32(36 + len(pcm)))
	b.WriteString("WAVEfmt ")
	le32(16)
	le16(1) // PCM
	le16(1) // mono
	le32(SampleRate)
	le32(BytesPerSecond)
	le16(2)  // block align
	le16(16) // bits
	b.WriteString("data")
	le32(uint32(len(pcm)))
	b.Write(pcm)
	return b.Bytes()
}

// tail keeps the last 512 bytes of stderr for error messages.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 512 {
		t.buf = t.buf[len(t.buf)-512:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

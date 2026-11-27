package recorder

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestWAVHeader(t *testing.T) {
	w := WAV(make([]byte, 100))
	require.Len(t, w, 144)
	assert.Equal(t, "RIFF", string(w[:4]))
	assert.Equal(t, uint32(136), binary.LittleEndian.Uint32(w[4:]))
	assert.Equal(t, uint32(24000), binary.LittleEndian.Uint32(w[24:]))
	assert.Equal(t, uint32(48000), binary.LittleEndian.Uint32(w[28:]))
	assert.Equal(t, uint32(100), binary.LittleEndian.Uint32(w[40:]))
}

func TestLevel(t *testing.T) {
	assert.Zero(t, Level(make([]byte, 64)))
	loud := make([]byte, 64)
	for i := 0; i < 32; i++ {
		binary.LittleEndian.PutUint16(loud[2*i:], uint16(int16(32000)))
	}
	assert.InDelta(t, 1, Level(loud), 0.01)
}

// Real processes stand in for pw-record: the adapter's job is process
// handling (signals, reaping, stdout).

// A fake recorder that runs until it gets SIGINT.
func fake() PWRecord {
	return PWRecord{Command: []string{"sh", "-c", "trap 'exit 0' INT; while :; do sleep 0.05; done"}}
}

func TestStopReturnsWAV(t *testing.T) {
	rec, err := PWRecord{Command: []string{"head", "-c", "48000", "/dev/zero"}}.Start(context.Background())
	require.NoError(t, err)
	<-rec.Done()
	a, err := rec.Stop()
	require.NoError(t, err)
	assert.Equal(t, time.Second, a.Duration)
	assert.Equal(t, 44+48000, len(a.Data))
}

func TestStopEndsRunningRecorder(t *testing.T) {
	rec, err := fake().Start(context.Background())
	require.NoError(t, err)
	_, _ = rec.Stop() // no audio: only ending matters here
	<-rec.Done()
}

func TestCancelDiscards(t *testing.T) {
	rec, err := fake().Start(context.Background())
	require.NoError(t, err)
	rec.Cancel()
	<-rec.Done()
	_, err = rec.Stop()
	assert.ErrorIs(t, err, domain.ErrCanceled)
}

func TestTooShort(t *testing.T) {
	rec, err := PWRecord{Command: []string{"head", "-c", "100", "/dev/zero"}}.Start(context.Background())
	require.NoError(t, err)
	<-rec.Done()
	_, err = rec.Stop()
	assert.ErrorIs(t, err, ErrTooShort)
}

// This fake emits known PCM, then stays alive until stopped.
func streamingFake() PWRecord {
	return PWRecord{Command: []string{"sh", "-c", fmt.Sprintf("trap 'exit 0' INT; head -c %d /dev/zero; while :; do sleep 0.05; done", domain.BytesPerSecond)}}
}

func TestPCMLiveIndependentReaders(t *testing.T) {
	rec, err := streamingFake().Start(context.Background())
	require.NoError(t, err)
	t.Cleanup(rec.Cancel)
	_ = rec.PCM() // An unread reader must not apply backpressure.
	first := rec.PCM()
	prefix := make([]byte, domain.BytesPerSecond)
	n, err := io.ReadFull(first, prefix)
	require.NoError(t, err)
	require.Equal(t, len(prefix), n) // Received while capture is still running.
	select {
	case <-rec.Done():
		t.Fatal("capture ended before Stop")
	default:
	}
	late := rec.PCM()
	type result struct {
		data []byte
		err  error
	}
	results := make(chan result, 2)
	for _, reader := range []io.Reader{first, late} {
		go func(reader io.Reader) { b, err := io.ReadAll(reader); results <- result{b, err} }(reader)
	}
	audio, err := rec.Stop()
	require.NoError(t, err)
	// Real process I/O (the recorder spawns a command), outside synctest:
	// the reads must reach EOF; the go test timeout catches a hang.
	for range 2 {
		got := <-results
		require.NoError(t, got.err)
		if len(got.data) == 0 {
			assert.Equal(t, audio.Data[44:], prefix)
		} else {
			assert.Equal(t, audio.Data[44:], got.data)
		}
	}
	b, err := io.ReadAll(rec.PCM())
	require.NoError(t, err)
	assert.Equal(t, audio.Data[44:], b)
}

func TestPCMEnd(t *testing.T) {
	for _, end := range []string{"cancel", "limit", "error"} {
		t.Run(end, func(t *testing.T) {
			p := fake()
			if end == "limit" {
				p.MaxDuration = 50 * time.Millisecond
			}
			if end == "error" {
				p.Command = []string{"sh", "-c", "exit 1"}
			}
			rec, err := p.Start(context.Background())
			require.NoError(t, err)
			t.Cleanup(rec.Cancel)
			reader := rec.PCM()
			result := make(chan error, 1)
			go func() { _, err := reader.Read(make([]byte, 1)); result <- err }()
			if end == "cancel" {
				rec.Cancel()
			}
			// Real process I/O (the recorder spawns a command), outside synctest:
			// the reader must wake at the end; the go test timeout catches a hang.
			require.ErrorIs(t, <-result, io.EOF)
			<-rec.Done()
		})
	}
}

func TestPCMCancelDiscardsBufferedAudio(t *testing.T) {
	rec, err := streamingFake().Start(context.Background())
	require.NoError(t, err)
	t.Cleanup(rec.Cancel)
	_, err = io.ReadFull(rec.PCM(), make([]byte, domain.BytesPerSecond))
	require.NoError(t, err)
	unread := rec.PCM()
	rec.Cancel()
	n, err := unread.Read(make([]byte, 1))
	assert.Zero(t, n)
	assert.ErrorIs(t, err, io.EOF)
	<-rec.Done()
}

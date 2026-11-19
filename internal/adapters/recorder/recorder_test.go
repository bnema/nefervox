package recorder

import (
	"context"
	"encoding/binary"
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
	assert.Equal(t, uint32(SampleRate), binary.LittleEndian.Uint32(w[24:]))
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
	rec, err := PWRecord{Command: []string{"head", "-c", "32000", "/dev/zero"}}.Start(context.Background())
	require.NoError(t, err)
	<-rec.Done()
	a, err := rec.Stop()
	require.NoError(t, err)
	assert.Equal(t, time.Second, a.Duration)
	assert.Equal(t, 44+32000, len(a.Data))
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

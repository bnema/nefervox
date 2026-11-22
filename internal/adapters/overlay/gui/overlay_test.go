package gui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

// Without a compositor run fails at Connect; Show must still never block,
// Close must return and Err must report the connect error.
func TestStartWithoutCompositor(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	o := Start(Options{})
	shown := make(chan struct{})
	go func() {
		defer close(shown)
		for range 20 { // more than the 8 buffered views
			o.Show(domain.View{Phase: domain.PhaseRecording})
		}
	}()
	select {
	case <-shown:
	case <-time.After(5 * time.Second):
		t.Fatal("Show blocked")
	}

	// Err waits for run to exit; Close before that would cancel Connect,
	// which is not an error.
	require.ErrorContains(t, o.Err(), "overlay: connect")

	closed := make(chan error, 1)
	go func() { closed <- o.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Close blocked")
	}
	require.ErrorContains(t, o.Err(), "overlay: connect")
	o.Show(domain.View{Phase: domain.PhaseRecording}) // still never blocks
}

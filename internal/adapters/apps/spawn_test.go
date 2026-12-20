package apps

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLaunchEnv(t *testing.T) {
	env := []string{"XDG_RUNTIME_DIR=/isolated", "XDG_DATA_HOME=/isolated/share", "WAYLAND_DISPLAY=old", "WAYLAND_DISPLAY=other", "WAYLAND_SOCKET=3"}
	require.Equal(t, []string{"XDG_RUNTIME_DIR=/isolated", "XDG_DATA_HOME=/isolated/share", "WAYLAND_DISPLAY=/isolated/wayland"}, launchEnv(env, "/isolated/wayland"))
}

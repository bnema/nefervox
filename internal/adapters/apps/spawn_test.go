package apps

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLaunchEnv(t *testing.T) {
	allowed := []string{"HOME=/isolated", "XDG_RUNTIME_DIR=/isolated", "XDG_DATA_HOME=/isolated/share", "GTK_THEME=Adwaita", "QT_QPA_PLATFORM=wayland", "LC_MESSAGES=C", "DBUS_SESSION_BUS_ADDRESS=unix:path=/isolated/bus"}
	env := append(append([]string{}, allowed...),
		"WAYLAND_DISPLAY=old", "WAYLAND_DISPLAY=other", "WAYLAND_SOCKET=3", "DISPLAY=:0",
		"SSH_AUTH_SOCK=private", "LD_PRELOAD=private", "QT_PLUGIN_PATH=private", "CUSTOM=private",
		"OPENAI_API_KEY=private", "LC_TOKEN=private", "LC_secret=private", "LC_PASSWORD=private", "LC_CREDENTIAL=private")
	require.Equal(t, append(allowed, "WAYLAND_DISPLAY=/isolated/wayland"), launchEnv(env, "/isolated/wayland", "LC_CREDENTIAL"))
}

//go:build e2e && unix

package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"bnema.dev/libnefer/session"
	"bnema.dev/nefervox/internal/adapters/apps"
	"bnema.dev/nefervox/internal/adapters/desktop"
	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestDesktopLaunch(t *testing.T) {
	bin := requireTools(t)
	foot, err := exec.LookPath("foot")
	require.NoError(t, err)
	isolate(t)
	dataHome, dataDirs := t.TempDir(), t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_DATA_DIRS", dataDirs)
	t.Setenv("DISPLAY", "")
	require.NoError(t, os.Unsetenv("DISPLAY"))
	t.Setenv("WAYLAND_SOCKET", "")
	before := roots(t)
	t.Cleanup(func() { require.Empty(t, newRoots(t, before), "leaked session roots") })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := session.Start(ctx, session.Options{Bin: bin, Size: "1024x640", TTL: time.Minute})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	display := waylandSocket(t, s.RuntimeDir)
	require.True(t, filepath.IsAbs(display))
	c, err := s.Dial(ctx)
	require.NoError(t, err)
	defer c.Close()
	st, err := c.State(ctx)
	require.NoError(t, err)
	require.Empty(t, st.Windows)

	// The fixture verifies the actual child environment before it can exec foot.
	// The script's evidence file is independent of the child's null stdout.
	require.NoError(t, os.WriteFile(filepath.Join(dataHome, "expected"), []byte(fmt.Sprintf("%s\n%s\n%s\n%s\n", display, foot, dataHome, dataDirs)), 0600))
	const probe = `#!/bin/sh
set -eu
{
 IFS= read -r TEST_LAUNCH_DISPLAY
 IFS= read -r TEST_LAUNCH_FOOT
 IFS= read -r TEST_LAUNCH_DATA_HOME
 IFS= read -r TEST_LAUNCH_DATA_DIRS
} < expected
[ "$WAYLAND_DISPLAY" = "$TEST_LAUNCH_DISPLAY" ]
[ -S "$WAYLAND_DISPLAY" ]
[ "${DISPLAY+x}" != x ]
[ "${WAYLAND_SOCKET+x}" != x ]
[ /proc/self/fd/1 -ef /dev/null ]
[ "$XDG_DATA_HOME" = "$TEST_LAUNCH_DATA_HOME" ]
[ "$XDG_DATA_DIRS" = "$TEST_LAUNCH_DATA_DIRS" ]
printf 'WAYLAND_DISPLAY=%s\nDISPLAY=unset\nstdout=/dev/null\n' "$WAYLAND_DISPLAY" > child-env
exec "$TEST_LAUNCH_FOOT" --app-id=nefervox-launch-test
`
	require.NoError(t, os.WriteFile(filepath.Join(dataHome, "probe"), []byte(probe), 0600))
	dir := filepath.Join(dataHome, "applications")
	require.NoError(t, os.Mkdir(dir, 0700))
	entry := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=Isolated Foot\nStartupWMClass=nefervox-launch-test\nExec=/bin/sh probe\nPath=%s\n", dataHome)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test-foot.desktop"), []byte(entry), 0600))
	ex := desktop.Executors{Opts: desktop.Options{
		Hands: "yolo", Display: display, NeferWL: desktop.NeferWLOptions{SessionID: s.ID, RuntimeDir: s.RuntimeDir},
		Apps: apps.Options{DataDirs: []string{dataHome, dataDirs}, AllowTerminals: true},
	}}
	x, err := ex.Open(ctx, false)
	require.NoError(t, err)
	defer func() { require.NoError(t, x.Close()) }()
	require.Contains(t, x.Brief(), "Apps you can launch:\ntest-foot.desktop: Isolated Foot\n")
	a := domain.Action{Tool: domain.ToolLaunch, App: "test-foot.desktop"}
	_, ask := x.Authorize(a)
	require.False(t, ask)
	result, runErr := x.Run(ctx, a)
	evidence, err := os.ReadFile(filepath.Join(dataHome, "child-env"))
	require.NoError(t, err, "child environment preflight")
	require.Equal(t, "WAYLAND_DISPLAY="+display+"\nDISPLAY=unset\nstdout=/dev/null\n", string(evidence))
	require.NoError(t, runErr)
	require.Contains(t, result.Text, "launched Isolated Foot")
	require.NotContains(t, result.Text, "no new window")
	st, err = c.State(ctx)
	require.NoError(t, err)
	require.Len(t, st.Windows, 1)
	require.Equal(t, st.Windows[0].ID, st.FocusedID())
	require.NoError(t, x.LossErr())
}

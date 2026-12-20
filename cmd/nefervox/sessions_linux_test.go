package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func TestSessionsCLIInteractiveRemoveAll(t *testing.T) {
	for _, tc := range []struct {
		answer string
		remove bool
	}{{"\n", false}, {"y\n", true}} {
		t.Run(tc.answer, func(t *testing.T) {
			master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
			if err != nil {
				t.Skipf("no PTY: %v", err)
			}
			defer master.Close()
			fd := int(master.Fd())
			if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
				t.Skipf("cannot unlock PTY: %v", err)
			}
			n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
			require.NoError(t, err)
			in, err := os.OpenFile(filepath.Join("/dev/pts", fmt.Sprint(n)), os.O_RDWR|unix.O_NOCTTY, 0)
			if err != nil {
				t.Skipf("no PTY slave: %v", err)
			}
			defer in.Close()
			require.True(t, term.IsTerminal(int(in.Fd())))
			state := t.TempDir()
			t.Setenv("XDG_STATE_HOME", state)
			path := filepath.Join(state, "nefervox", "sessions", "20261220-120000-000001.jsonl")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, nil, 0o600))
			_, err = io.WriteString(master, tc.answer)
			require.NoError(t, err)
			var prompt bytes.Buffer
			require.NoError(t, runSessions(zerowrap.Logger{}, 24*time.Hour, []string{"rm", "--all"}, in, io.Discard, &prompt))
			require.Contains(t, prompt.String(), "[y/N]")
			if tc.remove {
				require.NoFileExists(t, path)
			} else {
				require.FileExists(t, path)
			}
		})
	}
}

package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/zerowrap"
	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"bnema.dev/nefervox/internal/adapters/config"
	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
)

func TestParseAgentArgs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		mode domain.CommandMode
		text string
		err  bool
	}{
		{[]string{"tidy this"}, domain.ModeHeadless, "tidy this", false},
		{[]string{"--desktop", "move firefox here"}, domain.ModeDesktop, "move firefox here", false},
		{nil, domain.ModeNone, "", true},
		{[]string{"--desktop"}, domain.ModeNone, "", true},
		{[]string{"a", "b"}, domain.ModeNone, "", true},
		{[]string{"--desktop", "a", "b"}, domain.ModeNone, "", true},
		{[]string{"--headless", "a"}, domain.ModeNone, "", true},
		{[]string{"a", "--desktop"}, domain.ModeNone, "", true},
	} {
		mode, text, err := parseAgentArgs(tc.args)
		if tc.err {
			require.ErrorIs(t, err, errAgentUsage, "%q", tc.args)
			continue
		}
		require.NoError(t, err, "%q", tc.args)
		require.Equal(t, tc.mode, mode)
		require.Equal(t, tc.text, text)
	}
}

func TestAgentSubcommandModes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		mode     domain.CommandMode
		terminal bool
		want     agentOptions // Confirm compared by presence.
	}{
		{"headless", []string{"agent", "note"}, domain.ModeHeadless, true, agentOptions{}},
		{"desktop terminal", []string{"agent", "--desktop", "note"}, domain.ModeDesktop, true, agentOptions{Confirm: ttyConfirmer{}}},
		{"desktop script", []string{"agent", "--desktop", "note"}, domain.ModeDesktop, false, agentOptions{Confirm: ttyConfirmer{}, NoVision: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			prev := stdioIsTerminal
			stdioIsTerminal = func() bool { return tc.terminal }
			t.Cleanup(func() { stdioIsTerminal = prev })
			sink := portsmocks.NewMockCommandSink(t)
			sink.EXPECT().Submit(mock.Anything, tc.mode, "note").Return(domain.CommandResult{Summary: "done"}, nil).Once()
			err := runWithAgent(zerowrap.Logger{}, tc.args, func(_ *config.Config, _ zerowrap.Logger, opts agentOptions) ports.CommandSink {
				require.Equal(t, tc.want.Confirm != nil, opts.Confirm != nil)
				require.Equal(t, tc.want.NoVision, opts.NoVision)
				return sink
			})
			require.NoError(t, err)
		})
	}
}

// Without a terminal the agent gets no vision, so the desktop tools offer no
// look; planner errors still come through.
func TestTextOnlyPlanner(t *testing.T) {
	planner := portsmocks.NewMockPlanner(t)
	planner.EXPECT().Check().Return(true, nil).Once()
	vision, err := textOnlyPlanner{planner}.Check()
	require.NoError(t, err)
	require.False(t, vision)
	for _, spec := range domain.DesktopTools().Specs(vision) {
		require.NotEqual(t, domain.ToolLook, spec.Name)
	}
	planner.EXPECT().Check().Return(true, domain.ErrCapabilityMissing).Once()
	_, err = textOnlyPlanner{planner}.Check()
	require.ErrorIs(t, err, domain.ErrCapabilityMissing)
}

// A pipe is not a terminal, and a missing /dev/tty is no terminal either.
func TestTTYConfirmerDeclinesWithoutTerminal(t *testing.T) {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })
	c := ttyConfirmer{open: func() (*os.File, error) { return r, nil }, isTerminal: term.IsTerminal}
	ok, err := c.Confirm(t.Context(), domain.ConfirmRequest{Prompt: "Close firefox?"})
	require.NoError(t, err)
	require.False(t, ok)

	c.open = func() (*os.File, error) { return nil, os.ErrNotExist } // no controlling terminal
	ok, err = c.Confirm(t.Context(), domain.ConfirmRequest{Prompt: "Close firefox?"})
	require.NoError(t, err)
	require.False(t, ok)
}

// terminal returns a confirmer reading a real pseudo-terminal opened like
// /dev/tty, and the user's end (the pty master).
func terminal(t *testing.T) (ttyConfirmer, *os.File) {
	t.Helper()
	user, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	skipWithoutPTY(t, err)
	t.Cleanup(func() { _ = user.Close() })
	raw, err := user.SyscallConn()
	require.NoError(t, err)
	var n int
	var ioctlErr error
	require.NoError(t, raw.Control(func(fd uintptr) {
		if ioctlErr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); ioctlErr == nil {
			n, ioctlErr = unix.IoctlGetInt(int(fd), unix.TIOCGPTN)
		}
	}))
	skipWithoutPTY(t, ioctlErr)
	path := "/dev/pts/" + strconv.Itoa(n)
	// Probe the slave, and keep it open: with no slave open, reads on the
	// master fail with EIO until Confirm opens its own.
	probe, err := os.OpenFile(path, os.O_RDWR, 0)
	skipWithoutPTY(t, err)
	t.Cleanup(func() { _ = probe.Close() })
	return ttyConfirmer{open: func() (*os.File, error) { return os.OpenFile(path, os.O_RDWR, 0) }, isTerminal: term.IsTerminal}, user
}

// skipWithoutPTY skips when the host has no usable pseudo-terminals, as in
// some containers.
func skipWithoutPTY(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENXIO) ||
		errors.Is(err, unix.ENODEV) || errors.Is(err, unix.EPERM) {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	require.NoError(t, err)
}

func TestTTYConfirmerAnswers(t *testing.T) {
	for answer, want := range map[string]bool{"y\n": true, "YES\n": true, "n\n": false, "\n": false, "": false} {
		t.Run(answer, func(t *testing.T) {
			c, user := terminal(t)
			type result struct {
				ok  bool
				err error
			}
			done := make(chan result, 1)
			go func() {
				ok, err := c.Confirm(t.Context(), domain.ConfirmRequest{Prompt: "Close firefox?"})
				done <- result{ok, err}
			}()
			prompt, err := bufio.NewReader(user).Peek(len("Close firefox? [y/N] "))
			require.NoError(t, err)
			require.Equal(t, "Close firefox? [y/N] ", string(prompt))
			if answer == "" {
				answer = "\x04" // ^D: end of input
			}
			_, err = user.WriteString(answer)
			require.NoError(t, err)
			got := <-done
			require.NoError(t, got.err)
			require.Equal(t, want, got.ok)
		})
	}
}

func TestTTYConfirmerCanceled(t *testing.T) {
	c, user := terminal(t)
	// Far beyond the test timeout: if Close did not end the read, the test
	// hangs instead of passing through the bound.
	c.joinTimeout = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := c.Confirm(ctx, domain.ConfirmRequest{Prompt: "Close firefox?"})
		done <- err
	}()
	_, err := bufio.NewReader(user).ReadString(' ')
	require.NoError(t, err)
	cancel()
	// Confirm returns once its reader goroutine has ended: Close must
	// interrupt the read, which fails if the terminal went blocking.
	require.ErrorIs(t, <-done, context.Canceled)
}

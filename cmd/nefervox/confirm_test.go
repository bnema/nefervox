package main

import (
	"bufio"
	"context"
	"log/slog"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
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
			err := runWithAgent(slog.New(slog.DiscardHandler), tc.args, func(_ *config.Config, _ *slog.Logger, opts agentOptions) ports.CommandSink {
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
	ok, err := c.Confirm(t.Context(), "Close firefox?")
	require.NoError(t, err)
	require.False(t, ok)

	c.open = func() (*os.File, error) { return nil, os.ErrNotExist } // no controlling terminal
	ok, err = c.Confirm(t.Context(), "Close firefox?")
	require.NoError(t, err)
	require.False(t, ok)
}

// terminal returns a confirmer reading a socket pair it treats as a
// terminal, and the user's end.
func terminal(t *testing.T) (ttyConfirmer, *os.File) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	require.NoError(t, err)
	tty, user := os.NewFile(uintptr(fds[0]), "tty"), os.NewFile(uintptr(fds[1]), "user")
	t.Cleanup(func() { _ = user.Close() })
	return ttyConfirmer{open: func() (*os.File, error) { return tty, nil }, isTerminal: func(int) bool { return true }}, user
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
				ok, err := c.Confirm(t.Context(), "Close firefox?")
				done <- result{ok, err}
			}()
			prompt, err := bufio.NewReader(user).Peek(len("Close firefox? [y/N] "))
			require.NoError(t, err)
			require.Equal(t, "Close firefox? [y/N] ", string(prompt))
			if answer == "" {
				require.NoError(t, syscall.Shutdown(int(user.Fd()), syscall.SHUT_WR)) // end of input
			} else {
				_, err = user.WriteString(answer)
				require.NoError(t, err)
			}
			got := <-done
			require.NoError(t, got.err)
			require.Equal(t, want, got.ok)
		})
	}
}

func TestTTYConfirmerCanceled(t *testing.T) {
	c, user := terminal(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := c.Confirm(ctx, "Close firefox?")
		done <- err
	}()
	_, err := bufio.NewReader(user).ReadString(' ')
	require.NoError(t, err)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}

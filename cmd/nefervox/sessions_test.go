package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/require"
)

func TestSessionsCLI(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	require.NoError(t, os.Mkdir(filepath.Join(cfg, "nefervox"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cfg, "nefervox", "config"), []byte("agent.session-retention = 24h\n"), 0o600))
	dir := filepath.Join(state, "nefervox", "sessions")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	now := time.Now().Truncate(time.Minute)
	seed := func(id string, at time.Time, text, title string) {
		f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		enc := json.NewEncoder(f)
		require.NoError(t, enc.Encode(domain.SessionEvent{Type: domain.SessionEventCommand, At: at, Mode: domain.ModeDesktop, Text: text}))
		require.NoError(t, enc.Encode(domain.SessionEvent{Type: domain.SessionEventTitle, At: at, Mode: domain.ModeDesktop, Title: title}))
		require.NoError(t, f.Close())
	}
	const old = "20200101-000000-000000"
	const newest = "20260101-000000-000014"
	long := strings.Repeat("é", 21000)
	for i := range 21 {
		seed(fmt.Sprintf("20260101-000000-%06x", i), now.Add(time.Duration(i-20)*time.Minute), long, "  A\r\n note\u2028 | title  ")
	}
	seed(old, now.Add(-48*time.Hour), "expired", "Expired")
	log := zerowrap.Logger{}
	list := stdout(t, func() error { return run(log, []string{"sessions"}) })
	lines := strings.Split(strings.TrimSuffix(list, "\n"), "\n")
	require.Len(t, lines, 20)
	require.Equal(t, newest+" | "+now.Local().Format("2006-01-02 15:04")+" | desktop | A note ｜ title", lines[0])
	require.True(t, strings.HasPrefix(lines[19], "20260101-000000-000001 | "))
	require.NoFileExists(t, filepath.Join(dir, old+".jsonl"))
	// Use a file instead of the stdout pipe helper for uncapped output.
	out, err := os.CreateTemp(t.TempDir(), "show")
	require.NoError(t, err)
	require.NoError(t, runSessions(log, 24*time.Hour, []string{"show", newest}, os.Stdin, out, os.Stderr))
	require.NoError(t, out.Close())
	raw, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	require.Equal(t, "> user: "+long+"\n", string(raw))
	for _, verb := range []string{"show", "rm"} {
		require.EqualError(t, run(log, []string{"sessions", verb, "../x"}), "invalid session ID")
	}
	require.ErrorIs(t, run(log, []string{"sessions", "rm", newest, "--yes"}), errSessionsUsage)
	require.NoError(t, run(log, []string{"sessions", "rm", newest}))
	require.NoFileExists(t, filepath.Join(dir, newest+".jsonl"))
	require.ErrorIs(t, run(log, []string{"sessions", "show", newest}), os.ErrNotExist)

	r, w, err := os.Pipe()
	require.NoError(t, err)
	defer r.Close()
	require.NoError(t, w.Close())
	require.EqualError(t, runSessions(log, 24*time.Hour, []string{"rm", "--all"}, r, os.Stdout, os.Stderr), "sessions rm --all requires a terminal or --yes")
	require.FileExists(t, filepath.Join(dir, "20260101-000000-000001.jsonl"))
	empty := filepath.Join(dir, "20260101-000000-ffffff.jsonl")
	unrelated := filepath.Join(dir, "unrelated.jsonl")
	for _, path := range []string{empty, unrelated} {
		require.NoError(t, os.WriteFile(path, nil, 0o600))
	}
	require.NoError(t, runSessions(log, 24*time.Hour, []string{"rm", "--all", "--yes"}, r, os.Stdout, os.Stderr))
	require.Empty(t, stdout(t, func() error { return run(log, []string{"sessions"}) }))
	require.NoFileExists(t, empty)
	require.FileExists(t, unrelated)
}

func TestSessionsCLIRejectsBeforeCreatingDirectory(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	in, err := os.Open(os.DevNull)
	require.NoError(t, err)
	defer in.Close()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"show", "../x"}, "invalid session ID"},
		{[]string{"rm", "../x"}, "invalid session ID"},
		{[]string{"rm", "--all"}, "sessions rm --all requires a terminal or --yes"},
	} {
		require.EqualError(t, runSessions(zerowrap.Logger{}, 24*time.Hour, tc.args, in, os.Stdout, os.Stderr), tc.want)
		_, err := os.Lstat(filepath.Join(state, "nefervox", "sessions"))
		require.ErrorIs(t, err, os.ErrNotExist)
	}
}

func TestSessionsCLIStripsTerminalControls(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := filepath.Join(state, "nefervox", "sessions")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	const id = "20261220-120000-000001"
	controls := "\x1b[31m\x1b]0;title\a\r"
	for r := rune(0x80); r <= 0x9f; r++ {
		controls += string(r)
	}
	now := time.Now()
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	enc := json.NewEncoder(f)
	for _, e := range []domain.SessionEvent{
		{Type: domain.SessionEventCommand, Text: "request " + controls},
		{Type: domain.SessionEventTool, Tool: "type_text", Args: "argument " + controls, Result: "result " + controls},
		{Type: domain.SessionEventFinish, Summary: "summary " + controls},
		{Type: domain.SessionEventTitle, Title: "session " + controls},
	} {
		e.At, e.Mode = now, domain.ModeDesktop
		require.NoError(t, enc.Encode(e))
	}
	require.NoError(t, f.Close())
	for _, tc := range []struct {
		args    []string
		markers []string
		lines   int
	}{
		{[]string{"sessions"}, []string{"session"}, 1},
		{[]string{"sessions", "show", id}, []string{"request", "argument", "result", "summary"}, 3},
	} {
		got := stdout(t, func() error { return run(zerowrap.Logger{}, tc.args) })
		require.Equal(t, tc.lines, strings.Count(got, "\n"))
		for _, marker := range tc.markers {
			require.Contains(t, got, marker)
		}
		for _, r := range got {
			if r != '\n' {
				require.False(t, unicode.IsControl(r), "control character %U", r)
			}
		}
	}
}

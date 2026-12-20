package sessions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/require"
)

var start = time.Date(2026, 12, 20, 12, 0, 0, 0, time.Local)

func store(t *testing.T, log zerowrap.Logger) *Store {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "sessions"), log)
	require.NoError(t, err)
	return s
}

func command(at time.Time, text string) domain.SessionEvent {
	return domain.SessionEvent{Type: domain.SessionEventCommand, At: at.UTC(), Mode: domain.ModeDesktop, Text: text}
}

func seed(t *testing.T, s *Store, id string, events ...domain.SessionEvent) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range events {
		require.NoError(t, enc.Encode(e))
	}
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, id+fileSuffix), buf.Bytes(), 0o600))
}

func TestOpen(t *testing.T) {
	const gap = 5 * time.Minute
	for _, tt := range []struct {
		name    string
		elapsed time.Duration
		mode    domain.CommandMode
		reuse   bool
	}{
		{"within gap", time.Minute, domain.ModeDesktop, true},
		{"at gap", gap, domain.ModeDesktop, true},
		{"past gap", gap + time.Nanosecond, domain.ModeDesktop, false},
		{"different mode", time.Minute, domain.ModeHeadless, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := store(t, zerowrap.Logger{})
			first, prior, err := s.Open(start, domain.ModeDesktop, gap)
			require.NoError(t, err)
			require.Empty(t, prior)
			require.Regexp(t, `^`+start.Format(idTimeLayout)+`-[a-f0-9]{6}$`, first.ID())
			event := command(start.Add(time.Minute), "first")
			require.NoError(t, first.Append(event))
			require.NoError(t, first.Close())
			for _, p := range []struct {
				path string
				perm os.FileMode
			}{{s.dir, 0o700}, {filepath.Join(s.dir, first.ID()+fileSuffix), 0o600}} {
				info, err := os.Stat(p.path)
				require.NoError(t, err)
				require.Equal(t, p.perm, info.Mode().Perm())
			}
			second, prior, err := s.Open(event.At.Add(tt.elapsed), tt.mode, gap)
			require.NoError(t, err)
			defer func() { require.NoError(t, second.Close()) }()
			if tt.reuse {
				require.Equal(t, first.ID(), second.ID())
				require.Equal(t, []domain.SessionEvent{event}, prior)
				require.NoError(t, second.Append(command(event.At.Add(tt.elapsed), "second")))
				got, err := s.Read(first.ID(), 0)
				require.NoError(t, err)
				require.Equal(t, "> user: first\n> user: second", got)
			} else {
				require.NotEqual(t, first.ID(), second.ID())
				require.Empty(t, prior)
			}
		})
	}
}

func TestOpenSkipsMalformedLines(t *testing.T) {
	var logs bytes.Buffer
	s := store(t, zerowrap.New(zerowrap.Config{Format: "json", Output: &logs}))
	const id = "20261220-120000-000001"
	event := command(start, strings.Repeat("é", 64*1024))
	line, err := json.Marshal(event)
	require.NoError(t, err)
	contents := "private invalid text\n" + string(line) + "\nnull\n{\n"
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, id+fileSuffix), []byte(contents), 0o600))
	l, prior, err := s.Open(start, domain.ModeDesktop, time.Minute)
	require.NoError(t, err)
	require.NoError(t, l.Close())
	require.Equal(t, id, l.ID())
	require.Equal(t, []domain.SessionEvent{event}, prior)
	var entry map[string]any
	require.NoError(t, json.Unmarshal(logs.Bytes(), &entry))
	require.Equal(t, "warn", entry["level"])
	require.Equal(t, "sessions", entry["component"])
	require.Equal(t, float64(3), entry["malformed_lines"])
	require.NotContains(t, logs.String(), "private invalid text")
}

func TestAppendConcurrent(t *testing.T) {
	for _, handles := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d handles", handles), func(t *testing.T) {
			s := store(t, zerowrap.Logger{})
			first, _, err := s.Open(start, domain.ModeDesktop, time.Minute)
			require.NoError(t, err)
			require.NoError(t, first.Append(command(start, "seed")))
			logs := []ports.SessionLog{first}
			if handles == 2 {
				second, _, err := s.Open(start, domain.ModeDesktop, time.Minute)
				require.NoError(t, err)
				require.Equal(t, first.ID(), second.ID())
				logs = append(logs, second)
			}
			const n = 24
			var wg sync.WaitGroup
			begin := make(chan struct{})
			errs := make(chan error, n)
			want := []string{"seed"}
			for i := range n {
				text := fmt.Sprintf("%d\n%s", i, strings.Repeat("x", 128*1024))
				want = append(want, text)
				wg.Go(func() { <-begin; errs <- logs[i%handles].Append(command(start, text)) })
			}
			close(begin)
			wg.Wait()
			close(errs)
			for err := range errs {
				require.NoError(t, err)
			}
			for _, l := range logs {
				require.NoError(t, l.Close())
			}
			raw, err := os.ReadFile(filepath.Join(s.dir, first.ID()+fileSuffix))
			require.NoError(t, err)
			require.True(t, bytes.HasSuffix(raw, []byte("\n")))
			var got []string
			for line := range bytes.SplitSeq(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
				var event domain.SessionEvent
				require.NoError(t, json.Unmarshal(line, &event))
				got = append(got, event.Text)
			}
			require.ElementsMatch(t, want, got)
		})
	}
}

func TestRecentAndOpenOrdering(t *testing.T) {
	s := store(t, zerowrap.Logger{})
	const old = "20261220-120000-000001"
	const newer = "20261220-120100-000001"
	const newest = "20261220-120200-000001"
	const empty = "20261220-120300-000001"
	title := func(at time.Time, text string) domain.SessionEvent {
		return domain.SessionEvent{Type: domain.SessionEventTitle, At: at.UTC(), Mode: domain.ModeDesktop, Title: text}
	}
	last := start.Add(5 * time.Minute)
	seed(t, s, old, command(start, "one"), title(start, "old title"), command(last, "two"), title(last, "\t latest\x00\n"+strings.Repeat("é", 70)))
	seed(t, s, newer, command(start.Add(time.Minute), "three"))
	seed(t, s, newest, command(start.Add(time.Minute), "four"))
	for _, tt := range []struct {
		limit int
		want  []string
	}{{0, []string{old, newest, newer}}, {2, []string{old, newest}}} {
		t.Run(fmt.Sprint(tt.limit), func(t *testing.T) {
			infos, err := s.Recent(tt.limit)
			require.NoError(t, err)
			var ids []string
			for _, info := range infos {
				ids = append(ids, info.ID)
			}
			require.Equal(t, tt.want, ids)
			require.Equal(t, domain.SessionInfo{ID: old, Mode: domain.ModeDesktop, Started: start.UTC(), Last: last.UTC(), Title: "latest " + strings.Repeat("é", 53), Commands: 2}, infos[0])
		})
	}
	l, _, err := s.Open(last, domain.ModeDesktop, 10*time.Minute)
	require.NoError(t, err)
	require.Equal(t, newest, l.ID())
	require.NoError(t, l.Close())
	seed(t, s, empty)
	infos, err := s.Recent(0)
	require.NoError(t, err)
	require.Len(t, infos, 3)
	l, prior, err := s.Open(last, domain.ModeDesktop, 10*time.Minute)
	require.NoError(t, err)
	require.NotContains(t, []string{old, newer, newest, empty}, l.ID())
	require.Empty(t, prior)
	require.NoError(t, l.Close())
}

func TestReadAndRemove(t *testing.T) {
	s := store(t, zerowrap.Logger{})
	const id = "20261220-120000-000001"
	seed(t, s, id, command(start, strings.Repeat("x", 50)), command(start, "é"))
	for _, tt := range []struct {
		cap  int
		want string
	}{{0, "> user: " + strings.Repeat("x", 50) + "\n> user: é"}, {36, "(earlier commands omitted)\n> user: é"}, {10, ""}} {
		t.Run(fmt.Sprint(tt.cap), func(t *testing.T) {
			got, err := s.Read(id, tt.cap)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
	require.NoError(t, s.Remove(id))
	_, err := s.Read(id, 0)
	require.ErrorIs(t, err, os.ErrNotExist)
	for _, invalid := range []string{"../x", "", id + fileSuffix, "20261220-120000-00000A"} {
		t.Run(invalid, func(t *testing.T) {
			_, err := s.Read(invalid, 0)
			require.ErrorIs(t, err, errInvalidID)
			require.ErrorIs(t, s.Remove(invalid), errInvalidID)
		})
	}
}

func TestPrune(t *testing.T) {
	s := store(t, zerowrap.Logger{})
	now := start.Add(2 * time.Hour)
	fresh, err := json.Marshal(command(now, "fresh event in old file"))
	require.NoError(t, err)
	stale, err := json.Marshal(command(start, "stale event in new file"))
	require.NoError(t, err)
	cases := []struct {
		name   string
		data   string
		remove bool
	}{
		{"20261220-120000-000001.jsonl", "", true},
		{"20261220-120000-000002.jsonl", "broken\n", true},
		{"20261220-130000-000003.jsonl", "", false},
		{"20261320-120000-000004.jsonl", "", false},
		{"unknown.jsonl", "", false},
		{"20261220-120000-000005.txt", "", false},
		{"20261220-120000-000006.jsonl", string(stale) + "\n" + string(fresh) + "\n", false},
		{"20261220-140000-000007.jsonl", string(stale) + "\n", true},
	}
	for _, tt := range cases {
		require.NoError(t, os.WriteFile(filepath.Join(s.dir, tt.name), []byte(tt.data), 0o600))
	}
	n, err := s.Prune(now, time.Hour)
	require.NoError(t, err)
	require.Equal(t, 3, n)
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := os.Stat(filepath.Join(s.dir, tt.name))
			if tt.remove {
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

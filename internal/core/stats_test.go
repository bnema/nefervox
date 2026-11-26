package core

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

func TestStatsLiveSkipAndDivergentFinal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		x40, y40 := strings.Repeat("x", 40), strings.Repeat("y", 40)
		interim, final := strings.Repeat("x", 30)+"ab", strings.Repeat("x", 30)+"cb"
		var typed string
		live := portsmocks.NewMockLiveText(t)
		apply := typingInto(t, live, &typed)
		live.EXPECT().Set(mock.Anything, "").RunAndReturn(apply).Once()
		live.EXPECT().Set(mock.Anything, x40).RunAndReturn(apply).Once()
		skipped := forbidSet(live, y40)
		live.EXPECT().Set(mock.Anything, interim).RunAndReturn(apply).Once()
		live.EXPECT().Set(mock.Anything, final).RunAndReturn(func(ctx context.Context, s string) error {
			time.Sleep(500 * time.Millisecond)
			return apply(ctx, s)
		}).Once()
		live.EXPECT().Close().Return(nil).Once()
		f.s.Live = newLiveSink(t, live, nil)
		reader, writer := io.Pipe()
		defer func() { _ = reader.Close() }() // io.Pipe Close never fails
		defer func() { _ = writer.Close() }()
		f.rec.EXPECT().PCM().Return(reader)
		f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
		cmds := make(chan domain.Command, 1)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, update func(string)) (string, error) {
			update(" ") // blank: not the first text
			time.Sleep(2 * time.Second)
			update(x40)
			time.Sleep(time.Second)
			update(y40) // 40 backspaces: over the cap
			time.Sleep(time.Second)
			update(interim) // 10 backspaces
			time.Sleep(time.Second)
			cmds <- domain.CommandToggle
			_, _ = io.ReadAll(r)
			return final, nil
		})
		require.NoError(t, f.s.Run(context.Background(), cmds))
		require.False(t, *skipped)
		require.Equal(t, final, typed)
		require.Equal(t, Stats{
			FirstText:         2 * time.Second,
			StopToFinal:       500 * time.Millisecond,
			Source:            "stream",
			Skipped:           1,
			MaxBackspaces:     40,
			InterimBackspaces: 10,
			TypedRunes:        32,
			FinalRunes:        32,
			PrefixRunes:       30,
			SuffixRunes:       1,
			FinalBackspaces:   2,
			FinalInsertRunes:  2,
		}, f.s.Stats())
	})
}

func TestStatsFinalChangedRegion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interims []string
		final    string
		want     liveStats
	}{
		{"middle rune", []string{"help", "hello world"}, "hallo world", liveStats{
			maxBackspaces: 1, interimBackspaces: 1,
			typedRunes: 11, finalRunes: 11, prefixRunes: 1, suffixRunes: 9, finalBackspaces: 10, inserted: 10,
		}},
		{"middle insertion", []string{"ab"}, "axb", liveStats{
			typedRunes: 2, finalRunes: 3, prefixRunes: 1, suffixRunes: 1, finalBackspaces: 1, inserted: 2,
		}},
		{"suffix bounded by prefix", []string{"aa"}, "aaa", liveStats{
			typedRunes: 2, finalRunes: 3, prefixRunes: 2, suffixRunes: 0, finalBackspaces: 0, inserted: 1,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var typed string
				text := portsmocks.NewMockLiveText(t)
				apply := typingInto(t, text, &typed)
				for _, s := range tc.interims {
					text.EXPECT().Set(mock.Anything, s).RunAndReturn(apply).Once()
				}
				text.EXPECT().Set(mock.Anything, tc.final).RunAndReturn(apply).Once()
				text.EXPECT().Close().Return(nil).Once()
				l := newLiveTyper(context.Background(), text, 0)
				for _, s := range tc.interims {
					l.update(s)
					synctest.Wait()
				}
				require.NoError(t, l.final(context.Background(), tc.final))
				require.NoError(t, l.close(context.Background(), false))
				got, _ := l.counts()
				require.Equal(t, tc.want, got)
				require.Equal(t, tc.final, typed)
			})
		})
	}
}

func TestStatsBlockFallback(t *testing.T) {
	for _, reason := range []string{"early", "timeout", "error"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				reader, writer := io.Pipe()
				defer func() { _ = reader.Close() }() // io.Pipe Close never fails
				defer func() { _ = writer.Close() }()
				f.rec.EXPECT().PCM().Return(reader)
				f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
				f.s.Streamer = newStreamer(t, func(ctx context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
					switch reason {
					case "timeout":
						<-ctx.Done()
						return "", ctx.Err()
					case "error":
						_, _ = io.ReadAll(r)
						return "", errors.New("stream failed")
					}
					return "early", nil
				})
				cmds := make(chan domain.Command, 1)
				go func() { synctest.Wait(); cmds <- domain.CommandToggle }()
				f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").RunAndReturn(func(context.Context, domain.Audio, string) (string, error) {
					time.Sleep(3 * time.Second)
					return "full recording", nil
				}).Once()
				f.sink.EXPECT().Insert(mock.Anything, "full recording").Return(nil).Once()
				require.NoError(t, f.s.Run(context.Background(), cmds))
				want := 3 * time.Second
				if reason == "timeout" {
					want += f.s.Timeout
				}
				require.Equal(t, Stats{StopToFinal: want, Source: "block", Fallback: reason}, f.s.Stats())
			})
		})
	}
}

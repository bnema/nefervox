package core

import (
	"context"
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
			time.Sleep(500 * time.Millisecond) // asserted in StopToFinal
			return apply(ctx, s)
		}).Once()
		live.EXPECT().Close().Return(nil).Once()
		f.s.Live = newLiveSink(t, live, nil)
		reader, writer := io.Pipe()
		defer func() { _ = reader.Close() }() // io.Pipe Close never fails
		defer func() { _ = writer.Close() }()
		f.rec.EXPECT().PCM().Return(reader)
		// Finalizing the recording takes 300ms after the stop decision.
		f.rec.EXPECT().Stop().Run(func() { time.Sleep(300 * time.Millisecond); _ = writer.Close() }).Return(f.audio(), nil)
		cmds := make(chan domain.Press, 1)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, update func(string)) (string, error) {
			update(" ") // blank: not the first text
			synctest.Wait()
			time.Sleep(2 * time.Second) // asserted as FirstText
			// y40 needs 40 backspaces: over the cap.
			for _, s := range []string{x40, y40, interim} {
				update(s)
				synctest.Wait() // the typer handled s
			}
			cmds <- domain.Press{Cmd: domain.CommandToggle}
			_, _ = io.ReadAll(r)
			return final, nil
		})
		require.NoError(t, f.s.Run(context.Background(), cmds))
		require.False(t, *skipped)
		require.Equal(t, final, typed)
		require.Equal(t, Stats{
			FirstText:         2 * time.Second,
			StopToFinal:       800 * time.Millisecond,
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

func TestStatsLiveFinalBeforePendingCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		var typed string
		live := portsmocks.NewMockLiveText(t)
		apply := typingInto(t, live, &typed)
		cmds := toggled()
		live.EXPECT().Set(mock.Anything, "final").RunAndReturn(func(ctx context.Context, s string) error {
			time.Sleep(100 * time.Millisecond) // asserted in StopToFinal
			err := apply(ctx, s)
			cmds <- domain.Press{Cmd: domain.CommandCancel}
			synctest.Wait() // the cancel is pending when the final succeeds
			return err
		}).Once()
		live.EXPECT().Set(mock.Anything, "").RunAndReturn(apply).Once() // cancel erase
		live.EXPECT().Close().Return(nil).Once()
		f.s.Live = newLiveSink(t, live, nil)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
			_, _ = io.ReadAll(r)
			return "final", nil
		})
		require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
		require.Equal(t, "", typed)
		require.Equal(t, Stats{StopToFinal: 100 * time.Millisecond, Source: "stream", FinalRunes: 5, FinalInsertRunes: 5}, f.s.Stats())
	})
}

func TestStatsSlowStopWithStreamTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Stop().RunAndReturn(func() (domain.Audio, error) {
			time.Sleep(300 * time.Millisecond) // finalizing the recording
			return f.audio(), nil
		}).Once()
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		f.s.Timeout = 60 * time.Second
		start := time.Now()
		var transcribeAt time.Duration
		f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").RunAndReturn(func(context.Context, domain.Audio, string) (string, error) {
			transcribeAt = time.Since(start)
			time.Sleep(time.Second)
			return "block", nil
		}).Once()
		f.sink.EXPECT().Insert(mock.Anything, "block").Return(nil).Once()
		require.NoError(t, f.s.Run(context.Background(), toggled()))
		// The stream budget starts after Stop; StopToFinal includes Stop.
		require.Equal(t, 60300*time.Millisecond, transcribeAt)
		require.Equal(t, Stats{StopToFinal: 61300 * time.Millisecond, Source: "block", Fallback: "timeout"}, f.s.Stats())
	})
}

func TestStatsCountedAfterInFlightInterim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		var typed string
		live := portsmocks.NewMockLiveText(t)
		apply := typingInto(t, live, &typed)
		live.EXPECT().Set(mock.Anything, "ab").RunAndReturn(apply).Once()
		// The interim finishes after the cancel, ignoring its canceled ctx.
		live.EXPECT().Set(mock.Anything, "ax").RunAndReturn(func(_ context.Context, s string) error {
			time.Sleep(time.Second)
			return apply(context.Background(), s)
		}).Once()
		live.EXPECT().Set(mock.Anything, "").RunAndReturn(apply).Once() // cancel erase
		live.EXPECT().Close().Return(nil).Once()
		f.s.Live = newLiveSink(t, live, nil)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Cancel().Return().Once()
		cmds := make(chan domain.Press, 1)
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, update func(string)) (string, error) {
			time.Sleep(time.Second) // asserted as FirstText
			update("ab")
			synctest.Wait()
			update("ax")
			synctest.Wait() // "ax" is in flight
			cmds <- domain.Press{Cmd: domain.CommandCancel}
			<-ctx.Done()
			return "", ctx.Err()
		})
		require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
		require.Equal(t, "", typed)
		require.Equal(t, Stats{FirstText: time.Second, MaxBackspaces: 1, InterimBackspaces: 1}, f.s.Stats())
	})
}

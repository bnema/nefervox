package core

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/nefervox/internal/adapters/recorder"
	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestStreamFinal(t *testing.T) {
	for _, text := range []string{"  bonjour\n monde ", " \n "} {
		t.Run(text, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				f.rec.EXPECT().PCM().Return(strings.NewReader("pcm"))
				stopped := make(chan struct{})
				f.rec.EXPECT().Stop().Run(func() { close(stopped) }).Return(f.audio(), nil)
				joined := make(chan struct{})
				var gotLang string
				f.s.Streamer = newStreamer(t, func(ctx context.Context, r io.Reader, lang string, update func(string)) (string, error) {
					defer close(joined)
					<-stopped
					_, _ = io.ReadAll(r)
					gotLang = lang
					update("not inserted")
					return text, nil
				})
				f.s.Language = "fr"
				f.s.TrailingSpace = true
				if domain.Normalize(text) != "" {
					f.sink.EXPECT().Insert(mock.Anything, "bonjour monde ").Return(nil).Once()
				}
				err := f.s.Run(context.Background(), toggled())
				if domain.Normalize(text) == "" {
					require.ErrorIs(t, err, domain.ErrNoSpeech)
				} else {
					require.NoError(t, err)
				}
				select {
				case <-joined:
				default:
					t.Fatal("stream not joined")
				}
				require.Equal(t, "fr", gotLang)
			})
		})
	}
}

func TestStreamCancel(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		t.Run(map[bool]string{false: "recording", true: "final"}[waiting], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				reader, writer := io.Pipe()
				defer func() { _ = reader.Close() }() // io.Pipe Close never fails
				defer func() { _ = writer.Close() }()
				f.rec.EXPECT().PCM().Return(reader)
				cmds := make(chan domain.Press, 1)
				joined := make(chan struct{})
				f.s.Streamer = newStreamer(t, func(ctx context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
					defer close(joined)
					_, _ = io.ReadAll(r)
					if waiting {
						<-ctx.Done()
					}
					return "must not insert", nil
				})
				if waiting {
					cmds <- domain.Press{Cmd: domain.CommandToggle}
					f.rec.EXPECT().Stop().Run(func() { _ = writer.Close() }).Return(f.audio(), nil)
				} else {
					f.rec.EXPECT().Cancel().Run(func() { _ = writer.Close() })
				}
				go func() { synctest.Wait(); cmds <- domain.Press{Cmd: domain.CommandCancel} }()
				require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
				select {
				case <-joined:
				default:
					t.Fatal("stream not joined")
				}
			})
		})
	}
}

func TestStreamFallback(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "timeout"}[timeout], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				f.rec.EXPECT().PCM().Return(strings.NewReader(""))
				audio := f.audio()
				audio.Duration = 386 * time.Second
				f.rec.EXPECT().Stop().Return(audio, nil)
				joined := make(chan struct{})
				f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
					defer close(joined)
					if timeout {
						<-ctx.Done()
					}
					return "", errors.New("stream failed")
				})
				f.s.Timeout = 60 * time.Second
				var remaining time.Duration
				var hasDeadline bool
				f.stt.EXPECT().Transcribe(mock.Anything, audio, "").RunAndReturn(func(ctx context.Context, _ domain.Audio, _ string) (string, error) {
					var deadline time.Time
					deadline, hasDeadline = ctx.Deadline()
					remaining = time.Until(deadline)
					time.Sleep(time.Second) // asserted in StopToFinal
					return "fallback", nil
				})
				f.sink.EXPECT().Insert(mock.Anything, "fallback").Return(nil)
				start := time.Now()
				require.NoError(t, f.s.Run(context.Background(), toggled()))
				require.True(t, hasDeadline)
				require.Equal(t, 233*time.Second, remaining)
				stats := Stats{StopToFinal: time.Second, Source: "block", Fallback: "error"}
				if timeout {
					require.Equal(t, 61*time.Second, time.Since(start))
					stats = Stats{StopToFinal: 61 * time.Second, Source: "block", Fallback: "timeout"}
				}
				require.Equal(t, stats, f.s.Stats())
				select {
				case <-joined:
				default:
					t.Fatal("stream not joined")
				}
			})
		})
	}
}

func TestTranscriptionTimeout(t *testing.T) {
	require.Equal(t, 60*time.Second, TranscriptionTimeout(60*time.Second, domain.Audio{}))
	require.Equal(t, 233*time.Second, TranscriptionTimeout(60*time.Second, domain.Audio{Duration: 386 * time.Second}))
	wav := recorder.WAV(make([]byte, 386*domain.BytesPerSecond))
	require.Equal(t, 233*time.Second, TranscriptionTimeout(60*time.Second, domain.Audio{Data: wav}))
}

func TestStreamContextCancelJoined(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Cancel().Return()
		ctx, cancel := context.WithCancel(context.Background())
		joined := make(chan struct{})
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			defer close(joined)
			<-ctx.Done()
			return "discard", nil
		})
		go func() { synctest.Wait(); cancel() }()
		require.ErrorIs(t, f.s.Run(ctx, make(chan domain.Press)), domain.ErrCanceled)
		select {
		case <-joined:
		default:
			t.Fatal("stream not joined")
		}
	})
}

func TestStreamStopErrorJoined(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		tooShort := errors.New("too short")
		f.rec.EXPECT().Stop().Return(domain.Audio{}, tooShort)
		joined := make(chan struct{})
		f.s.Streamer = newStreamer(t, func(ctx context.Context, _ io.Reader, _ string, _ func(string)) (string, error) {
			defer close(joined)
			<-ctx.Done()
			return "discard", nil
		})
		err := f.s.Run(context.Background(), toggled())
		require.ErrorIs(t, err, tooShort)
		require.ErrorContains(t, err, "record:")
		select {
		case <-joined:
		default:
			t.Fatal("stream not joined")
		}
	})
}

func TestStreamInsertNotBoundByTranscriptionTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		stopped := make(chan struct{})
		f.rec.EXPECT().Stop().Run(func() { close(stopped) }).Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
			<-stopped
			_, _ = io.ReadAll(r)
			return "final", nil
		})
		f.sink.EXPECT().Insert(mock.Anything, "final").RunAndReturn(func(ctx context.Context, _ string) error {
			time.Sleep(2 * f.s.Timeout)
			return ctx.Err()
		})
		require.NoError(t, f.s.Run(context.Background(), toggled()))
	})
}

func TestBufferedFinalPendingCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		stopped := make(chan struct{})
		cmds := toggled()
		f.rec.EXPECT().Stop().Run(func() { close(stopped); synctest.Wait(); cmds <- domain.Press{Cmd: domain.CommandCancel} }).Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
			<-stopped
			_, _ = io.ReadAll(r)
			return "final", nil
		})
		require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
	})
}

func TestEarlyStreamUsesFullRecording(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(context.Context, io.Reader, string, func(string)) (string, error) { return "early", nil })
		cmds := make(chan domain.Press, 1)
		go func() { synctest.Wait(); cmds <- domain.Press{Cmd: domain.CommandToggle} }()
		f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").RunAndReturn(func(context.Context, domain.Audio, string) (string, error) {
			time.Sleep(3 * time.Second) // asserted in StopToFinal
			return "full recording", nil
		})
		f.sink.EXPECT().Insert(mock.Anything, "full recording").Return(nil).Once()
		require.NoError(t, f.s.Run(context.Background(), cmds))
		require.Equal(t, Stats{StopToFinal: 3 * time.Second, Source: "block", Fallback: "early"}, f.s.Stats())
	})
}

func TestMalformedWAVTimeout(t *testing.T) {
	for _, b := range [][]byte{nil, []byte("RIFFxxxxWAVEdata\xff\xff\xff\xff"), []byte("not a WAV")} {
		require.Equal(t, 60*time.Second, TranscriptionTimeout(60*time.Second, domain.Audio{Data: b}))
	}
}

func TestBlockParentCancellationMapping(t *testing.T) {
	for _, recording := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			f := newFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			cmds := make(chan domain.Press, 1)
			if recording {
				f.rec.EXPECT().Cancel().Return()
				go func() { synctest.Wait(); cancel() }()
			} else {
				cmds <- domain.Press{Cmd: domain.CommandToggle}
				f.rec.EXPECT().Stop().Return(f.audio(), nil)
				f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").RunAndReturn(func(ctx context.Context, _ domain.Audio, _ string) (string, error) {
					cancel()
					<-ctx.Done()
					return "", ctx.Err()
				})
			}
			err := f.s.Run(ctx, cmds)
			require.ErrorIs(t, err, context.Canceled)
			require.NotErrorIs(t, err, domain.ErrCanceled)
		})
	}
}

// A sink that reports success still owns that outcome, even if it observed
// cancellation. This preserves the pre-streaming delivery contract.
func TestInsertSuccessAfterCancelUnchanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		cmds := toggled()
		f.rec.EXPECT().Stop().Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").Return("text", nil)
		f.sink.EXPECT().Insert(mock.Anything, "text").RunAndReturn(func(ctx context.Context, _ string) error {
			cmds <- domain.Press{Cmd: domain.CommandCancel}
			<-ctx.Done()
			return nil
		})
		require.NoError(t, f.s.Run(context.Background(), cmds))
	})
}

func TestStreamCloseDuringStopDrainUsesFullWAV(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		reader, writer := io.Pipe()
		defer func() { _ = reader.Close() }() // io.Pipe Close never fails
		defer func() { _ = writer.Close() }()
		f.rec.EXPECT().PCM().Return(reader)
		draining := make(chan struct{})
		f.s.Streamer = newStreamer(t, func(context.Context, io.Reader, string, func(string)) (string, error) {
			<-draining
			return "incomplete", nil
		})
		f.rec.EXPECT().Stop().Run(func() {
			close(draining)
			synctest.Wait() // Stream has returned while PCM still has no EOF.
			_ = writer.Close()
		}).Return(f.audio(), nil)
		f.stt.EXPECT().Transcribe(mock.Anything, f.audio(), "").Return("whole capture", nil)
		f.sink.EXPECT().Insert(mock.Anything, "whole capture").Return(nil).Once()
		require.NoError(t, f.s.Run(context.Background(), toggled()))
	})
}

func TestBufferedEmptyFinalPendingCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.rec.EXPECT().PCM().Return(strings.NewReader(""))
		stopped := make(chan struct{})
		cmds := toggled()
		f.rec.EXPECT().Stop().Run(func() { close(stopped); synctest.Wait(); cmds <- domain.Press{Cmd: domain.CommandCancel} }).Return(f.audio(), nil)
		f.s.Streamer = newStreamer(t, func(_ context.Context, r io.Reader, _ string, _ func(string)) (string, error) {
			<-stopped
			_, _ = io.ReadAll(r)
			return " \n ", nil
		})
		require.ErrorIs(t, f.s.Run(context.Background(), cmds), domain.ErrCanceled)
	})
}

package vkbd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type liveEmitter struct {
	fakeEmitter
	calls    int
	failAt   int
	cancelAt int
	cancel   context.CancelFunc
	tripAt   []int
	failTrip bool
}

var errOutput = errors.New("fake output failure")

func (f *liveEmitter) key(stamp, code, state uint32) error {
	f.calls++
	if f.calls == f.failAt {
		return errOutput
	}
	err := f.fakeEmitter.key(stamp, code, state)
	if f.calls == f.cancelAt {
		f.cancel()
	}
	return err
}
func (f *liveEmitter) finish(ctx context.Context) error {
	return canceledRoundtrip(ctx, f.roundtrip, func() error { return nil })
}
func (f *liveEmitter) roundtrip() error {
	f.tripAt = append(f.tripAt, len(f.output))
	if f.failTrip {
		return errOutput
	}
	return f.fakeEmitter.roundtrip()
}
func symbol(t *testing.T, r rune) uint32 {
	t.Helper()
	var sym uint32
	_, err := fmt.Sscanf(keysym(r), "0x%x", &sym)
	require.NoError(t, err)
	return sym
}

func TestLiveEdits(t *testing.T) {
	f := &liveEmitter{}
	l := &liveText{session: newSession(f)}
	var field []rune
	for _, target := range []string{"bon", "bonjour", "bonsoir", "bon", "", "é界🙂", "é語", "é\n\u009b", "", ""} {
		before := l.Typed()
		normalized := string(normalizeText(target))
		n, insert := domain.Edit(before, normalized)
		var want []uint32
		for i := 0; i < n; i++ {
			want = append(want, 0xff08)
		}
		for _, r := range insert {
			want = append(want, symbol(t, r))
		}
		start := len(f.output)
		require.NoError(t, l.Set(context.Background(), target))
		assert.Equal(t, want, append([]uint32(nil), f.output[start:]...))
		for _, sym := range f.output[start:] {
			if sym == 0xff08 {
				require.NotEmpty(t, field, "must never backspace beyond owned text")
				field = field[:len(field)-1]
			} else {
				if sym&0x01000000 != 0 {
					sym &^= 0x01000000
				}
				field = append(field, rune(sym))
			}
		}
		assert.Equal(t, normalized, l.Typed())
		assert.Equal(t, string(field), l.Typed())
	}
	require.NoError(t, l.Close())
	require.NoError(t, l.Close())
	assert.Equal(t, 1, f.closes)
	require.Error(t, l.Set(context.Background(), "no"))
}

func TestLivePartialOutput(t *testing.T) {
	// Exercise failure on both presses and releases, during insertion and deletion.
	for _, target := range []string{"aé界xyz", "q"} {
		for at := 1; at <= 8; at++ {
			for _, cancel := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/cancel=%v", target, at, cancel), func(t *testing.T) {
					f := &liveEmitter{}
					l := &liveText{session: newSession(f)}
					require.NoError(t, l.Set(context.Background(), "aé界"))
					start := len(f.output)
					ctx, stop := context.WithCancel(context.Background())
					defer stop()
					if cancel {
						f.cancelAt, f.cancel = f.calls+at, stop
					} else {
						f.failAt = f.calls + at
					}
					err := l.Set(ctx, target)
					// Derive the actual field from accepted presses, not completed pairs.
					field := []rune("aé界")
					for _, sym := range f.output[start:] {
						if sym == 0xff08 {
							require.NotEmpty(t, field)
							field = field[:len(field)-1]
						} else {
							if sym&0x01000000 != 0 {
								sym &^= 0x01000000
							}
							field = append(field, rune(sym))
						}
					}
					assert.Equal(t, string(field), l.Typed())
					if err != nil {
						if cancel {
							require.ErrorIs(t, err, context.Canceled)
						} else {
							require.ErrorIs(t, err, errOutput)
						}
						if cancel {
							start := len(f.output)
							n := len([]rune(l.Typed()))
							require.NoError(t, l.Set(context.Background(), ""))
							assert.Equal(t, "", l.Typed())
							assert.Equal(t, n, len(f.output)-start)
							for _, sym := range f.output[start:] {
								assert.Equal(t, uint32(0xff08), sym)
							}
							return
						}
						calls := f.calls
						require.Error(t, l.Set(context.Background(), "again"))
						assert.Equal(t, calls, f.calls)
					}
				})
			}
		}
	}
}

func TestLiveCadenceAndGrowth(t *testing.T) {
	f := &liveEmitter{}
	l := &liveText{session: newSession(f)}
	ctx := context.Background()
	require.NoError(t, l.Set(ctx, strings.Repeat("a", 130)))
	assert.Equal(t, []int{64, 128, 130}, f.tripAt)
	a := l.session.mapping.codes['a']
	require.NoError(t, l.Set(ctx, l.Typed()+"界"))
	dynamic := l.session.mapping.codes['界']
	require.NoError(t, l.Set(ctx, l.Typed()+"語"))
	assert.Equal(t, dynamic, l.session.mapping.codes['界'])
	assert.Equal(t, a, l.session.mapping.codes['a'])
	assert.Len(t, f.maps, 3)
	require.NoError(t, l.Set(ctx, l.Typed()+"a界"))
	assert.Len(t, f.maps, 3)
	// The counter spans deletion and insertion within a Set.
	f.tripAt = nil
	start := len(f.output)
	require.NoError(t, l.Set(ctx, "b"))
	assert.Equal(t, []int{start + 64, start + 128, len(f.output)}, f.tripAt)
}

func TestLiveRoundtripFailure(t *testing.T) {
	f := &liveEmitter{failTrip: true}
	l := &liveText{session: newSession(f)}
	require.ErrorIs(t, l.Set(context.Background(), strings.Repeat("é", 70)), errOutput)
	assert.Equal(t, strings.Repeat("é", 64), l.Typed())
}

func TestLiveCancelBeforeUpload(t *testing.T) {
	f := &liveEmitter{}
	l := &liveText{session: newSession(f)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, l.Set(ctx, "界"), context.Canceled)
	assert.Empty(t, f.maps)
	assert.False(t, l.session.mapping.uploaded)
	require.NoError(t, l.Set(context.Background(), "語界"))
	require.Len(t, f.maps, 1)
	assert.Equal(t, []uint32{symbol(t, '語'), symbol(t, '界')}, f.output)
	assert.Equal(t, "語界", l.Typed())
}

func TestLiveNormalizedInput(t *testing.T) {
	f := &liveEmitter{}
	l := &liveText{session: newSession(f)}
	raw := "a  b\nc "
	normalized := domain.Normalize(raw)
	require.NoError(t, l.Set(context.Background(), normalized))
	assert.Equal(t, normalized, l.Typed())
	require.NoError(t, l.Set(context.Background(), normalized+" "))
	assert.Equal(t, normalized+" ", l.Typed())
	// Raw input is not domain-normalized by this adapter: only controls become
	// spaces, preserving repeated and trailing spaces supplied by its caller.
	require.NoError(t, l.Set(context.Background(), raw))
	assert.Equal(t, "a  b c ", l.Typed())
}

func TestReleaseFailureClosesKeyboard(t *testing.T) {
	for _, live := range []bool{false, true} {
		f := &liveEmitter{failAt: 2}
		s := newSession(f)
		l := &liveText{session: s}
		var err error
		if live {
			err = l.Set(context.Background(), "abc")
		} else {
			err = s.typeRunes(context.Background(), []rune("abc"), Sink{})
		}
		require.ErrorIs(t, err, errOutput)
		assert.Equal(t, 3, f.calls, "press, failed release, retry")
		assert.Equal(t, 1, f.closes)
		if live {
			require.Error(t, l.Set(context.Background(), "later"))
			assert.Equal(t, 3, f.calls)
			require.NoError(t, l.Close())
		}
		require.NoError(t, s.close())
		assert.Equal(t, 1, f.closes)
	}
}

func TestCanceledBurstFinishes(t *testing.T) {
	for _, fail := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		f := &liveEmitter{cancelAt: 2, cancel: cancel, failTrip: fail}
		l := &liveText{session: newSession(f), delay: time.Millisecond}
		err := l.Set(ctx, "abc")
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, []int{1}, f.tripAt)
		assert.Equal(t, "a", l.Typed())
		if fail {
			require.ErrorIs(t, err, errOutput)
			require.Error(t, l.Set(context.Background(), ""))
		} else {
			require.NoError(t, l.Set(context.Background(), ""))
			assert.True(t, l.session.mapping.uploaded)
			maps := len(f.maps)
			require.NoError(t, l.Set(context.Background(), "b"))
			assert.Len(t, f.maps, maps)
		}
		cancel()
	}
}

// blockingEmitter models a stalled compositor; transport close unblocks sync.
type blockingEmitter struct {
	fakeEmitter
	entered      chan struct{}
	disconnected chan struct{}
	graceStarted chan struct{}
	expire       chan time.Time
	blockUpload  bool
}

func (f *blockingEmitter) finish(ctx context.Context) error {
	return roundtripWithGrace(ctx, func() error {
		close(f.entered)
		<-f.disconnected
		return errOutput
	}, func() error { close(f.disconnected); return errOutput }, func() (<-chan time.Time, func()) {
		close(f.graceStarted)
		return f.expire, func() {}
	})
}
func (f *blockingEmitter) keymap(ctx context.Context, km string) error {
	if f.blockUpload {
		return f.finish(ctx)
	}
	return f.fakeEmitter.keymap(ctx, km)
}
func TestCancelBlockedRoundtrip(t *testing.T) {
	for _, n := range []int{0, 1, 64} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := &blockingEmitter{entered: make(chan struct{}), disconnected: make(chan struct{}), graceStarted: make(chan struct{}), expire: make(chan time.Time), blockUpload: n == 0}
			l := &liveText{session: newSession(f)}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- l.Set(ctx, strings.Repeat("a", max(1, n))) }()
			select {
			case <-f.entered:
			case <-time.After(time.Second):
				t.Fatal("sync not entered")
			}
			cancel()
			select {
			case <-f.graceStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("grace not started")
			}
			select {
			case <-result:
				t.Fatal("returned before grace expired")
			default:
			}
			f.expire <- time.Now()
			select {
			case err := <-result:
				require.ErrorIs(t, err, context.Canceled)
				require.ErrorIs(t, err, errOutput)
				require.ErrorIs(t, err, context.DeadlineExceeded)
			case <-time.After(5 * time.Second):
				t.Fatal("Set did not stop")
			}
			assert.Equal(t, strings.Repeat("a", n), l.Typed())
			require.Error(t, l.Set(context.Background(), ""))
			require.NoError(t, l.Close())
		})
	}
}

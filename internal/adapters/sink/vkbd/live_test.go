package vkbd

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	vkbdmocks "bnema.dev/nefervox/internal/mocks/vkbd"
)

func symbol(t *testing.T, r rune) uint32 {
	t.Helper()
	var sym uint32
	_, err := fmt.Sscanf(keysym(r), "0x%x", &sym)
	require.NoError(t, err)
	return sym
}

// liveEmitter returns an emitter capturing every keymap upload into maps.
func liveEmitter(t *testing.T, maps *[]string) *vkbdmocks.MockEmitter {
	em := vkbdmocks.NewMockEmitter(t)
	captureKeymaps(em, maps)
	return em
}

func TestLiveEdits(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	em := liveEmitter(t, &maps)
	em.EXPECT().Modifiers().Return(nil) // once per chunk
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	em.EXPECT().Finish(mock.Anything).Return(nil).Times(9)
	em.EXPECT().Close().Return(nil).Once()
	l := &liveText{session: newSession(em)}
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
		start := len(pressedSymbols(t, maps, codes, states, active))
		require.NoError(t, l.Set(context.Background(), target))
		output := pressedSymbols(t, maps, codes, states, active)[start:]
		assert.Equal(t, want, append([]uint32(nil), output...))
		for _, sym := range output {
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
	assertKeymapFirst(t, em)
	require.NoError(t, l.Close())
	require.NoError(t, l.Close())
	em.AssertNumberOfCalls(t, "Close", 1)
	require.Error(t, l.Set(context.Background(), "no"))
}

func TestLivePartialOutput(t *testing.T) {
	// Key calls made by Set(target) from "aé界": a press and a release per key.
	total := map[string]int{"aé界xyz": 6, "q": 8}
	// Exercise failure on both presses and releases, during insertion and deletion.
	for _, target := range []string{"aé界xyz", "q"} {
		for at := 1; at <= 8; at++ {
			for _, cancel := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/cancel=%v", target, at, cancel), func(t *testing.T) {
					var maps []string
					var codes, states []uint32
					var active []int
					ctx, stop := context.WithCancel(context.Background())
					defer stop()
					em := liveEmitter(t, &maps)
					em.EXPECT().Modifiers().Return(nil)
					em.EXPECT().Finish(mock.Anything).Return(nil)
					capture := captureKey(&maps, &codes, &states, &active)
					injected := at <= total[target]
					if injected {
						// The first Set makes 6 Key calls.
						em.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).Run(capture).Return(nil).Times(6 + at - 1)
						if cancel {
							em.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).Run(func(stamp, code, state uint32) {
								capture(stamp, code, state)
								stop()
							}).Return(nil).Once()
						} else {
							em.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).Return(errOutput).Once()
							if at%2 == 0 { // a failed release closes the keyboard
								em.EXPECT().Close().Return(nil).Once()
							}
						}
					}
					if !injected || cancel || at%2 == 0 {
						captureKeys(em, capture)
					}
					l := &liveText{session: newSession(em)}
					require.NoError(t, l.Set(context.Background(), "aé界"))
					start := len(pressedSymbols(t, maps, codes, states, active))
					err := l.Set(ctx, target)
					// Derive the actual field from accepted presses, not completed pairs.
					field := []rune("aé界")
					output := pressedSymbols(t, maps, codes, states, active)
					for _, sym := range output[start:] {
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
							start := len(output)
							n := len([]rune(l.Typed()))
							require.NoError(t, l.Set(context.Background(), ""))
							assert.Equal(t, "", l.Typed())
							output := pressedSymbols(t, maps, codes, states, active)
							assert.Equal(t, n, len(output)-start)
							for _, sym := range output[start:] {
								assert.Equal(t, uint32(0xff08), sym)
							}
							return
						}
						calls := keyCalls(em)
						require.Error(t, l.Set(context.Background(), "again"))
						assert.Equal(t, calls, keyCalls(em))
					}
				})
			}
		}
	}
}

func TestLiveCadenceAndGrowth(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	var trips []int
	em := liveEmitter(t, &maps)
	em.EXPECT().Modifiers().Return(nil)
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	captureFinish(em, &trips, &codes, nil)
	l := &liveText{session: newSession(em)}
	ctx := context.Background()
	require.NoError(t, l.Set(ctx, strings.Repeat("a", 130)))
	assert.Equal(t, []int{64, 128, 130}, trips)
	a := l.session.mapping.codes['a']
	require.NoError(t, l.Set(ctx, l.Typed()+"界"))
	dynamic := l.session.mapping.codes['界']
	require.NoError(t, l.Set(ctx, l.Typed()+"語"))
	assert.Equal(t, dynamic, l.session.mapping.codes['界'])
	assert.Equal(t, a, l.session.mapping.codes['a'])
	assert.Len(t, maps, 3)
	require.NoError(t, l.Set(ctx, l.Typed()+"a界"))
	assert.Len(t, maps, 3)
	// The counter spans deletion and insertion within a Set.
	trips = nil
	start := len(codes) / 2
	require.NoError(t, l.Set(ctx, "b"))
	assert.Equal(t, []int{start + 64, start + 128, len(codes) / 2}, trips)
}

func TestLiveRoundtripFailure(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	em := vkbdmocks.NewMockEmitter(t)
	em.EXPECT().Modifiers().Return(nil).Once()
	em.EXPECT().Keymap(mock.Anything, mock.Anything).Run(func(_ context.Context, km string) { maps = append(maps, km) }).Return(nil).Once()
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	em.EXPECT().Finish(mock.Anything).Return(errOutput).Once()
	l := &liveText{session: newSession(em)}
	require.ErrorIs(t, l.Set(context.Background(), strings.Repeat("é", 70)), errOutput)
	assert.Equal(t, strings.Repeat("é", 64), l.Typed())
}

func TestLiveCancelBeforeUpload(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	em := vkbdmocks.NewMockEmitter(t)
	em.EXPECT().Modifiers().Return(nil).Once()
	em.EXPECT().Keymap(mock.Anything, mock.Anything).Run(func(_ context.Context, km string) { maps = append(maps, km) }).Return(nil).Once()
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	em.EXPECT().Finish(mock.Anything).Return(nil).Once()
	l := &liveText{session: newSession(em)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, l.Set(ctx, "界"), context.Canceled)
	assert.Empty(t, maps)
	assert.False(t, l.session.mapping.uploaded)
	require.NoError(t, l.Set(context.Background(), "語界"))
	require.Len(t, maps, 1)
	assert.Equal(t, []uint32{symbol(t, '語'), symbol(t, '界')}, pressedSymbols(t, maps, codes, states, active))
	assert.Equal(t, "語界", l.Typed())
}

func TestLiveReuploadOnceAfterCancel(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	em := liveEmitter(t, &maps)
	em.EXPECT().Modifiers().Return(nil) // once per chunk
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	em.EXPECT().Finish(mock.Anything).Return(nil).Times(2)
	l := &liveText{session: newSession(em)}
	require.NoError(t, l.Set(context.Background(), "ab"))
	l.session.mapping.uploaded = false // as left by an interrupted Set
	require.NoError(t, l.Set(context.Background(), "aa"))
	assert.Equal(t, 2, len(maps), "backspace and insert share one re-upload")
	assertKeymapFirst(t, em)
	assert.Equal(t, "aa", l.Typed())
}

func TestLiveNormalizedInput(t *testing.T) {
	var maps []string
	var codes, states []uint32
	var active []int
	em := liveEmitter(t, &maps)
	em.EXPECT().Modifiers().Return(nil) // once per chunk
	captureKeys(em, captureKey(&maps, &codes, &states, &active))
	em.EXPECT().Finish(mock.Anything).Return(nil).Times(3)
	l := &liveText{session: newSession(em)}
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
		em := vkbdmocks.NewMockEmitter(t)
		em.EXPECT().Modifiers().Return(nil).Once()
		em.EXPECT().Keymap(mock.Anything, mock.Anything).Return(nil).Once()
		em.EXPECT().Key(mock.Anything, mock.Anything, uint32(keyPressed)).Return(nil).Once()
		em.EXPECT().Key(mock.Anything, mock.Anything, uint32(keyReleased)).Return(errOutput).Once()
		em.EXPECT().Key(mock.Anything, mock.Anything, uint32(keyReleased)).Return(nil).Once()
		em.EXPECT().Close().Return(nil).Once()
		s := newSession(em)
		l := &liveText{session: s}
		var err error
		if live {
			err = l.Set(context.Background(), "abc")
		} else {
			err = s.typeRunes(context.Background(), []rune("abc"), Sink{})
		}
		require.ErrorIs(t, err, errOutput)
		assert.Equal(t, 3, keyCalls(em), "press, failed release, retry")
		em.AssertNumberOfCalls(t, "Close", 1)
		if live {
			require.Error(t, l.Set(context.Background(), "later"))
			assert.Equal(t, 3, keyCalls(em))
			require.NoError(t, l.Close())
		}
		require.NoError(t, s.close())
		em.AssertNumberOfCalls(t, "Close", 1)
	}
}

func TestCanceledBurstFinishes(t *testing.T) {
	for _, fail := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			var maps []string
			var codes, states []uint32
			var active []int
			var trips []int
			em := liveEmitter(t, &maps)
			em.EXPECT().Modifiers().Return(nil)
			capture := captureKey(&maps, &codes, &states, &active)
			em.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).Run(capture).Return(nil).Once()
			em.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).Run(func(stamp, code, state uint32) {
				capture(stamp, code, state)
				cancel()
			}).Return(nil).Once()
			if fail {
				em.EXPECT().Finish(mock.Anything).Run(func(context.Context) { trips = append(trips, len(codes)/2) }).Return(errOutput).Once()
			} else {
				captureKeys(em, capture)
				captureFinish(em, &trips, &codes, nil)
			}
			l := &liveText{session: newSession(em), delay: time.Millisecond}
			err := l.Set(ctx, "abc")
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, []int{1}, trips)
			assert.Equal(t, "a", l.Typed())
			if fail {
				require.ErrorIs(t, err, errOutput)
				require.Error(t, l.Set(context.Background(), ""))
			} else {
				require.NoError(t, l.Set(context.Background(), ""))
				assert.True(t, l.session.mapping.uploaded)
				n := len(maps)
				require.NoError(t, l.Set(context.Background(), "b"))
				assert.Len(t, maps, n)
			}
			cancel()
		})
	}
}

func TestCancelBlockedRoundtrip(t *testing.T) {
	for _, n := range []int{0, 1, 64} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var codes []uint32
				var extraFinish int
				entered, disconnected := make(chan struct{}), make(chan struct{})
				em := vkbdmocks.NewMockEmitter(t)
				// Set runs off the test goroutine: calls that must not happen are
				// recorded (Maybe) and asserted below instead of panicking there.
				if n == 0 {
					// The stall is in the keymap upload: no modifiers before it.
					em.EXPECT().Keymap(mock.Anything, mock.Anything).RunAndReturn(func(ctx context.Context, _ string) error { return stall(entered, disconnected)(ctx) }).Once()
					em.EXPECT().Modifiers().Return(nil).Maybe()
					em.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).Run(func(_, code, _ uint32) { codes = append(codes, code) }).Return(nil).Maybe()
				} else {
					em.EXPECT().Keymap(mock.Anything, mock.Anything).Return(nil).Once()
					em.EXPECT().Modifiers().Return(nil).Once()
					em.EXPECT().Key(mock.Anything, mock.Anything, mock.Anything).Run(func(_, code, _ uint32) { codes = append(codes, code) }).Return(nil)
					em.EXPECT().Finish(mock.Anything).RunAndReturn(stall(entered, disconnected)).Once()
				}
				em.EXPECT().Finish(mock.Anything).Run(func(context.Context) { extraFinish++ }).Return(nil).Maybe()
				em.EXPECT().Close().Return(nil).Once()
				l := &liveText{session: newSession(em)}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- l.Set(ctx, strings.Repeat("a", max(1, n))) }()
				synctest.Wait()
				select {
				case <-entered:
				default:
					t.Fatal("sync not entered")
				}
				cancel()
				// The grace timer runs on the bubble's fake clock: just before it
				// expires, Set must still be blocked.
				time.Sleep(250*time.Millisecond - time.Nanosecond)
				synctest.Wait()
				select {
				case err := <-result:
					t.Fatalf("returned before grace expired: %v", err)
				default:
				}
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				select {
				case err := <-result:
					require.ErrorIs(t, err, context.Canceled)
					require.ErrorIs(t, err, errOutput)
					require.ErrorIs(t, err, context.DeadlineExceeded)
				default:
					t.Fatal("Set did not stop")
				}
				assert.Len(t, codes, 2*n)
				assert.Zero(t, extraFinish, "no roundtrip after the stalled one")
				assertKeymapFirst(t, em)
				if n == 0 {
					em.AssertNotCalled(t, "Modifiers")
				}
				assert.Equal(t, strings.Repeat("a", n), l.Typed())
				require.Error(t, l.Set(context.Background(), ""))
				require.NoError(t, l.Close())
			})
		})
	}
}

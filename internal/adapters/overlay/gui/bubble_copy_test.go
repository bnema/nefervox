package gui

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/zerowrap"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	clipboardmocks "bnema.dev/nefervox/internal/mocks/overlayclipboard"
)

func TestBubbleCopyFeedback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		result string
	}{
		{"success", nil, "ok"},
		{"failure", errors.New("private clipboard error"), "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				full := "  private message\n\n" + strings.Repeat("é", 1100)
				var s messageStack
				s.add(messageFor(domain.View{Phase: domain.PhaseError, Message: full}), time.Now())
				require.NotEqual(t, full, s.entries[0].message.text)
				clipboard := clipboardmocks.NewMockClipboard(t)
				clipboard.EXPECT().SetClipboardText([]byte(full)).Return(tc.err).Once()
				var out bytes.Buffer
				log := zerowrap.Logger{Logger: zerolog.New(&out).Level(zerolog.InfoLevel)}
				assert.False(t, s.copy(42, clipboard, time.Now(), log))
				assert.Zero(t, out.Len())
				assert.Equal(t, tc.err == nil, s.copy(1, clipboard, time.Now(), log))
				assert.Contains(t, out.String(), `"result":"`+tc.result+`"`)
				assert.Contains(t, out.String(), `"component":"overlay"`)
				assert.NotContains(t, out.String(), "private")
				if tc.err != nil {
					assert.Equal(t, iconCopy, s.entries[0].icon(time.Now()))
					return
				}
				assert.Equal(t, iconCheck, s.entries[0].icon(time.Now()))
				s.hover(true, time.Now())
				time.Sleep(copyFeedback - time.Millisecond)
				assert.Equal(t, iconCheck, s.entries[0].icon(time.Now()))
				time.Sleep(time.Millisecond)
				assert.Equal(t, iconCopy, s.entries[0].icon(time.Now()))
			})
		})
	}
}

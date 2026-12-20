package gui

import (
	"fmt"
	"time"

	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
)

// Clipboard offers text using the current Wayland input serial.
type Clipboard interface{ SetClipboardText([]byte) error }

const copyFeedback = 1500 * time.Millisecond

func copyKey(id uint64) string { return fmt.Sprintf("copy-%d", id) }

func (e stackEntry) icon(now time.Time) bubbleIcon {
	if now.Before(e.copiedUntil) {
		return iconCheck
	}
	return iconCopy
}

func (s *messageStack) copy(id uint64, clipboard Clipboard, now time.Time, log zerowrap.Logger) bool {
	for i := range s.entries {
		e := &s.entries[i]
		if e.id != id {
			continue
		}
		event := log.Info().Str("component", "overlay").Str("id", fmt.Sprint(id))
		if err := clipboard.SetClipboardText([]byte(e.message.full)); err != nil {
			event.Str("result", "error").Str("err", domain.ErrorClass(err)).Msg("bubble copy")
			return false
		}
		e.copiedUntil = now.Add(copyFeedback)
		event.Str("result", "ok").Msg("bubble copy")
		return true
	}
	return false
}

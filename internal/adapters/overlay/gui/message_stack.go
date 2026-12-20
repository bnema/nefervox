package gui

import (
	"strconv"
	"time"
	"unicode/utf8"

	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/core"
)

const (
	stackLimit = 5
	stackHold  = 8 * time.Second
	stackFade  = 600 * time.Millisecond
)

// messageStack is owned by the render goroutine. Callers supply the clock
// so animations and expiry can be advanced without background timers.
type messageStack struct {
	entries []stackEntry // newest first, regardless of pill position
	nextID  uint64
	paused  time.Time
	log     zerowrap.Logger
}

type stackEntry struct {
	message     bubbleMessage
	id          uint64
	fadeAt      time.Time
	fading      bool
	from        float64
	target      int
	slideAt     time.Time
	enteredAt   time.Time
	copiedUntil time.Time
	// blocks is a report's Markdown, parsed once: the view runs every frame.
	blocks []mdBlock
}

func (e stackEntry) slot(now time.Time) float64 {
	p := min(1, max(0, float64(now.Sub(e.slideAt))/float64(bubbleIn)))
	return float64(e.target) + (e.from-float64(e.target))*(1-p)*(1-p)
}

func (s *messageStack) opacity(e stackEntry, now time.Time) float64 {
	if e.fadeAt.IsZero() {
		return 1
	}
	age := s.fadeClock(now).Sub(e.fadeAt)
	return 1 - min(1, max(0, float64(age)/float64(stackFade)))
}

func (s *messageStack) fadeClock(now time.Time) time.Time {
	if !s.paused.IsZero() {
		return s.paused
	}
	return now
}

func (s *messageStack) add(message bubbleMessage, now time.Time) {
	if message.text == "" {
		return
	}
	var blocks []mdBlock
	if message.kind == bubbleReport {
		// A report of only blanks and controls has nothing to show.
		if blocks = parseMarkdown(message.text); len(blocks) == 0 {
			return
		}
	}
	s.expire(now)
	hold := stackHold
	if message.kind == bubbleError {
		hold = core.ErrorDisplayDuration(message.full)
	}
	s.nextID++
	entry := stackEntry{message: message, id: s.nextID, fadeAt: s.fadeClock(now).Add(hold), slideAt: now, enteredAt: now}
	if message.kind == bubbleConfirm {
		s.resolve(now)
		entry.fadeAt = time.Time{}
	}
	if message.kind == bubbleReport {
		entry.fadeAt = time.Time{}
		entry.blocks = blocks
	}
	if len(s.entries) == stackLimit {
		s.removed(s.entries[stackLimit-1], "capacity")
		s.entries = s.entries[:stackLimit-1]
	}
	s.entries = append(s.entries, stackEntry{})
	copy(s.entries[1:], s.entries)
	s.entries[0] = entry
	s.log.Info().Str("component", "overlay").Str("id", strconv.FormatUint(entry.id, 10)).Str("kind", message.kind.String()).Int("len", utf8.RuneCountInString(message.full)).Msg("bubble shown")
	s.log.Debug().Str("component", "overlay").Str("id", strconv.FormatUint(entry.id, 10)).Str("text", message.full).Msg("bubble text")
	s.retarget(now)
}

func (s *messageStack) retarget(now time.Time) {
	for i := range s.entries {
		e := &s.entries[i]
		if e.target != i {
			e.from, e.target, e.slideAt = e.slot(now), i, now
		}
	}
}

func (s *messageStack) expire(now time.Time) {
	kept := s.entries[:0]
	for _, e := range s.entries {
		if !e.fadeAt.IsZero() && !e.fading && !s.fadeClock(now).Before(e.fadeAt) {
			e.fading = true
			s.log.Info().Str("component", "overlay").Str("id", strconv.FormatUint(e.id, 10)).Msg("bubble fade")
		}
		if s.opacity(e, now) > 0 {
			kept = append(kept, e)
		} else {
			s.removed(e, "expired")
		}
	}
	clear(s.entries[len(kept):])
	s.entries = kept
	s.retarget(now)
}

// hover freezes fade age (even mid-fade), not the layout slide. Entries
// arriving during hover get their full reading time after the pointer leaves.
func (s *messageStack) hover(on bool, now time.Time) {
	if on && s.paused.IsZero() {
		s.expire(now)
		s.paused = now
		s.log.Info().Str("component", "overlay").Msg("bubble hover pause")
	} else if !on && !s.paused.IsZero() {
		for i := range s.entries {
			if !s.entries[i].fadeAt.IsZero() {
				s.entries[i].fadeAt = s.entries[i].fadeAt.Add(now.Sub(s.paused))
			}
		}
		s.paused = time.Time{}
		s.log.Info().Str("component", "overlay").Msg("bubble hover resume")
	}
}

func (s *messageStack) removed(e stackEntry, reason string) {
	s.log.Info().Str("component", "overlay").Str("id", strconv.FormatUint(e.id, 10)).Str("reason", reason).Msg("bubble removed")
}

func (s *messageStack) resolve(now time.Time) {
	kept := s.entries[:0]
	for _, e := range s.entries {
		if e.message.kind == bubbleConfirm {
			s.removed(e, "resolved")
		} else {
			kept = append(kept, e)
		}
	}
	clear(s.entries[len(kept):])
	s.entries = kept
	s.retarget(now)
}

func (s *messageStack) reportID() uint64 {
	for _, e := range s.entries {
		if e.message.kind == bubbleReport {
			return e.id
		}
	}
	return 0
}

func (s *messageStack) dismissReport(id uint64, now time.Time) bool {
	for i, e := range s.entries {
		if e.id == id && e.message.kind == bubbleReport {
			s.removed(e, "dismissed")
			copy(s.entries[i:], s.entries[i+1:])
			s.entries[len(s.entries)-1] = stackEntry{}
			s.entries = s.entries[:len(s.entries)-1]
			s.retarget(now)
			return true
		}
	}
	return false
}

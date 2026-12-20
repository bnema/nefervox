package desktop

import (
	"fmt"

	"bnema.dev/nefervox/internal/domain"
)

// Authorize checks the command's grant against the currently focused window.
func (x *executor) Authorize(a domain.Action) (string, bool) {
	if !domain.IsHand(a.Tool) || x.handMode == "off" || x.handMode == "yolo" {
		return "", false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	w, _ := x.client.Snapshot().Focused()
	if x.handGranted && w.ID == x.grantedWindow {
		return "", false
	}
	name := cleanText(w.AppID, maxAppIDRunes)
	if name == "" {
		name = fmt.Sprintf("window %d", w.ID)
	}
	return fmt.Sprintf("Let the agent click and type in %q?", name), true
}

// Granted records approval for the focused window for this command only.
func (x *executor) Granted(a domain.Action) {
	if !domain.IsHand(a.Tool) || x.handMode == "off" || x.handMode == "yolo" {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.grantedWindow = focusedID(x.client.Snapshot())
	x.handGranted = true
}

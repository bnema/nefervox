package desktop

import (
	"fmt"

	"bnema.dev/nefervox/internal/domain"
)

type launchGrant struct {
	id       string
	approved bool
}

type handTarget struct {
	output string
	window uint64
}

func (x *executor) target(m model) handTarget {
	if x.looker != nil {
		if look, ok := x.looker.last(); ok && look.output == m.FocusedOutput() {
			return handTarget{look.output, focusedID(m)}
		}
	}
	return handTarget{}
}

func (x *executor) Authorize(a domain.Action) (string, bool) {
	if a.Tool == domain.ToolLaunch {
		x.authMu.Lock()
		defer x.authMu.Unlock()
		x.launchGrant = launchGrant{}
		entry, ok := x.catalog[a.App]
		if !ok || x.handMode == "off" || x.handMode == "yolo" {
			return "", false
		}
		x.launchGrant.id = a.App
		return fmt.Sprintf("Let the agent open %s (%s)?", entry.Name, a.App), true
	}
	if !domain.IsHand(a.Tool) || x.handMode == "off" || x.handMode == "yolo" {
		return "", false
	}
	x.authMu.Lock()
	defer x.authMu.Unlock()
	x.prompted = handTarget{}
	m := x.client.Snapshot()
	target := x.target(m)
	if target.output == "" || x.grantedScreens[target.output] {
		return "", false
	}
	x.prompted = target
	w, _ := m.Focused()
	name := cleanText(w.AppID, maxAppIDRunes)
	if name == "" {
		name = fmt.Sprintf("window %d", w.ID)
	}
	return fmt.Sprintf("Let the agent click and type on screen %s (focused: %q)?", cleanText(target.output, 32), name), true
}

func (x *executor) Granted(a domain.Action) {
	if a.Tool == domain.ToolLaunch {
		x.authMu.Lock()
		defer x.authMu.Unlock()
		if x.launchGrant.id != "" && x.launchGrant.id == a.App {
			x.launchGrant.approved = true
		}
		return
	}
	if !domain.IsHand(a.Tool) || x.handMode == "off" || x.handMode == "yolo" {
		return
	}
	x.authMu.Lock()
	defer x.authMu.Unlock()
	prompted := x.prompted
	x.prompted = handTarget{}
	if prompted.output == "" || prompted != x.target(x.client.Snapshot()) {
		return
	}
	if x.grantedScreens == nil {
		x.grantedScreens = make(map[string]bool)
	}
	x.grantedScreens[prompted.output] = true
}

func (x *executor) checkHand(output string, keyboard bool) error {
	m, err := x.guard.checkedSnapshot()
	if err != nil {
		return err
	}
	x.authMu.Lock()
	defer x.authMu.Unlock()
	if m.FocusedOutput() == "" {
		return fmt.Errorf("cannot tell which screen has focus; look again: %w", domain.ErrActionFailed)
	}
	target := x.target(m)
	if target.output == "" || target.output != output {
		return fmt.Errorf("%w: call look first", domain.ErrActionFailed)
	}
	if x.handMode != "yolo" && !x.grantedScreens[output] {
		return fmt.Errorf("%w: screen input is not confirmed", domain.ErrActionFailed)
	}
	if keyboard && target.window == 0 {
		return fmt.Errorf("%w: no focused window", domain.ErrActionFailed)
	}
	return nil
}

// takeLaunchGrant consumes approval even if the launch subsequently fails.
func (x *executor) takeLaunchGrant(id string) error {
	x.authMu.Lock()
	defer x.authMu.Unlock()
	grant := x.launchGrant
	x.launchGrant = launchGrant{}
	if x.handMode == "off" || !x.HasApp(id) {
		return fmt.Errorf("%w: app is not in the launch catalog", domain.ErrActionFailed)
	}
	if x.handMode != "yolo" && !(grant.approved && grant.id == id) {
		return fmt.Errorf("%w: launch is not confirmed", domain.ErrActionFailed)
	}
	return nil
}

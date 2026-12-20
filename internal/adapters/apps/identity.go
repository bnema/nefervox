package apps

import (
	"path/filepath"
	"strings"
)

// MatchesAppID reports whether a compositor's app ID identifies this entry.
func (e Entry) MatchesAppID(appID string) bool {
	if appID == "" {
		return false
	}
	id := strings.TrimSuffix(e.ID, ".desktop")
	last := id[strings.LastIndexByte(id, '.')+1:]
	return strings.EqualFold(appID, id) || strings.EqualFold(appID, last) ||
		strings.EqualFold(appID, e.startupWMClass) || strings.EqualFold(appID, e.execAppID())
}

func (e Entry) execAppID() string {
	if len(e.argv) == 0 {
		return ""
	}
	program := filepath.Base(e.argv[0])
	if program == "flatpak" && len(e.argv) > 1 && e.argv[1] == "run" {
		for _, arg := range e.argv[2:] {
			if !strings.HasPrefix(arg, "-") {
				return arg
			}
		}
		return ""
	}
	return program
}

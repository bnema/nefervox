package apps

import (
	"path/filepath"
	"strings"
)

// MatchesAppID correlates a compositor app ID with a catalog entry. App IDs
// are not authenticated; this is a heuristic, not proof of process identity.
func (e Entry) MatchesAppID(appID string, catalog map[string]Entry) bool {
	if appID == "" {
		return false
	}
	if strings.EqualFold(appID, e.desktopAppID()) {
		return true
	}
	startupMatch := strings.EqualFold(appID, e.startupWMClass)
	if !startupMatch && (genericAppID(appID) || !e.aliasAppID(appID)) {
		return false
	}
	for id, other := range catalog {
		if id != e.ID && (other.exactAppID(appID) || !startupMatch && other.aliasAppID(appID)) {
			return false
		}
	}
	return true
}

func (e Entry) exactAppID(appID string) bool {
	return strings.EqualFold(appID, e.desktopAppID()) || strings.EqualFold(appID, e.startupWMClass)
}

func (e Entry) desktopAppID() string {
	if len(e.ID) >= len(".desktop") && strings.EqualFold(e.ID[len(e.ID)-len(".desktop"):], ".desktop") {
		return e.ID[:len(e.ID)-len(".desktop")]
	}
	return e.ID
}

func (e Entry) aliasAppID(appID string) bool {
	id := e.desktopAppID()
	return strings.EqualFold(appID, id[strings.LastIndexByte(id, '.')+1:]) || strings.EqualFold(appID, e.execAppID())
}

func genericAppID(appID string) bool {
	name := strings.ToLower(appID)
	switch name {
	case "env", "electron", "java", "node", "sh", "bash", "flatpak", "wine", "mono", "dotnet", "editor", "app", "browser":
		return true
	}
	return strings.HasPrefix(name, "python")
}

func (e Entry) execAppID() string {
	if len(e.argv) == 0 {
		return ""
	}
	program := filepath.Base(e.argv[0])
	if strings.EqualFold(program, "flatpak") {
		return flatpakRunID(e.argv[1:])
	}
	return program
}

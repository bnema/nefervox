package apps

import (
	"path/filepath"
	"strings"
)

// commandCapable is a best-effort filter for common command-running apps.
func commandCapable(argv []string) bool {
	for len(argv) > 0 {
		program := strings.ToLower(filepath.Base(argv[0]))
		switch program {
		case "env":
			argv = argv[1:]
			for len(argv) > 0 {
				if argv[0] == "--" {
					argv = argv[1:]
					break
				}
				if !strings.Contains(argv[0], "=") || strings.HasPrefix(argv[0], "-") {
					break
				}
				argv = argv[1:]
			}
			// Unknown env options may change which command actually runs.
			if len(argv) == 0 || strings.HasPrefix(argv[0], "-") {
				return true
			}
		case "flatpak":
			if len(argv) < 2 || argv[1] != "run" {
				return true
			}
			for _, arg := range argv[2:] {
				if strings.HasPrefix(arg, "--command=") || arg == "--command" {
					return true
				}
				if strings.HasPrefix(arg, "-") {
					continue
				}
				appID, _, _ := strings.Cut(strings.TrimPrefix(arg, "app/"), "/")
				return terminalName(strings.ToLower(appID[strings.LastIndexByte(appID, '.')+1:]))
			}
			return true
		default:
			switch program {
			case "sh", "bash", "dash", "zsh", "fish", "ksh", "csh", "tcsh", "nu", "perl", "ruby", "node", "php":
				return true
			}
			return terminalName(program) || strings.HasPrefix(program, "python") || strings.HasPrefix(program, "lua")
		}
	}
	return false
}

func terminalName(name string) bool {
	switch name {
	case "foot", "kitty", "alacritty", "wezterm", "ghostty", "konsole", "gnome-terminal", "xterm", "urxvt", "st", "terminator", "tilix", "xfce4-terminal", "ptyxis", "blackbox", "contour", "rio", "footclient", "kgx":
		return true
	}
	return false
}

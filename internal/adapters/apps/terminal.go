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
			argv = envCommand(argv[1:])
			if len(argv) == 0 {
				return true
			}
		case "flatpak":
			id := flatpakRunID(argv[1:])
			return id == "" || terminalName(strings.ToLower(id[strings.LastIndexByte(id, '.')+1:]))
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

// envCommand recognizes options before assignments, including assignments
// after --. Unrecognized or missing operands leave the command ambiguous.
func envCommand(args []string) []string {
options:
	for len(args) > 0 {
		opt, value, inline := strings.Cut(args[0], "=")
		switch opt {
		case "--":
			if inline {
				return nil
			}
			args = args[1:]
			break options
		case "-", "-i", "--ignore-environment":
			if inline {
				return nil
			}
		case "-u", "-C", "--unset", "--chdir":
			if inline {
				if value == "" || !strings.HasPrefix(opt, "--") {
					return nil
				}
			} else {
				if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "-") {
					return nil
				}
				args = args[1:]
			}
		default:
			if strings.HasPrefix(opt, "-") {
				return nil
			} // includes split-string
			break options
		}
		args = args[1:]
	}
	for len(args) > 0 {
		name, _, assignment := strings.Cut(args[0], "=")
		if !assignment {
			break
		}
		if name == "" || strings.HasPrefix(name, "-") {
			return nil
		}
		args = args[1:]
	}
	if len(args) > 0 && (args[0] == "" || strings.HasPrefix(args[0], "-")) {
		return nil
	}
	return args
}

// flatpakRunID returns an app ID only for recognized run syntax. Command
// overrides and unknown options are deliberately not interpreted.
func flatpakRunID(args []string) string {
	if len(args) == 0 || args[0] != "run" {
		return ""
	}
	args = args[1:]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opt, value, inline := strings.Cut(args[0], "=")
		if opt == "--" && !inline {
			args = args[1:]
			break
		}
		switch opt {
		case "--branch", "--arch", "--runtime", "--runtime-version", "--cwd", "--installation":
			if inline {
				if value == "" {
					return ""
				}
			} else {
				if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "-") {
					return ""
				}
				args = args[1:]
			}
		case "--user", "--system", "--file-forwarding", "--no-a11y-bus", "--no-documents-portal":
			if inline {
				return ""
			}
		default:
			return ""
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return ""
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(args[0], "app/"), "/")
	if strings.HasPrefix(id, "-") {
		return ""
	}
	return id
}

func terminalName(name string) bool {
	switch name {
	case "foot", "kitty", "alacritty", "wezterm", "ghostty", "konsole", "gnome-terminal", "xterm", "urxvt", "st", "terminator", "tilix", "xfce4-terminal", "ptyxis", "blackbox", "contour", "rio", "footclient", "kgx":
		return true
	}
	return false
}

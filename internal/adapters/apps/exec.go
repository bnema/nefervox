package apps

import (
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type execMetadata struct{ icon, name, path string }

var errInvalidExec = errors.New("invalid desktop Exec")

// parseExec applies desktop-entry string escapes first, then tokenizes the
// command line. Nothing is evaluated by a shell.
func parseExec(raw string, meta execMetadata) ([]string, error) {
	s := unescape(raw)
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return nil, errInvalidExec
	}
	var argv []string
	flatpak := false
	fileCodes := 0
	for s = strings.TrimLeft(s, " \t"); s != ""; s = strings.TrimLeft(s, " \t") {
		var arg string
		var quoted bool
		var err error
		arg, s, quoted, err = execToken(s)
		if err != nil {
			return nil, err
		}
		if len(argv) == 0 {
			program, dropped, err := expandExec(arg, quoted, &fileCodes)
			if err != nil || dropped || program == "" || strings.ContainsRune(program, '=') {
				return nil, errInvalidExec
			}
			argv = append(argv, program)
			flatpak = filepath.Base(program) == "flatpak"
			continue
		}
		// Flatpak wraps forwarded file/URL operands in delimiters. Strip the
		// entire forwarding group, not unrelated occurrences of @ in arguments.
		if flatpak && !quoted && (arg == "@@" || arg == "@@u") {
			operand, rest, q1, err := execToken(strings.TrimLeft(s, " \t"))
			if err != nil {
				return nil, err
			}
			end, rest, q2, err := execToken(strings.TrimLeft(rest, " \t"))
			if err != nil || q1 || q2 || end != "@@" ||
				(arg == "@@u" && operand != "%u" && operand != "%U") ||
				(arg == "@@" && operand != "%f" && operand != "%F") {
				return nil, errInvalidExec
			}
			fileCodes++
			if fileCodes > 1 {
				return nil, errInvalidExec
			}
			s = rest
			continue
		}
		if !quoted {
			switch arg {
			case "%i":
				if meta.icon != "" {
					argv = append(argv, "--icon", meta.icon)
				}
				continue
			case "%c":
				argv = append(argv, meta.name)
				continue
			case "%k":
				argv = append(argv, meta.path)
				continue
			}
		}
		value, dropped, err := expandExec(arg, quoted, &fileCodes)
		if err != nil {
			return nil, err
		}
		if value != "" || !dropped {
			argv = append(argv, value)
		}
	}
	if len(argv) == 0 {
		return nil, errInvalidExec
	}
	return argv, nil
}

func execToken(s string) (arg, rest string, quoted bool, err error) {
	if s == "" {
		return "", "", false, errInvalidExec
	}
	if s[0] != '"' {
		end := strings.IndexAny(s, " \t")
		if end < 0 {
			end = len(s)
		}
		if strings.ContainsAny(s[:end], "\n\r\"'\\><~|&;$*?#()`") {
			return "", "", false, errInvalidExec
		}
		return s[:end], s[end:], false, nil
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			rest := s[i+1:]
			if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
				return "", "", false, errInvalidExec
			}
			return b.String(), rest, true, nil
		case '\\':
			i++
			if i == len(s) || !strings.ContainsRune("\"`$\\", rune(s[i])) {
				return "", "", false, errInvalidExec
			}
			c = s[i]
		case '$', '`':
			return "", "", false, errInvalidExec
		}
		b.WriteByte(c)
	}
	return "", "", false, errInvalidExec
}

func expandExec(arg string, quoted bool, fileCodes *int) (string, bool, error) {
	var b strings.Builder
	dropped := false
	for i := 0; i < len(arg); i++ {
		if arg[i] != '%' {
			b.WriteByte(arg[i])
			continue
		}
		i++
		if i == len(arg) {
			return "", false, errInvalidExec
		}
		code := arg[i]
		switch {
		case code == '%':
			b.WriteByte('%')
		case !quoted && strings.ContainsRune("fFuUdDnNvm", rune(code)):
			if strings.ContainsRune("FU", rune(code)) && len(arg) != 2 {
				return "", false, errInvalidExec
			}
			if strings.ContainsRune("fFuU", rune(code)) {
				(*fileCodes)++
				if *fileCodes > 1 {
					return "", false, errInvalidExec
				}
			}
			dropped = true
		default:
			return "", false, errInvalidExec
		}
	}
	return b.String(), dropped, nil
}

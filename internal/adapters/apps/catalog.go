// Package apps reads the desktop application menu.
package apps

import (
	"bufio"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"bnema.dev/zerowrap"
)

// Options explicitly supplies the desktop's environment. Scan does not consult
// the process environment or fall back to the user's data directories.
type Options struct {
	DataDirs       []string // in precedence order, without the applications suffix
	Locale         string
	Desktop        string // colon-separated XDG_CURRENT_DESKTOP
	Path           string // PATH used for Exec and TryExec
	AllowTerminals bool
	Log            zerowrap.Logger
}

// Entry is an installed application and its adapter-private launch metadata.
type Entry struct {
	ID, Name       string
	startupWMClass string
	argv           []string
	cwd            string
}

// Scan returns the visible application menu, sorted by name and then by ID.
func Scan(opts Options) []Entry {
	start := time.Now()
	var entries []Entry
	seen := make(map[string]bool)
	locales := localeKeys(opts.Locale)
	desktops := strings.Split(opts.Desktop, ":")
	scanned := 0
	for _, dir := range opts.DataDirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		root := filepath.Join(dir, "applications")
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if path == root {
				if d.IsDir() {
					scanned++
				}
				return nil
			}
			if d.IsDir() || !strings.HasSuffix(path, ".desktop") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return nil
			}
			id := strings.ReplaceAll(filepath.ToSlash(rel), "/", "-")
			if seen[id] || strings.ContainsFunc(id, unsafeText) {
				return nil
			}
			seen[id] = true
			if entry, ok := readEntry(path, id, opts, locales, desktops); ok {
				entries = append(entries, entry)
			}
			return nil
		})
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		if n := strings.Compare(a.Name, b.Name); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	log := opts.Log.WithField(zerowrap.FieldComponent, "apps")
	log.Info().Int("catalog_size", len(entries)).Int("dirs_scanned", scanned).Dur("elapsed", time.Since(start)).Msg("scanned application catalog")
	return entries
}

func readEntry(path, id string, opts Options, locales, desktops []string) (Entry, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Entry{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return Entry{}, false
	}
	defer f.Close()
	keys := make(map[string]string)
	inEntry := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") {
			if inEntry {
				break
			}
			inEntry = line == "[Desktop Entry]"
			continue
		}
		if !inEntry || strings.HasPrefix(line, "#") {
			continue
		}
		if key, val, ok := strings.Cut(line, "="); ok {
			keys[strings.TrimSpace(key)] = strings.TrimSpace(val)
		}
	}
	if scanner.Err() != nil || keys["Type"] != "Application" || keys["Exec"] == "" ||
		keys["Hidden"] == "true" || keys["NoDisplay"] == "true" || keys["Terminal"] == "true" ||
		(!opts.AllowTerminals && slices.Contains(strings.Split(keys["Categories"], ";"), "TerminalEmulator")) ||
		(keys["OnlyShowIn"] != "" && !matchesDesktop(keys["OnlyShowIn"], desktops)) || matchesDesktop(keys["NotShowIn"], desktops) {
		return Entry{}, false
	}
	if try := unescape(keys["TryExec"]); try != "" {
		if _, err := resolveExecutable(try, opts.Path); err != nil {
			return Entry{}, false
		}
	}
	name := keys["Name"]
	for _, key := range locales {
		if localized := keys[key]; localized != "" {
			name = localized
			break
		}
	}
	name = unescape(name)
	var clean strings.Builder
	count := 0
	for _, r := range name {
		if unsafeText(r) {
			continue
		}
		clean.WriteRune(r)
		count++
		if count == 60 {
			break
		}
	}
	if clean.Len() == 0 {
		return Entry{}, false
	}
	if strings.ContainsRune(name, 0) || strings.ContainsRune(keys["Icon"], 0) {
		return Entry{}, false
	}
	argv, err := parseExec(keys["Exec"], execMetadata{icon: unescape(keys["Icon"]), name: name, path: path})
	if err != nil {
		return Entry{}, false
	}
	if !opts.AllowTerminals && commandCapable(argv) {
		return Entry{}, false
	}
	argv[0], err = resolveExecutable(argv[0], opts.Path)
	if err != nil {
		return Entry{}, false
	}
	return Entry{ID: id, Name: clean.String(), startupWMClass: keys["StartupWMClass"], argv: argv, cwd: unescape(keys["Path"])}, true
}

func unsafeText(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

func matchesDesktop(list string, desktops []string) bool {
	for _, item := range strings.Split(list, ";") {
		if item != "" && slices.Contains(desktops, item) {
			return true
		}
	}
	return false
}

var unescaper = strings.NewReplacer(`\s`, " ", `\n`, "\n", `\t`, "\t", `\r`, "\r", `\\`, `\`)

func unescape(value string) string { return unescaper.Replace(value) }

// LookPath on an absolute candidate checks executability without consulting
// the process PATH or accepting a candidate relative to the working directory.
func resolveExecutable(program, path string) (string, error) {
	if filepath.IsAbs(program) {
		return exec.LookPath(program)
	}
	if program == "" || strings.ContainsRune(program, '/') {
		return "", exec.ErrNotFound
	}
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if resolved, err := exec.LookPath(strings.TrimRight(dir, "/") + "/" + program); err == nil {
			return resolved, nil
		}
	}
	return "", exec.ErrNotFound
}

func localeKeys(locale string) []string {
	base, modifier, _ := strings.Cut(locale, "@")
	base, _, _ = strings.Cut(base, ".")
	lang, country, _ := strings.Cut(base, "_")
	if lang == "" || lang == "C" || lang == "POSIX" {
		return nil
	}
	var keys []string
	add := func(s string) { keys = append(keys, "Name["+s+"]") }
	if country != "" && modifier != "" {
		add(base + "@" + modifier)
	}
	if country != "" {
		add(base)
	}
	if modifier != "" {
		add(lang + "@" + modifier)
	}
	add(lang)
	return keys
}

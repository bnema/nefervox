package apps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScan(t *testing.T) {
	const entry = "[Desktop Entry]\nType=Application\nName=Base\nExec=never-started\n"
	for _, tc := range []struct {
		name, filename, upper, lower string
		terminals                    bool
		want                         []Entry
	}{
		{name: "precedence", upper: entry, lower: strings.Replace(entry, "Base", "Lower", 1), want: []Entry{{ID: "test.desktop", Name: "Base"}}},
		{name: "hidden masks lower", upper: entry + "Hidden=true\n", lower: entry},
		{name: "no display", upper: entry + "NoDisplay=true\n"},
		{name: "requires terminal", upper: entry + "Terminal=true\n", terminals: true},
		{name: "terminal filtered", upper: entry + "Categories=System;TerminalEmulator;\n"},
		{name: "terminal allowed", upper: entry + "Categories=System;TerminalEmulator;\n", terminals: true, want: []Entry{{ID: "test.desktop", Name: "Base"}}},
		{name: "missing TryExec", upper: entry + "TryExec=missing\n"},
		{name: "nonexecutable TryExec", upper: entry + "TryExec=nonexecutable\n"},
		{name: "executable TryExec", upper: entry + "TryExec=available\n", want: []Entry{{ID: "test.desktop", Name: "Base"}}},
		{name: "only show mismatch", upper: entry + "OnlyShowIn=Other;\n"},
		{name: "only show match", upper: entry + "OnlyShowIn=Second;\n", want: []Entry{{ID: "test.desktop", Name: "Base"}}},
		{name: "not show match", upper: entry + "NotShowIn=Second;\n"},
		{name: "not show mismatch", upper: entry + "NotShowIn=Other;\n", want: []Entry{{ID: "test.desktop", Name: "Base"}}},
		{name: "localized", upper: entry + "Name[fr]=Langue\nName[fr_CA]=Pays\nName[fr_CA@variant]=Variante\n", want: []Entry{{ID: "test.desktop", Name: "Variante"}}},
		{name: "locale fallback", upper: entry + "Name[fr]=Langue\nName[fr@variant]=Variante\n", want: []Entry{{ID: "test.desktop", Name: "Variante"}}},
		{name: "sanitize", upper: entry + "Name[fr]=A\\n\x01\u202e" + strings.Repeat("é", 65) + "\n", want: []Entry{{ID: "test.desktop", Name: "A" + strings.Repeat("é", 59)}}},
		{name: "subdir id", filename: "vendor/test.desktop", upper: entry, want: []Entry{{ID: "vendor-test.desktop", Name: "Base"}}},
		{name: "relative Exec", upper: strings.Replace(entry, "Exec=never-started", "Exec=./never-started", 1)},
		{name: "missing Exec program", upper: strings.Replace(entry, "Exec=never-started", "Exec=missing", 1)},
		{name: "nonexecutable Exec program", upper: strings.Replace(entry, "Exec=never-started", "Exec=nonexecutable", 1)},
		{name: "invalid Exec", upper: strings.Replace(entry, "Exec=never-started", "Exec=never-started %z", 1)},
		{name: "DBus only", upper: strings.Replace(entry, "Exec=never-started", "DBusActivatable=true", 1)},
		{name: "not application", upper: strings.Replace(entry, "Type=Application", "Type=Link", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upper, lower, bin := t.TempDir(), t.TempDir(), t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(bin, "never-started"), nil, 0700))
			require.NoError(t, os.WriteFile(filepath.Join(bin, "available"), nil, 0700))
			require.NoError(t, os.WriteFile(filepath.Join(bin, "nonexecutable"), nil, 0600))
			filename := tc.filename
			if filename == "" {
				filename = "test.desktop"
			}
			for _, file := range []struct{ root, data string }{{upper, tc.upper}, {lower, tc.lower}} {
				if file.data == "" {
					continue
				}
				path := filepath.Join(file.root, "applications", filename)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte(file.data), 0600))
			}
			got := Scan(Options{DataDirs: []string{upper, lower}, Locale: "fr_CA.UTF-8@variant", Desktop: "First:Second", Path: bin, AllowTerminals: tc.terminals})
			for i := range got {
				require.Equal(t, filepath.Join(bin, "never-started"), got[i].argv[0])
				got[i] = Entry{ID: got[i].ID, Name: got[i].Name}
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestResolveExecutable(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "program"), nil, 0700))
	}
	t.Setenv("PATH", second)
	for _, tc := range []struct{ name, program, path, want string }{
		{"absolute", filepath.Join(first, "program"), "", filepath.Join(first, "program")},
		{"bare", "program", ":relative:" + first + ":" + second, filepath.Join(first, "program")},
		{"relative slash", "./program", first, ""},
		{"relative PATH only", "program", ":.:relative", ""},
		{"no fallback to process PATH", "program", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveExecutable(tc.program, tc.path)
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestScanExecMetadata(t *testing.T) {
	root := t.TempDir()
	program := filepath.Join(root, "never-started")
	require.NoError(t, os.WriteFile(program, nil, 0700))
	dir := filepath.Join(root, "applications")
	require.NoError(t, os.Mkdir(dir, 0700))
	path := filepath.Join(dir, "test app.desktop")
	require.NoError(t, os.WriteFile(path, []byte("[Desktop Entry]\nType=Application\nName=Base\nName[fr]=Nom\\sTraduit\nIcon=app\\sicon\nExec=never-started %i %c %k\n"), 0600))
	entries := Scan(Options{DataDirs: []string{root}, Locale: "fr_FR", Path: root})
	require.Len(t, entries, 1)
	require.Equal(t, []string{program, "--icon", "app icon", "Nom Traduit", path}, entries[0].argv)
}

func TestScanCommandCapable(t *testing.T) {
	for _, tc := range []struct {
		exec    string
		blocked bool
	}{
		{"foot", true}, {"/usr/bin/bash", true}, {"python3.14", true}, {"lua5.4", true},
		{"env A=b node", true}, {"env A=b env C=d fish", true}, {"env -- footclient", true},
		{"flatpak run --arch=x86_64 org.gnome.Ptyxis", true}, {"env A=b flatpak run org.kde.Konsole", true},
		{"flatpak run --command=sh org.example.Editor", true},
		{"env -- A=b sh", true}, {"env -i -- A=b editor", false}, {"env - A=b sh", true},
		{"env -u NAME -C /tmp A=b sh", true}, {"env --unset=NAME --chdir=/tmp editor", false},
		{"env -S sh", true}, {"env --split-string=editor", true}, {"env -u -- editor", true},
		{"flatpak run --branch stable --arch x86_64 org.gnome.Ptyxis", true},
		{"flatpak run --runtime org.example.Platform --cwd /tmp app/org.example.Editor/x86_64/stable", false},
		{"flatpak run --command sh org.example.Editor", true},
		{"flatpak run --unknown value org.example.Editor", true}, {"flatpak run --arch", true},
		{"editor", false}, {"env A=b editor", false}, {"flatpak run org.example.Editor", false},
	} {
		t.Run(tc.exec, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "applications")
			require.NoError(t, os.Mkdir(dir, 0700))
			words := strings.Fields(tc.exec)
			// Give absolute fixture commands a temporary replacement path too.
			program := filepath.Join(root, filepath.Base(words[0]))
			require.NoError(t, os.WriteFile(program, nil, 0700))
			if filepath.IsAbs(words[0]) {
				words[0] = program
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "test.desktop"), []byte("[Desktop Entry]\nType=Application\nName=App\nExec="+strings.Join(words, " ")+"\n"), 0600))
			opts := Options{DataDirs: []string{root}, Path: root}
			require.Equal(t, !tc.blocked, len(Scan(opts)) == 1)
			opts.AllowTerminals = true
			require.Len(t, Scan(opts), 1)
		})
	}
}

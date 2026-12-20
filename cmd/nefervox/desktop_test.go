package main

import (
	"testing"

	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/require"
)

func TestAppOptions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		env    map[string]string
		dirs   []string
		locale string
	}{
		{"defaults", map[string]string{"HOME": "/test/home", "LANG": "de_DE.UTF-8"}, []string{"/test/home/.local/share", "/usr/local/share", "/usr/share"}, "de_DE.UTF-8"},
		{"overrides", map[string]string{"XDG_DATA_HOME": "/test/data", "XDG_DATA_DIRS": "/test/one:relative::/test/two", "LC_MESSAGES": "fr_CA", "LANG": "C"}, []string{"/test/data", "/test/one", "/test/two"}, "fr_CA"},
		{"invalid home and locale override", map[string]string{"HOME": "relative", "XDG_DATA_HOME": "relative", "XDG_DATA_DIRS": "/test/one", "LC_ALL": "C", "LC_MESSAGES": "fr"}, []string{"/test/one"}, "C"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.env["XDG_CURRENT_DESKTOP"] = "Test:Other"
			tc.env["PATH"] = "/test/bin"
			opts := appOptions(func(key string) string { return tc.env[key] }, true, zerowrap.Logger{})
			require.Equal(t, tc.dirs, opts.DataDirs)
			require.Equal(t, tc.locale, opts.Locale)
			require.Equal(t, "Test:Other", opts.Desktop)
			require.Equal(t, "/test/bin", opts.Path)
			require.True(t, opts.AllowTerminals)
		})
	}
}

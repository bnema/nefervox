package apps

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMatchesAppID(t *testing.T) {
	for _, tc := range []struct {
		entry Entry
		id    string
		want  bool
	}{
		{Entry{ID: "org.mozilla.Firefox.desktop"}, "ORG.MOZILLA.FIREFOX", true},
		{Entry{ID: "org.mozilla.Firefox.desktop"}, "firefox", true},
		{Entry{startupWMClass: "Special"}, "special", true},
		{Entry{argv: []string{"/usr/bin/firefox"}}, "Firefox", true},
		{Entry{argv: []string{"/usr/bin/flatpak", "run", "--arch=x86_64", "org.test.Browser"}}, "org.test.browser", true},
		{Entry{argv: []string{"flatpak", "run", "org.test.Browser"}}, "flatpak", false},
		{Entry{ID: "firefox.desktop"}, "unrelated", false},
		{Entry{ID: "firefox.desktop"}, "", false},
	} {
		require.Equal(t, tc.want, tc.entry.MatchesAppID(tc.id), "app ID %q", tc.id)
	}
}

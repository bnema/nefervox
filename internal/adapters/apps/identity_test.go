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
		{Entry{argv: []string{"flatpak", "run", "--branch", "stable", "org.example.App"}}, "org.example.App", true},
		{Entry{argv: []string{"flatpak", "run", "--branch", "stable", "org.example.App"}}, "stable", false},
		{Entry{ID: "firefox.desktop"}, "unrelated", false},
		{Entry{ID: "firefox.desktop"}, "", false},
	} {
		require.Equal(t, tc.want, tc.entry.MatchesAppID(tc.id, nil), "app ID %q", tc.id)
	}
}

func TestCatalogAliasMatching(t *testing.T) {
	for _, tc := range []struct {
		name         string
		entry, other Entry
		id           string
		want         bool
	}{
		{"generic segment", Entry{ID: "org.test.Editor.desktop"}, Entry{}, "EDITOR", false},
		{"generic executable", Entry{argv: []string{"/test/python3.13"}}, Entry{}, "Python3.13", false},
		{"shared segment", Entry{ID: "org.test.Bird.desktop"}, Entry{ID: "org.other.BIRD.desktop"}, "bird", false},
		{"segment versus exec", Entry{ID: "org.test.Bird.desktop"}, Entry{ID: "other.desktop", argv: []string{"/test/BIRD"}}, "bird", false},
		{"alias versus exact", Entry{ID: "org.test.Bird.desktop"}, Entry{ID: "bird.desktop"}, "bird", false},
		{"alias versus startup class", Entry{ID: "org.test.Bird.desktop"}, Entry{ID: "other.desktop", startupWMClass: "Bird"}, "bird", false},
		{"exact before aliases", Entry{ID: "Editor.desktop"}, Entry{ID: "org.other.Editor.desktop"}, "editor", true},
		{"startup class before aliases", Entry{ID: "test.desktop", startupWMClass: "Editor"}, Entry{ID: "org.other.Editor.desktop"}, "editor", true},
		{"duplicate startup classes", Entry{ID: "test.desktop", startupWMClass: "Bird", argv: []string{"/test/bird"}}, Entry{ID: "other.desktop", startupWMClass: "BIRD"}, "bird", false},
		{"startup class versus desktop id", Entry{ID: "test.desktop", startupWMClass: "Bird"}, Entry{ID: "BIRD.desktop"}, "bird", false},
		{"desktop id wins over startup class", Entry{ID: "Bird.desktop", startupWMClass: "Bird"}, Entry{ID: "other.desktop", startupWMClass: "BIRD"}, "bird", true},
		{"own aliases do not collide", Entry{ID: "org.test.Bird.desktop", argv: []string{"/test/bird"}}, Entry{ID: "other.desktop"}, "bird", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := map[string]Entry{tc.entry.ID: tc.entry}
			if tc.other.ID != "" {
				catalog[tc.other.ID] = tc.other
			}
			require.Equal(t, tc.want, tc.entry.MatchesAppID(tc.id, catalog))
		})
	}
}

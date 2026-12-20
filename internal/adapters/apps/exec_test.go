package apps

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseExec(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      []string
	}{
		{"words", "tool\t--option value", []string{"tool", "--option", "value"}},
		{"quoted", `"/test/my tool" "" "it's a; b|c #d"`, []string{"/test/my tool", "", "it's a; b|c #d"}},
		{"escapes", "tool \"a\\s\\\"b\\\" \\\\` \\\\$ \\\\\\\\ end\"", []string{"tool", "a \"b\" ` $ \\ end"}},
		{"field codes", `tool %d %D %n %N %v %m end`, []string{"tool", "end"}},
		{"metadata", `tool %i %c %k`, []string{"tool", "--icon", "my icon", "Nom %k", "/tmp/my app.desktop"}},
		{"embedded metadata", `tool --name=%c`, nil},
		{"one file", `tool %f end`, []string{"tool", "end"}},
		{"many URLs", `tool %U end`, []string{"tool", "end"}},
		{"multiple file codes", `tool %f %u`, nil},
		{"embedded single", `tool --file=%f`, []string{"tool", "--file="}},
		{"literal percent", `tool "100%%" %%f`, []string{"tool", "100%", "%f"}},
		{"flatpak urls", `flatpak run --file-forwarding org.test.App @@u %u @@`, []string{"flatpak", "run", "--file-forwarding", "org.test.App"}},
		{"flatpak files", `/usr/bin/flatpak run --file-forwarding org.test.App @@ %F @@`, []string{"/usr/bin/flatpak", "run", "--file-forwarding", "org.test.App"}},
		{"literal markers elsewhere", `tool @@u %u @@`, []string{"tool", "@@u", "@@"}},
		{"no executable", `  `, nil},
		{"empty executable", `"" tool`, nil},
		{"field code executable", `%f tool`, nil},
		{"assignment executable", `A=B tool`, nil},
		{"unclosed quote", `tool "x`, nil},
		{"partial quote", `tool "x"y`, nil},
		{"single quotes", `tool 'x'`, nil},
		{"unquoted reserved", `tool a;b`, nil},
		{"unquoted slash escape", `tool a\ b`, nil},
		{"bad quoted escape", `tool "\q"`, nil},
		{"unescaped dollar", `tool "$HOME"`, nil},
		{"unknown field", `tool %z`, nil},
		{"dangling field", `tool %`, nil},
		{"quoted field", `tool "%f"`, nil},
		{"embedded multi field", `tool --files=%F`, nil},
		{"unpaired flatpak marker", `flatpak run org.test.App @@u %u`, nil},
		{"nul", "tool a\x00b", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseExec(tc.raw, execMetadata{icon: "my icon", name: "Nom %k", path: "/tmp/my app.desktop"})
			if tc.want == nil {
				require.ErrorIs(t, err, errInvalidExec)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestExecMissingIcon(t *testing.T) {
	got, err := parseExec("tool %i end", execMetadata{})
	require.NoError(t, err)
	require.Equal(t, []string{"tool", "end"}, got)
}

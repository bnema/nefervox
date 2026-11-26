package domain_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"bnema.dev/nefervox/internal/domain"
)

func TestEdit(t *testing.T) {
	tests := []struct {
		name       string
		typed      string
		target     string
		backspaces int
		insert     string
	}{
		{"extend", "a", "a renard", 0, " renard"},
		{"mid rewrite", "a regard brun", "a renard brun", 9, "nard brun"},
		{"shrink", "renard brun", "renard", 5, ""},
		{"identical", "renard", "renard", 0, ""},
		{"empty typed", "", "renard", 0, "renard"},
		{"empty target", "renard", "", 6, ""},
		{"both empty", "", "", 0, ""},
		{"accent rewrite", "é", "ê", 1, "ê"},
		{"accent prefix", "été", "étê", 1, "ê"},
		{"emoji", "é🙂x", "é🙃", 2, "🙃"},
		{"emoji shrink", "🙂🙃", "", 2, ""},
		// A combining mark is a separate rune, even when displayed with e.
		{"combining mark shrink", "e\u0301", "e", 1, ""},
		{"combining mark extend", "e", "e\u0301", 0, "\u0301"},
		{"no normalization", "e\u0301", "é", 2, "é"},
		{"invalid typed", "a\xff", "ab", 1, "b"},
		{"invalid target", "a", "a\xff", 0, "\ufffd"},
		{"invalid prefix", "\xffx", "\xfey", 1, "y"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backspaces, insert := domain.Edit(tt.typed, tt.target)
			assert.Equal(t, tt.backspaces, backspaces)
			assert.Equal(t, tt.insert, insert)
			typedRunes := []rune(tt.typed)
			got := string(typedRunes[:len(typedRunes)-backspaces]) + insert
			assert.Equal(t, string([]rune(tt.target)), got)
		})
	}
}

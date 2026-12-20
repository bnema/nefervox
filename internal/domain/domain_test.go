package domain_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"bnema.dev/nefervox/internal/domain"
)

func TestUnsafeTextRune(t *testing.T) {
	for _, tc := range []struct {
		r    rune
		want bool
	}{
		{'a', false}, {'é', false}, {'界', false}, {' ', false},
		{'\n', true}, {'\x00', true}, {'\x1b', true}, {'\u200e', true}, {'\u202e', true}, {'\ufffd', true},
	} {
		assert.Equal(t, tc.want, domain.UnsafeTextRune(tc.r), "%U", tc.r)
	}
}

func TestNormalize(t *testing.T) {
	assert.Equal(t, "a b c", domain.Normalize("\ta\r\n b  c \n"))
}

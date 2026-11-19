package domain_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"bnema.dev/nefervox/internal/domain"
)

func TestNormalize(t *testing.T) {
	assert.Equal(t, "a b c", domain.Normalize("\ta\r\n b  c \n"))
}

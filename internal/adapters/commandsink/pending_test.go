package commandsink_test

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"

	"bnema.dev/nefervox/internal/adapters/commandsink"
	"bnema.dev/nefervox/internal/domain"
)

func TestPendingSubmit(t *testing.T) {
	const text = "ouvre le coffre secret"
	var buf bytes.Buffer
	p := commandsink.Pending{Log: slog.New(slog.NewTextHandler(&buf, nil))}

	res, err := p.Submit(context.Background(), domain.ModeHeadless, text)

	assert.ErrorIs(t, err, domain.ErrCommandUnavailable)
	assert.Equal(t, domain.CommandResult{}, res)
	out := buf.String()
	assert.Contains(t, out, "headless")
	assert.Contains(t, out, "transcript_runes=22")
	for _, word := range []string{"ouvre", "coffre", "secret", text} {
		assert.NotContains(t, out, word)
	}
}

func TestPendingNilLogger(t *testing.T) {
	res, err := commandsink.Pending{}.Submit(context.Background(), domain.ModeDesktop, "x")
	assert.ErrorIs(t, err, domain.ErrCommandUnavailable)
	assert.Equal(t, domain.CommandResult{}, res)
}

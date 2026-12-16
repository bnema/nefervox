package main

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAgentUsage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	require.ErrorContains(t, run(slog.New(slog.DiscardHandler), []string{"agent"}), "usage: nefervox agent TEXT")
}

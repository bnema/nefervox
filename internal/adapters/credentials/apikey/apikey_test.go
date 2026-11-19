package apikey

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

func TestStoresTrimmedKey(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Put("openai", domain.StoredCredential{APIKey: "sk-123"}).Return(nil)
	l := &Login{Store: store, Provider: "openai", In: strings.NewReader("  sk-123 \n"), Out: io.Discard}
	require.NoError(t, l.Login(context.Background()))
}

func TestEmptyKeyIsRejected(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t)
	l := &Login{Store: store, Provider: "openai", In: strings.NewReader("\n"), Out: io.Discard}
	assert.Error(t, l.Login(context.Background()))
}

func TestCancelEndsPrompt(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t) // nothing saved
	in, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l := &Login{Store: store, Provider: "openai", In: in, Out: io.Discard}
	assert.ErrorIs(t, l.Login(ctx), context.Canceled)
}

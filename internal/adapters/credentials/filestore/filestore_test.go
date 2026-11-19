package filestore

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestPutGetDelete(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "sub", "auth.json")}
	_, err := s.Get("openai")
	require.ErrorIs(t, err, domain.ErrNotLoggedIn)

	require.NoError(t, s.Put("openai", domain.StoredCredential{APIKey: "k"}))
	require.NoError(t, s.Put("chatgpt", domain.StoredCredential{OAuth: &domain.OAuthToken{AccessToken: "a"}}))
	c, err := s.Get("openai")
	require.NoError(t, err)
	assert.Equal(t, "k", c.APIKey)

	info, err := os.Stat(s.Path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	require.NoError(t, s.Delete("openai"))
	_, err = s.Get("openai")
	require.ErrorIs(t, err, domain.ErrNotLoggedIn)
	c, err = s.Get("chatgpt")
	require.NoError(t, err)
	assert.Equal(t, "a", c.OAuth.AccessToken)
}

func TestEmptyCredentialIsNotLoggedIn(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "auth.json")}
	require.NoError(t, s.Put("chatgpt", domain.StoredCredential{OAuth: &domain.OAuthToken{}}))
	_, err := s.Get("chatgpt")
	assert.ErrorIs(t, err, domain.ErrNotLoggedIn)
}

func TestNullFileIsEmpty(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "auth.json")}
	require.NoError(t, os.WriteFile(s.Path, []byte("null"), 0o600))
	require.NoError(t, s.Put("openai", domain.StoredCredential{APIKey: "k"}))
	c, err := s.Get("openai")
	require.NoError(t, err)
	assert.Equal(t, "k", c.APIKey)
}

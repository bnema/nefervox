package zutauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func write(t *testing.T, doc string) string {
	p := filepath.Join(t.TempDir(), "auth.json")
	require.NoError(t, os.WriteFile(p, []byte(doc), 0o600))
	return p
}

func TestValidTokenIsReturned(t *testing.T) {
	exp := time.Now().Add(time.Hour).Format(time.RFC3339)
	p := write(t, `{"openai":{"oauth":{"access_token":"a","account_id":"acc","expiry":"`+exp+`"}}}`)
	c, err := (&Source{Path: p}).Credential(context.Background())
	require.NoError(t, err)
	assert.Equal(t, domain.Credential{AccessToken: "a", AccountID: "acc"}, c)
}

func TestMissingLogin(t *testing.T) {
	_, err := (&Source{Path: filepath.Join(t.TempDir(), "none.json")}).Credential(context.Background())
	assert.ErrorIs(t, err, domain.ErrUnauthorized)
	_, err = (&Source{Path: write(t, `{"anthropic":{}}`)}).Credential(context.Background())
	assert.ErrorIs(t, err, ErrNoLogin)
	assert.ErrorIs(t, (&Source{Path: write(t, `{"anthropic":{}}`)}).LoggedIn(), ErrNoLogin)
}

func TestExpiredTokenIsRefreshedAndSaved(t *testing.T) {
	claims, _ := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": "acc2"}})
	idt := "x." + base64.RawURLEncoding.EncodeToString(claims) + ".y"
	var p string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// zut refreshes another login meanwhile: it must survive the save.
		data, _ := os.ReadFile(p)
		if !assert.NoError(t, os.WriteFile(p, []byte(strings.Replace(string(data), `"keep"`, `"zut-new"`, 1)), 0o600)) {
			return
		}
		if !assert.NoError(t, r.ParseForm()) {
			return
		}
		assert.Equal(t, "refresh_token", r.Form.Get("grant_type"))
		assert.Equal(t, "r1", r.Form.Get("refresh_token"))
		_, _ = io.WriteString(w, `{"access_token":"new","refresh_token":"r2","expires_in":3600,"id_token":"`+idt+`"}`)
	}))
	defer srv.Close()
	p = write(t, `{"anthropic":{"oauth":{"access_token":"keep"}},"openai":{"api_key":"k","oauth":{"access_token":"old","refresh_token":"r1","expiry":"2020-01-01T00:00:00Z"}}}`)

	c, err := (&Source{Path: p, TokenURL: srv.URL}).Credential(context.Background())
	require.NoError(t, err)
	assert.Equal(t, domain.Credential{AccessToken: "new", AccountID: "acc2"}, c)

	var doc struct {
		Anthropic struct{ OAuth token } `json:"anthropic"`
		OpenAI    struct {
			APIKey string `json:"api_key"`
			OAuth  token  `json:"oauth"`
		} `json:"openai"`
	}
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &doc))
	assert.Equal(t, "zut-new", doc.Anthropic.OAuth.AccessToken)
	assert.Equal(t, "k", doc.OpenAI.APIKey)
	assert.Equal(t, "r2", doc.OpenAI.OAuth.RefreshToken)
	assert.Equal(t, "acc2", doc.OpenAI.OAuth.AccountID)
	info, _ := os.Stat(p)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestFailedRefreshKeepsStaleToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(400) }))
	defer srv.Close()
	p := write(t, `{"openai":{"oauth":{"access_token":"old","refresh_token":"r1","expiry":"2020-01-01T00:00:00Z"}}}`)
	c, err := (&Source{Path: p, TokenURL: srv.URL}).Credential(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "old", c.AccessToken)
}

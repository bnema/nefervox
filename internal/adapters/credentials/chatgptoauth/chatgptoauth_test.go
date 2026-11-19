package chatgptoauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
)

func idToken(account string) string {
	claims, _ := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": account}})
	return "h." + base64.RawURLEncoding.EncodeToString(claims) + ".s"
}

// tokenServer answers like auth.openai.com and records the last form.
func tokenServer(t *testing.T, form *url.Values, body string, status int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		*form = r.PostForm
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// browser follows the authorize URL like the user would, answering with
// code, or with a forged state when forge is set.
func browser(t *testing.T, forge bool) func(string) error {
	return func(link string) error {
		u, err := url.Parse(link)
		require.NoError(t, err)
		q := u.Query()
		assert.Equal(t, clientID, q.Get("client_id"))
		assert.Equal(t, "S256", q.Get("code_challenge_method"))
		state := q.Get("state")
		if forge {
			state = "forged"
		}
		go func() {
			resp, err := http.Get(q.Get("redirect_uri") + "?code=the-code&state=" + url.QueryEscape(state))
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
}

func TestLoginStoresToken(t *testing.T) {
	var form url.Values
	srv := tokenServer(t, &form, `{"access_token":"a","refresh_token":"r","expires_in":3600,"id_token":"`+idToken("acc")+`"}`, 200)
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Put("chatgpt", mock.MatchedBy(func(c domain.StoredCredential) bool {
		return c.OAuth.AccessToken == "a" && c.OAuth.RefreshToken == "r" && c.OAuth.AccountID == "acc" && !c.OAuth.Expiry.IsZero()
	})).Return(nil)

	l := &Login{Store: store, Provider: "chatgpt", Client: Client{TokenURL: srv.URL}, Addr: "127.0.0.1:0",
		OpenBrowser: browser(t, false), Out: io.Discard, Timeout: 5 * time.Second}
	require.NoError(t, l.Login(context.Background()))
	assert.Equal(t, "authorization_code", form.Get("grant_type"))
	assert.Equal(t, "the-code", form.Get("code"))
	assert.NotEmpty(t, form.Get("code_verifier"))
	assert.Contains(t, form.Get("redirect_uri"), "http://localhost:")
}

func TestLoginRejectsForgedState(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t)
	l := &Login{Store: store, Provider: "chatgpt", Addr: "127.0.0.1:0",
		OpenBrowser: browser(t, true), Out: io.Discard, Timeout: 5 * time.Second}
	assert.ErrorContains(t, l.Login(context.Background()), "state mismatch")
}

func TestSourceValidToken(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Get("chatgpt").Return(domain.StoredCredential{OAuth: &domain.OAuthToken{AccessToken: "a", AccountID: "acc", Expiry: time.Now().Add(time.Hour)}}, nil)
	c, err := (&Source{Store: store, Provider: "chatgpt"}).Credential(context.Background())
	require.NoError(t, err)
	assert.Equal(t, domain.Credential{AccessToken: "a", AccountID: "acc"}, c)
}

func TestSourceRefreshesAndSaves(t *testing.T) {
	var form url.Values
	srv := tokenServer(t, &form, `{"access_token":"new","expires_in":3600}`, 200)
	store := portsmocks.NewMockCredentialStore(t)
	old := domain.OAuthToken{AccessToken: "old", RefreshToken: "r1", AccountID: "acc", Expiry: time.Now().Add(-time.Hour)}
	store.EXPECT().Get("chatgpt").Return(domain.StoredCredential{OAuth: &old}, nil)
	store.EXPECT().Put("chatgpt", mock.MatchedBy(func(c domain.StoredCredential) bool {
		return c.OAuth.AccessToken == "new" && c.OAuth.RefreshToken == "r1" && c.OAuth.AccountID == "acc"
	})).Return(nil)

	c, err := (&Source{Store: store, Provider: "chatgpt", Client: Client{TokenURL: srv.URL}}).Credential(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "new", c.AccessToken)
	assert.Equal(t, "refresh_token", form.Get("grant_type"))
}

func TestSourceSaveFailureIsReported(t *testing.T) {
	var form url.Values
	srv := tokenServer(t, &form, `{"access_token":"new"}`, 200)
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Get("chatgpt").Return(domain.StoredCredential{OAuth: &domain.OAuthToken{AccessToken: "old", RefreshToken: "r", Expiry: time.Now().Add(-time.Hour)}}, nil)
	store.EXPECT().Put("chatgpt", mock.Anything).Return(errors.New("disk full"))
	_, err := (&Source{Store: store, Provider: "chatgpt", Client: Client{TokenURL: srv.URL}}).Credential(context.Background())
	assert.ErrorContains(t, err, "disk full")
}

func TestSourceFallsBack(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Get("chatgpt").Return(domain.StoredCredential{}, domain.ErrNotLoggedIn)
	fb := portsmocks.NewMockCredentialSource(t)
	fb.EXPECT().Credential(mock.Anything).Return(domain.Credential{AccessToken: "zut"}, nil)
	c, err := (&Source{Store: store, Provider: "chatgpt", Fallback: fb}).Credential(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "zut", c.AccessToken)
}

func TestSourceWithoutLogin(t *testing.T) {
	store := portsmocks.NewMockCredentialStore(t)
	store.EXPECT().Get("chatgpt").Return(domain.StoredCredential{}, domain.ErrNotLoggedIn)
	_, err := (&Source{Store: store, Provider: "chatgpt"}).Credential(context.Background())
	assert.ErrorIs(t, err, domain.ErrUnauthorized)
	assert.ErrorContains(t, err, "nefervox login chatgpt")
}

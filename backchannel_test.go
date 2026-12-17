package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// logoutToken signs claims like the provider signs a logout token
func (f *fakeIssuer) logoutToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: f.key}, (&jose.SignerOptions{}).WithType("logout+jwt").WithHeader("kid", "k"))
	if err != nil {
		t.Fatal(err)
	}
	c := map[string]any{
		"iss": f.URL, "aud": "quadstack", "iat": time.Now().Unix(), "exp": time.Now().Add(2 * time.Minute).Unix(), "jti": "j",
		"events": map[string]any{backchannelEvent: map[string]any{}},
	}
	for k, v := range claims {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	tok, err := jwt.Signed(signer).Claims(c).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func postLogout(a *Authenticator, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/auth/backchannel-logout", strings.NewReader(url.Values{"logout_token": {token}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.HandleBackchannelLogout(w, r)
	return w
}

func TestBackchannelLogout(t *testing.T) {
	f := newFakeIssuer(t)
	dir := t.TempDir()
	newAuth := func() *Authenticator {
		return &Authenticator{cfg: &Config{
			PublicURL: "https://qs.example.com", Issuer: f.URL, ClientID: "quadstack", SessionSecret: "s", StateDir: dir,
			GroupsClaim: "groups", AllowedGroups: []string{"admins"}, Scopes: []string{"openid", "groups"},
		}}
	}
	a := newAuth()
	same := func(s string) string { return s }
	signedIn := func(sub, sid string) *http.Request {
		t.Helper()
		f.claims = map[string]any{"sub": sub, "sid": sid, "groups": []string{"admins"}}
		c := sessionCookieFrom(signIn(t, a, f, same))
		if c == nil {
			t.Fatal("no session cookie")
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(c)
		if _, ok := a.Session(r); !ok {
			t.Fatal("fresh session not accepted")
		}
		return r
	}
	alive := func(r *http.Request) bool { _, ok := a.Session(r); return ok }

	one, other := signedIn("u1", "s1"), signedIn("u1", "s2")

	// Tokens that are not genuine logout tokens for this client change nothing
	for name, claims := range map[string]map[string]any{
		"ID token":     {"sub": "u1", "sid": "s1", "events": nil, "nonce": "n"},
		"with nonce":   {"sub": "u1", "sid": "s1", "nonce": "n"},
		"other client": {"sub": "u1", "sid": "s1", "aud": "another-client"},
		"other issuer": {"sub": "u1", "sid": "s1", "iss": "https://evil.example.com"},
		"expired":      {"sub": "u1", "sid": "s1", "exp": time.Now().Add(-time.Minute).Unix()},
		"names no one": {},
	} {
		if w := postLogout(a, f.logoutToken(t, claims)); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := postLogout(a, "not-a-jwt"); w.Code != http.StatusBadRequest {
		t.Errorf("garbage: %d", w.Code)
	}
	if !alive(one) || !alive(other) {
		t.Fatal("a rejected token ended a session")
	}

	// A logout token with a session ID ends that provider session only
	w := postLogout(a, f.logoutToken(t, map[string]any{"sub": "u1", "sid": "s1"}))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("logout: %d %s", w.Code, w.Body)
	}
	if alive(one) || !alive(other) {
		t.Fatal("sid logout must end exactly its session")
	}

	// It is remembered across restarts
	a = newAuth()
	if alive(one) || !alive(other) {
		t.Fatal("ended sessions not kept across a restart")
	}

	// Without a session ID every earlier session of the subject ends, later sign-ins work
	if w := postLogout(a, f.logoutToken(t, map[string]any{"sub": "u1"})); w.Code != http.StatusOK {
		t.Fatalf("subject logout: %d", w.Code)
	}
	if alive(other) {
		t.Fatal("subject logout must end every session of the subject")
	}
	time.Sleep(2 * time.Millisecond)
	if again := signedIn("u1", "s3"); !alive(again) {
		t.Fatal("signing in again after a logout must work")
	}

	// A file that cannot be read fails closed
	if err := os.WriteFile(filepath.Join(dir, endedSessionsFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	a = newAuth()
	if alive(signedInWith(t, a, f, "u2", "s9")) {
		t.Fatal("an unreadable ended-sessions file must end every session")
	}
}

func signedInWith(t *testing.T, a *Authenticator, f *fakeIssuer, sub, sid string) *http.Request {
	t.Helper()
	f.claims = map[string]any{"sub": sub, "sid": sid, "groups": []string{"admins"}}
	r := httptest.NewRequest("GET", "/", nil)
	if c := sessionCookieFrom(signIn(t, a, f, func(s string) string { return s })); c != nil {
		r.AddCookie(c)
	}
	return r
}

package katabira

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"gopkg.in/yaml.v3"
)

func authenticatorFromYAML(t *testing.T, source string) (endpointAuthenticator, error) {
	t.Helper()
	var section yaml.Node
	if source != "" {
		var document yaml.Node
		if err := yaml.Unmarshal([]byte(source), &document); err != nil {
			t.Fatal(err)
		}
		section = *document.Content[0]
	}
	return newEndpointAuthenticator(&section)
}

func requestWithAuthorization(value string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/hook", nil)
	if value != "" {
		r.Header.Set("Authorization", value)
	}
	return r
}

func TestNewEndpointAuthenticatorRejectsInvalidSettings(t *testing.T) {
	t.Setenv("KATABIRA_TEST_EMPTY", "")
	for _, tt := range []struct {
		name    string
		source  string
		wantErr string
	}{
		{"auth がない", "", "auth is required"},
		{"未知の type", "type: digest\n", "auth.type must be one of none, bearer, basic, oidc"},
		{"none に余計な項目", "type: none\ntoken: x\n", "field token not found"},
		{"bearer の token が空", "type: bearer\ntoken: \"{{ env('KATABIRA_TEST_EMPTY') }}\"\n", "token is required"},
		{"bearer の env が未設定", "type: bearer\ntoken: \"{{ env('UNSET_KATABIRA_TEST_TOKEN') }}\"\n", "UNSET_KATABIRA_TEST_TOKEN"},
		{"basic の password がない", "type: basic\nusername: u\n", "username and password are required"},
		{"oidc の audience がない", "type: oidc\nissuer: https://issuer.example\nclaims: {sub: x}\n", "issuer and audience are required"},
		{"oidc の claims がない", "type: oidc\nissuer: https://issuer.example\naudience: katabira\n", "claims must list at least one claim"},
		{"oidc の claims が検証済みの claim だけ", "type: oidc\nissuer: https://issuer.example\naudience: katabira\nclaims: {aud: katabira, iss: x}\n", "claims must list at least one claim other than"},
		{"auth が null", "null\n", "auth is required"},
		{"bearer の token に空白", "type: bearer\ntoken: \"abc \"\n", "token must not contain spaces"},
		{"basic の username にコロン", "type: basic\nusername: a:b\npassword: p\n", "username must not contain a colon"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := authenticatorFromYAML(t, tt.source); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestBearerAndBasicAuth(t *testing.T) {
	t.Setenv("KATABIRA_TEST_TOKEN", "secret-token")
	bearer, err := authenticatorFromYAML(t, "type: bearer\ntoken: \"{{ env('KATABIRA_TEST_TOKEN') }}\"\n")
	if err != nil {
		t.Fatal(err)
	}
	basic, err := authenticatorFromYAML(t, "type: basic\nusername: ci\npassword: pass\n")
	if err != nil {
		t.Fatal(err)
	}
	none, err := authenticatorFromYAML(t, "type: none\n")
	if err != nil {
		t.Fatal(err)
	}
	basicHeader := func(user, pass string) string {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.SetBasicAuth(user, pass)
		return r.Header.Get("Authorization")
	}
	for _, tt := range []struct {
		name          string
		authenticator endpointAuthenticator
		header        string
		wantOK        bool
	}{
		{"bearer 一致", bearer, "Bearer secret-token", true},
		{"bearer の scheme は大文字小文字を区別しない", bearer, "bearer secret-token", true},
		{"bearer 不一致", bearer, "Bearer secret-tokem", false},
		{"bearer 前方一致は不可", bearer, "Bearer secret", false},
		{"bearer ヘッダーなし", bearer, "", false},
		{"bearer に basic", bearer, basicHeader("ci", "pass"), false},
		{"basic 一致", basic, basicHeader("ci", "pass"), true},
		{"basic ユーザー違い", basic, basicHeader("cj", "pass"), false},
		{"basic パスワード違い", basic, basicHeader("ci", "pasx"), false},
		{"basic ヘッダーなし", basic, "", false},
		{"none は常に通す", none, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.authenticator.Authenticate(requestWithAuthorization(tt.header))
			if (err == nil) != tt.wantOK {
				t.Fatalf("err = %v, want ok %v", err, tt.wantOK)
			}
		})
	}
	if bearer.Challenge() != `Bearer realm="katabira"` || !strings.HasPrefix(basic.Challenge(), "Basic ") {
		t.Fatalf("challenges = %q, %q", bearer.Challenge(), basic.Challenge())
	}
}

type testIssuer struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	down   atomic.Bool
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &testIssuer{key: key}
	issuer.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if issuer.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			if err := json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                issuer.server.URL,
				"jwks_uri":                              issuer.server.URL + "/keys",
				"id_token_signing_alg_values_supported": []string{"RS256"},
			}); err != nil {
				t.Error(err)
			}
		case "/keys":
			if err := json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}}); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(issuer.server.Close)
	return issuer
}

func (i *testIssuer) token(t *testing.T, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: i.key, KeyID: "k1"}}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestOIDCAuth(t *testing.T) {
	issuer := newTestIssuer(t)
	auth, err := authenticatorFromYAML(t, "type: oidc\nissuer: "+issuer.server.URL+"\naudience: katabira\nclaims:\n  repository: mashiike/katabira\n  ref: refs/heads/main\n")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	claims := func(override map[string]any) map[string]any {
		c := map[string]any{
			"iss":        issuer.server.URL,
			"aud":        "katabira",
			"sub":        "repo:mashiike/katabira:ref:refs/heads/main",
			"exp":        now.Add(time.Hour).Unix(),
			"iat":        now.Unix(),
			"repository": "mashiike/katabira",
			"ref":        "refs/heads/main",
		}
		for k, v := range override {
			if v == nil {
				delete(c, k)
				continue
			}
			c[k] = v
		}
		return c
	}
	issuer.down.Store(true)
	err = auth.Authenticate(requestWithAuthorization("Bearer " + issuer.token(t, claims(nil))))
	if !errors.Is(err, errAuthUnavailable) {
		t.Fatalf("issuer down: err = %v, want errAuthUnavailable", err)
	}
	issuer.down.Store(false)
	if err := auth.Authenticate(requestWithAuthorization("Bearer " + issuer.token(t, claims(nil)))); !errors.Is(err, errAuthUnavailable) {
		t.Fatalf("within the retry interval: err = %v, want errAuthUnavailable", err)
	}
	oidc, ok := auth.(*oidcAuth)
	if !ok {
		t.Fatalf("authenticator = %T, want *oidcAuth", auth)
	}
	oidc.mu.Lock()
	oidc.retryAt = time.Time{}
	oidc.mu.Unlock()
	for _, tt := range []struct {
		name     string
		override map[string]any
		wantOK   bool
	}{
		{"すべて一致", nil, true},
		{"別のリポジトリ", map[string]any{"repository": "someone/else"}, false},
		{"claim がない", map[string]any{"ref": nil}, false},
		{"claim が文字列でない", map[string]any{"ref": 1}, false},
		{"audience 違い", map[string]any{"aud": "other"}, false},
		{"期限切れ", map[string]any{"exp": now.Add(-time.Hour).Unix()}, false},
		{"issuer 違い", map[string]any{"iss": "https://other.example"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := auth.Authenticate(requestWithAuthorization("Bearer " + issuer.token(t, claims(tt.override))))
			if (err == nil) != tt.wantOK {
				t.Fatalf("err = %v, want ok %v", err, tt.wantOK)
			}
			if err != nil && errors.Is(err, errAuthUnavailable) {
				t.Fatalf("rejected token reported as unavailable: %v", err)
			}
		})
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	forged := &testIssuer{server: issuer.server, key: other}
	if err := auth.Authenticate(requestWithAuthorization("Bearer " + forged.token(t, claims(nil)))); err == nil {
		t.Fatal("token signed by another key was accepted")
	}
	if err := auth.Authenticate(requestWithAuthorization("")); err == nil {
		t.Fatal("request without a token was accepted")
	}
}

func TestOIDCAuthDoesNotQueueRequestsBehindDiscovery(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	auth, err := authenticatorFromYAML(t, "type: oidc\nissuer: "+server.URL+"\naudience: katabira\nclaims: {sub: x}\n")
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() { first <- auth.Authenticate(requestWithAuthorization("Bearer a")) }()
	<-started
	if err := auth.Authenticate(requestWithAuthorization("Bearer b")); !errors.Is(err, errAuthUnavailable) {
		t.Fatalf("request during discovery: err = %v", err)
	}
	close(release)
	if err := <-first; !errors.Is(err, errAuthUnavailable) {
		t.Fatalf("failed discovery: err = %v", err)
	}
	if err := auth.Authenticate(requestWithAuthorization("Bearer c")); !errors.Is(err, errAuthUnavailable) {
		t.Fatalf("request after failed discovery: err = %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("issuer was contacted %d times, want 1", n)
	}
}

func TestOIDCDiscoveryIgnoresCanceledRequest(t *testing.T) {
	issuer := newTestIssuer(t)
	auth, err := authenticatorFromYAML(t, "type: oidc\nissuer: "+issuer.server.URL+"\naudience: katabira\nclaims: {repository: mashiike/katabira}\n")
	if err != nil {
		t.Fatal(err)
	}
	canceled := requestWithAuthorization("Bearer x")
	ctx, cancel := context.WithCancel(canceled.Context())
	cancel()
	if err := auth.Authenticate(canceled.WithContext(ctx)); errors.Is(err, errAuthUnavailable) {
		t.Fatalf("canceled request made discovery fail: %v", err)
	}
	token := issuer.token(t, map[string]any{
		"iss": issuer.server.URL, "aud": "katabira", "sub": "s",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"repository": "mashiike/katabira",
	})
	if err := auth.Authenticate(requestWithAuthorization("Bearer " + token)); err != nil {
		t.Fatalf("request after a canceled one: %v", err)
	}
}

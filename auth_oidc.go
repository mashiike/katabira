package katabira

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

var oidcAuthRegistration = authRegistration{
	name:  "oidc",
	build: newOIDCAuth,
}

const (
	oidcHTTPTimeout    = 10 * time.Second
	oidcDiscoveryRetry = 30 * time.Second
)

// oidcRegisteredClaims are checked by the ID token verification itself, so
// listing only them in claims would not restrict who can call the endpoint.
var oidcRegisteredClaims = []string{"iss", "aud", "exp", "iat", "nbf"}

type oidcAuthSettings struct {
	Type     string            `yaml:"type"`
	Issuer   string            `yaml:"issuer"`
	Audience string            `yaml:"audience"`
	Claims   map[string]string `yaml:"claims"`
}

// oidcAuth accepts requests whose bearer token is an ID token signed by the
// issuer, issued for the audience, and carrying every configured claim as an
// equal string. The issuer is discovered on the first request and the result
// is reused. Requests that arrive while discovery runs, or within
// oidcDiscoveryRetry after it failed, are answered as unavailable without
// waiting or contacting the issuer. Discovery ignores the cancellation of the
// request that started it, so a client that disconnects cannot make it fail.
type oidcAuth struct {
	issuer   string
	audience string
	claims   map[string]string

	mu          sync.Mutex
	verifier    *oidc.IDTokenVerifier
	discovering bool
	retryAt     time.Time
}

func newOIDCAuth(settings renderedSettings) (endpointAuthenticator, error) {
	var s oidcAuthSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if s.Issuer == "" || s.Audience == "" {
		return nil, fmt.Errorf("issuer and audience are required")
	}
	subjectClaims := 0
	for name := range s.Claims {
		if !slices.Contains(oidcRegisteredClaims, name) {
			subjectClaims++
		}
	}
	if subjectClaims == 0 {
		return nil, fmt.Errorf("claims must list at least one claim other than %s, because an issuer such as GitHub Actions issues tokens for any audience to anyone", strings.Join(oidcRegisteredClaims, ", "))
	}
	return &oidcAuth{issuer: s.Issuer, audience: s.Audience, claims: s.Claims}, nil
}

func (a *oidcAuth) idTokenVerifier(ctx context.Context) (*oidc.IDTokenVerifier, error) {
	a.mu.Lock()
	if a.verifier != nil {
		defer a.mu.Unlock()
		return a.verifier, nil
	}
	if a.discovering || time.Now().Before(a.retryAt) {
		a.mu.Unlock()
		return nil, fmt.Errorf("%w: OIDC issuer %s is not discovered yet", errAuthUnavailable, a.issuer)
	}
	a.discovering = true
	a.mu.Unlock()

	ctx = oidc.ClientContext(context.WithoutCancel(ctx), &http.Client{Timeout: oidcHTTPTimeout})
	provider, err := oidc.NewProvider(ctx, a.issuer)

	a.mu.Lock()
	defer a.mu.Unlock()
	a.discovering = false
	if err != nil {
		a.retryAt = time.Now().Add(oidcDiscoveryRetry)
		return nil, fmt.Errorf("%w: discover OIDC issuer %s: %w", errAuthUnavailable, a.issuer, err)
	}
	a.verifier = provider.Verifier(&oidc.Config{SkipClientIDCheck: true})
	return a.verifier, nil
}

// Authenticate verifies the bearer ID token and its claims. It returns an
// error wrapping errAuthUnavailable while the issuer is not discovered. A
// failure to fetch the issuer's keys after discovery is a verification error.
func (a *oidcAuth) Authenticate(r *http.Request) error {
	return a.authenticateFor(r, a.audience)
}

// authenticateFor verifies like Authenticate, with the token issued for
// audience instead of the configured one, for a caller that knows the
// audience only from the request.
func (a *oidcAuth) authenticateFor(r *http.Request, audience string) error {
	if audience == "" {
		return fmt.Errorf("no audience to verify the ID token for")
	}
	raw, ok := bearerToken(r)
	if !ok {
		return fmt.Errorf("missing bearer token")
	}
	verifier, err := a.idTokenVerifier(r.Context())
	if err != nil {
		return err
	}
	token, err := verifier.Verify(r.Context(), raw)
	if err != nil {
		return fmt.Errorf("verify ID token: %w", err)
	}
	if !slices.Contains(token.Audience, audience) {
		return fmt.Errorf("ID token is not issued for audience %s", audience)
	}
	var claims map[string]any
	if err := token.Claims(&claims); err != nil {
		return fmt.Errorf("read ID token claims: %w", err)
	}
	for name, want := range a.claims {
		got, ok := claims[name].(string)
		if !ok || got != want {
			return fmt.Errorf("claim %s does not match", name)
		}
	}
	return nil
}

// Challenge asks the client for a bearer ID token.
func (a *oidcAuth) Challenge() string { return `Bearer realm="katabira"` }

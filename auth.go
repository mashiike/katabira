package katabira

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gopkg.in/yaml.v3"
)

// endpointAuthenticator decides whether an HTTP request may start an
// endpoint's workflow. It is built once when serve starts and shared by every
// request to the endpoint, so implementations must be safe for concurrent use.
type endpointAuthenticator interface {
	// Authenticate returns nil when the request is allowed. It returns an error
	// wrapping errAuthUnavailable when the authenticator cannot decide now.
	Authenticate(r *http.Request) error
	// Challenge is the WWW-Authenticate value sent with 401 responses.
	Challenge() string
}

// errAuthUnavailable marks an authentication failure caused by the server, not
// the request, such as an unreachable OIDC issuer. The handler answers 503.
var errAuthUnavailable = errors.New("authentication is temporarily unavailable")

// authRegistration describes one auth type an endpoint can use in katabira.yml.
type authRegistration struct {
	name  string
	build func(settings renderedSettings) (endpointAuthenticator, error)
}

var authRegistry = []authRegistration{
	noneAuthRegistration,
	bearerAuthRegistration,
	basicAuthRegistration,
	oidcAuthRegistration,
}

func authTypeNames() []string {
	names := make([]string, 0, len(authRegistry))
	for _, registration := range authRegistry {
		names = append(names, registration.name)
	}
	return names
}

// newEndpointAuthenticator builds the authenticator for an endpoint's auth
// section. A missing or empty section is an error; type: none accepts every
// request. type is read as written, so env() cannot switch an endpoint to none.
func newEndpointAuthenticator(section *yaml.Node) (endpointAuthenticator, error) {
	if section == nil || section.Kind == 0 || section.Tag == "!!null" {
		return nil, fmt.Errorf("auth is required (set auth.type: none to accept unauthenticated requests)")
	}
	settings, err := newRenderedSettings(section)
	if err != nil {
		return nil, fmt.Errorf("auth %w", err)
	}
	var header struct {
		Type string `yaml:"type"`
	}
	if err := section.Decode(&header); err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}
	for _, registration := range authRegistry {
		if registration.name == header.Type {
			authenticator, err := registration.build(settings)
			if err != nil {
				return nil, fmt.Errorf("auth type %s: %w", registration.name, err)
			}
			return authenticator, nil
		}
	}
	return nil, fmt.Errorf("auth.type must be one of %s", strings.Join(authTypeNames(), ", "))
}

var noneAuthRegistration = authRegistration{
	name: "none",
	build: func(settings renderedSettings) (endpointAuthenticator, error) {
		var s struct {
			Type string `yaml:"type"`
		}
		if err := settings.Decode(&s); err != nil {
			return nil, err
		}
		return noneAuth{}, nil
	},
}

// noneAuth accepts every request, for endpoints authenticated in front of
// katabira, such as a Lambda function URL with IAM auth.
type noneAuth struct{}

// Authenticate accepts the request.
func (noneAuth) Authenticate(*http.Request) error { return nil }

// Challenge is empty because noneAuth never rejects a request.
func (noneAuth) Challenge() string { return "" }

// secretsEqual compares two secrets in constant time, including their lengths.
func secretsEqual(got, want string) bool {
	gotSum := sha256.Sum256([]byte(got))
	wantSum := sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) == 1
}

// bearerToken returns the token of an "Authorization: Bearer" header.
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

package katabira

import (
	"fmt"
	"net/http"
	"strings"
)

var bearerAuthRegistration = authRegistration{
	name:  "bearer",
	build: newBearerAuth,
}

type bearerAuthSettings struct {
	Type  string `yaml:"type"`
	Token string `yaml:"token"`
}

// bearerAuth accepts requests whose Authorization header carries the
// configured token.
type bearerAuth struct {
	token string
}

func newBearerAuth(settings renderedSettings) (endpointAuthenticator, error) {
	var s bearerAuthSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if s.Token == "" {
		return nil, fmt.Errorf("token is required")
	}
	if strings.TrimSpace(s.Token) != s.Token || strings.ContainsAny(s.Token, " \t") {
		return nil, fmt.Errorf("token must not contain spaces")
	}
	return &bearerAuth{token: s.Token}, nil
}

// Authenticate accepts the request when its bearer token equals the
// configured token.
func (a *bearerAuth) Authenticate(r *http.Request) error {
	token, ok := bearerToken(r)
	if !ok {
		return fmt.Errorf("missing bearer token")
	}
	if !secretsEqual(token, a.token) {
		return fmt.Errorf("bearer token does not match")
	}
	return nil
}

// Challenge asks the client for a bearer token.
func (a *bearerAuth) Challenge() string { return `Bearer realm="katabira"` }

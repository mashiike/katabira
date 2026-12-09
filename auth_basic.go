package katabira

import (
	"fmt"
	"net/http"
	"strings"
)

var basicAuthRegistration = authRegistration{
	name:  "basic",
	build: newBasicAuth,
}

type basicAuthSettings struct {
	Type     string `yaml:"type"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// basicAuth accepts requests whose HTTP Basic credentials equal the configured
// username and password.
type basicAuth struct {
	username string
	password string
}

func newBasicAuth(settings renderedSettings) (endpointAuthenticator, error) {
	var s basicAuthSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if s.Username == "" || s.Password == "" {
		return nil, fmt.Errorf("username and password are required")
	}
	if strings.Contains(s.Username, ":") {
		return nil, fmt.Errorf("username must not contain a colon")
	}
	return &basicAuth{username: s.Username, password: s.Password}, nil
}

// Authenticate accepts the request when both the username and the password
// match. Both are compared even when the username differs.
func (a *basicAuth) Authenticate(r *http.Request) error {
	username, password, ok := r.BasicAuth()
	if !ok {
		return fmt.Errorf("missing basic credentials")
	}
	usernameOK := secretsEqual(username, a.username)
	passwordOK := secretsEqual(password, a.password)
	if !usernameOK || !passwordOK {
		return fmt.Errorf("basic credentials do not match")
	}
	return nil
}

// Challenge asks the client for Basic credentials.
func (a *basicAuth) Challenge() string { return `Basic realm="katabira", charset="UTF-8"` }

package katabira

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/api/option"
	"google.golang.org/api/secretmanager/v1"
)

type fakeGCPSecretGetter struct {
	calls int
	err   error
}

func (f *fakeGCPSecretGetter) Get(_ context.Context, name string) (string, error) {
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	return "value for " + name, nil
}

func TestGCPSecretResolver(t *testing.T) {
	getter := &fakeGCPSecretGetter{}
	resolver := &gcpSecretResolver{getter: getter}
	name := "projects/p/secrets/token/versions/latest"
	for range 2 {
		value, err := resolver.get(t.Context(), name)
		if err != nil || value != "value for "+name {
			t.Fatalf("get = %q, %v", value, err)
		}
	}
	if getter.calls != 1 {
		t.Fatalf("getter calls = %d", getter.calls)
	}
	for _, invalid := range []string{"", "secrets/token", "projects/p/secrets/token", "projects//secrets/token/versions/latest", "projects/p/secrets/token/versions/latest/extra"} {
		if _, err := resolver.get(t.Context(), invalid); err == nil {
			t.Fatalf("accepted name %q", invalid)
		}
	}
	if getter.calls != 1 {
		t.Fatalf("invalid names reached getter: %d calls", getter.calls)
	}
}

func TestGCPSecretGetterAccessesGlobalAndRegionalVersions(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"payload":{"data":%q}}`, base64.StdEncoding.EncodeToString([]byte("secret text")))
	}))
	defer server.Close()
	service, err := secretmanager.NewService(t.Context(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	getter := &googleSecretGetter{service: service}
	for _, name := range []string{
		"projects/p/secrets/token/versions/latest",
		"projects/p/locations/us-central1/secrets/token/versions/1",
	} {
		value, err := getter.Get(t.Context(), name)
		if err != nil || value != "secret text" {
			t.Fatalf("get %q = %q, %v", name, value, err)
		}
	}
	if len(paths) != 2 || paths[0] != "/v1/projects/p/secrets/token/versions/latest:access" || paths[1] != "/v1/projects/p/locations/us-central1/secrets/token/versions/1:access" {
		t.Fatalf("request paths = %v", paths)
	}
}

func TestGCPSecretAvailableOnlyToShellTemplate(t *testing.T) {
	name := "projects/p/secrets/token/versions/latest"
	source := "token={{ gcp_secret('" + name + "') | shell_quote }}"
	calls := 0
	secret := func(got string) (string, error) {
		calls++
		if got != name {
			return "", fmt.Errorf("unexpected name %q", got)
		}
		return "secret text", nil
	}
	for _, vars := range []nodeTemplateVars{{Kind: "shell"}, {Kind: "shell", Execute: true, Placeholders: true}} {
		if _, err := renderNodeTemplate(source, vars); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 0 {
		t.Fatalf("secret read during preparation: %d calls", calls)
	}
	rendered, err := renderNodeTemplate(source, nodeTemplateVars{Kind: "shell", Execute: true, GCPSecret: secret})
	if err != nil || rendered != "token='secret text'" || calls != 1 {
		t.Fatalf("rendered = %q, error = %v, calls = %d", rendered, err, calls)
	}
	if _, err := renderNodeTemplate(source, nodeTemplateVars{Kind: "skill", Execute: true, GCPSecret: secret}); err == nil {
		t.Fatal("gcp_secret was available in a Skill template")
	}
}

func TestGCPSecretFailureCannotBeSwallowed(t *testing.T) {
	getter := &fakeGCPSecretGetter{err: fmt.Errorf("permission denied")}
	resolver := &gcpSecretResolver{getter: getter}
	_, err := renderNodeTemplate("{{ gcp_secret('projects/p/secrets/s/versions/1') | default('x') }}", nodeTemplateVars{
		Kind:      "shell",
		Execute:   true,
		GCPSecret: func(name string) (string, error) { return resolver.get(t.Context(), name) },
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("render error = %v", err)
	}
}

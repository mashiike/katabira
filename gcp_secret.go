package katabira

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"unicode/utf8"

	"google.golang.org/api/secretmanager/v1"
)

type gcpSecretGetter interface {
	Get(context.Context, string) (string, error)
}

type gcpSecretResolver struct {
	getter gcpSecretGetter
	cache  map[string]string
}

func (r *gcpSecretResolver) get(ctx context.Context, name string) (string, error) {
	if !validGCPSecretVersion(name) {
		return "", fmt.Errorf("gcp_secret requires a Secret Manager version name (projects/PROJECT/secrets/SECRET/versions/VERSION, optionally with locations/LOCATION)")
	}
	if value, ok := r.cache[name]; ok {
		return value, nil
	}
	if r.getter == nil {
		service, err := secretmanager.NewService(ctx)
		if err != nil {
			return "", fmt.Errorf("gcp_secret(%q): create Secret Manager client: %w", name, err)
		}
		r.getter = &googleSecretGetter{service: service}
	}
	value, err := r.getter.Get(ctx, name)
	if err != nil {
		return "", fmt.Errorf("gcp_secret(%q): %w", name, err)
	}
	if r.cache == nil {
		r.cache = make(map[string]string)
	}
	r.cache[name] = value
	return value, nil
}

func validGCPSecretVersion(name string) bool {
	parts := strings.Split(name, "/")
	if len(parts) == 8 {
		if parts[2] != "locations" || parts[3] == "" {
			return false
		}
		parts = append(parts[:2], parts[4:]...)
	}
	return len(parts) == 6 && parts[0] == "projects" && parts[1] != "" && parts[2] == "secrets" && parts[3] != "" && parts[4] == "versions" && parts[5] != ""
}

type googleSecretGetter struct {
	service *secretmanager.Service
}

func (g *googleSecretGetter) Get(ctx context.Context, name string) (string, error) {
	var payload *secretmanager.SecretPayload
	if strings.Contains(name, "/locations/") {
		response, err := g.service.Projects.Locations.Secrets.Versions.Access(name).Context(ctx).Do()
		if err != nil {
			return "", err
		}
		payload = response.Payload
	} else {
		response, err := g.service.Projects.Secrets.Versions.Access(name).Context(ctx).Do()
		if err != nil {
			return "", err
		}
		payload = response.Payload
	}
	if payload == nil || payload.Data == "" {
		return "", fmt.Errorf("secret version has no value")
	}
	data, err := base64.StdEncoding.DecodeString(payload.Data)
	if err != nil {
		return "", fmt.Errorf("decode secret payload: %w", err)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("secret payload is not UTF-8")
	}
	return string(data), nil
}

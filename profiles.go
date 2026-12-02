package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/adk/v2/model"
	"gopkg.in/yaml.v3"
)

type profileFile struct {
	Profiles map[string]executionProfile `yaml:"profiles"`
}

type executionProfile struct {
	Default   profileDefault             `yaml:"default"`
	Providers map[string]providerProfile `yaml:"providers"`
}

// profileDefault is the provider and model a profile uses for nodes that no
// other config sets, like a dbt target.
type profileDefault struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
}

type providerProfile struct {
	Auth    profileAuth `yaml:"auth,omitempty"`
	BaseURL string      `yaml:"base_url,omitempty"`
	Region  string      `yaml:"region,omitempty"`
}

type profileAuth struct {
	Type             string `yaml:"type"`
	APIKey           string `yaml:"api_key,omitempty"`
	Source           string `yaml:"source,omitempty"`
	FederationRuleID string `yaml:"federation_rule_id,omitempty"`
	OrganizationID   string `yaml:"organization_id,omitempty"`
	ServiceAccountID string `yaml:"service_account_id,omitempty"`
	WorkspaceID      string `yaml:"workspace_id,omitempty"`
	Profile          string `yaml:"profile,omitempty"`
}

type selectedProfile struct {
	Name   string
	Path   string
	Config executionProfile
}

type selectedProfileKey struct{}

func withSelectedProfile(ctx context.Context, profile *selectedProfile) context.Context {
	return context.WithValue(ctx, selectedProfileKey{}, profile)
}

func profileFromContext(ctx context.Context) *selectedProfile {
	profile, _ := ctx.Value(selectedProfileKey{}).(*selectedProfile)
	return profile
}

// loadSelectedProfile uses the project file by default. A missing project file
// keeps pre-profile projects runnable; an explicitly supplied file must exist.
func loadSelectedProfile(project, path, name, defaultName string) (*selectedProfile, error) {
	explicitPath := path != ""
	if path == "" {
		path = project
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(absolutePath); err == nil && info.IsDir() {
		if absolutePath, err = resolveYAMLPath(absolutePath, "profiles"); err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(absolutePath)
	if os.IsNotExist(err) && !explicitPath && name == "" && defaultName == "" {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("profiles file %s: %w", absolutePath, err)
	}
	var file profileFile
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("profiles file %s: %w", absolutePath, err)
	}
	if name == "" {
		name = defaultName
	}
	if name == "" {
		name = "main"
	}
	profile, ok := file.Profiles[name]
	if !ok {
		return nil, fmt.Errorf("profile %q not found in %s", name, absolutePath)
	}
	if len(profile.Providers) == 0 {
		return nil, fmt.Errorf("profile %q has no providers", name)
	}
	return &selectedProfile{Name: name, Path: absolutePath, Config: profile}, nil
}

func canonicalProvider(provider string) string {
	switch strings.ToLower(provider) {
	case "claude", "anthropic":
		return "anthropic"
	case "google", "gemini":
		return "gemini"
	default:
		return strings.ToLower(provider)
	}
}

func (p *selectedProfile) provider(name string) (providerProfile, error) {
	want := canonicalProvider(name)
	var found *providerProfile
	for key, value := range p.Config.Providers {
		if canonicalProvider(key) != want {
			continue
		}
		if found != nil {
			return providerProfile{}, fmt.Errorf("profile %q has duplicate aliases for provider %q", p.Name, want)
		}
		found = &value
	}
	if found == nil {
		return providerProfile{}, fmt.Errorf("provider %q is not configured in profile %q", name, p.Name)
	}
	return *found, nil
}

func (p *selectedProfile) model(ctx context.Context, provider, modelName string) (model.LLM, error) {
	entry, err := p.provider(provider)
	if err != nil {
		return nil, err
	}
	resolve := func(field, raw string) (string, error) {
		value, err := renderProfileValue(raw)
		if err != nil {
			return "", fmt.Errorf("profile %q provider %q field %s: %w", p.Name, provider, field, err)
		}
		return value, nil
	}
	authType, err := resolve("auth.type", entry.Auth.Type)
	if err != nil {
		return nil, err
	}
	baseURL, err := resolve("base_url", entry.BaseURL)
	if err != nil {
		return nil, err
	}
	region, err := resolve("region", entry.Region)
	if err != nil {
		return nil, err
	}
	return newProfileModel(ctx, canonicalProvider(provider), modelName, entry.Auth, authType, baseURL, region, resolve)
}

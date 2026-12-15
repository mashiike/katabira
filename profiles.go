package katabira

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type profileFile struct {
	Profiles map[string]executionProfile `yaml:"profiles"`
}

type executionProfile struct {
	Default   profileDefault       `yaml:"default"`
	Providers map[string]yaml.Node `yaml:"providers"`
	Async     yaml.Node            `yaml:"async"`
}

// profileDefault is the provider and model a profile uses for nodes that no
// other config sets, like a dbt target.
type profileDefault struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
}

// selectedProfile is the profile a run uses. Path is empty for the built-in
// profile used when a project has no profiles file. providers holds the
// providers built for the run's Skill nodes by buildProviders.
type selectedProfile struct {
	Name           string
	Path           string
	Config         executionProfile
	builtProviders map[string]provider
	pluginLaunch   pluginLaunch
}

const builtinProfileName = "built-in"

// builtinProfile configures every registered provider with its defaults, so a
// project without a profiles file reads credentials from the environment.
func builtinProfile() (*selectedProfile, error) {
	providers := map[string]yaml.Node{}
	for _, registration := range providerRegistry {
		var entry yaml.Node
		if err := yaml.Unmarshal([]byte(registration.sampleEntry), &entry); err != nil {
			return nil, fmt.Errorf("provider %s sample entry: %w", registration.name, err)
		}
		if len(entry.Content) == 0 {
			return nil, fmt.Errorf("provider %s has an empty sample entry", registration.name)
		}
		providers[registration.name] = *entry.Content[0]
	}
	return &selectedProfile{Name: builtinProfileName, Config: executionProfile{Providers: providers}}, nil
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
		return builtinProfile()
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

// configuredProvider returns the registration of the named provider, a
// built-in one or a plugin declared in katabira.yml, and its settings in the
// profile.
func (p *selectedProfile) configuredProvider(name string) (providerRegistration, *yaml.Node, error) {
	registration, ok := lookupRegistration(name)
	if !ok {
		registration, ok = p.pluginLaunch.registration(name)
	}
	if !ok {
		return providerRegistration{}, nil, fmt.Errorf("unsupported provider %q (choose %s, or declare a plugin in katabira.yml)", name, strings.Join(providerNames(), ", "))
	}
	var found *yaml.Node
	for key, value := range p.Config.Providers {
		if canonicalProvider(key) != registration.name {
			continue
		}
		if found != nil {
			return providerRegistration{}, nil, fmt.Errorf("profile %q has duplicate aliases for provider %q", p.Name, registration.name)
		}
		found = &value
	}
	if found == nil {
		return providerRegistration{}, nil, fmt.Errorf("provider %q is not configured in profile %q", name, p.Name)
	}
	return registration, found, nil
}

// buildProviders builds each named provider from the profile once.
func (p *selectedProfile) buildProviders(ctx context.Context, names []string) error {
	if p.builtProviders == nil {
		p.builtProviders = map[string]provider{}
	}
	for _, name := range names {
		registration, entry, err := p.configuredProvider(name)
		if err != nil {
			return err
		}
		canonical := registration.name
		if p.builtProviders[canonical] != nil {
			continue
		}
		settings, err := newRenderedSettings(entry)
		if err != nil {
			return fmt.Errorf("profile %q provider %q: %w", p.Name, canonical, err)
		}
		built, err := registration.build(ctx, settings)
		if err != nil {
			return fmt.Errorf("profile %q provider %q: %w", p.Name, canonical, err)
		}
		p.builtProviders[canonical] = built
	}
	return nil
}

// closeProviders stops the built providers that hold resources, such as
// plugin processes.
func (p *selectedProfile) closeProviders() {
	for name, built := range p.builtProviders {
		closer, ok := built.(io.Closer)
		if !ok {
			continue
		}
		if err := closer.Close(); err != nil {
			slog.Warn("cannot stop provider", "provider", name, "error", err)
		}
	}
}

// builtProvider returns the provider buildProviders built for name.
func (p *selectedProfile) builtProvider(name string) (provider, error) {
	built := p.builtProviders[canonicalProvider(name)]
	if built == nil {
		return nil, fmt.Errorf("provider %q was not prepared for this run", name)
	}
	return built, nil
}

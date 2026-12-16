package katabira

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func providerFromYAML(t *testing.T, name, settings string) (provider, error) {
	t.Helper()
	registration, ok := lookupRegistration(name)
	if !ok {
		t.Fatalf("provider %q is not registered", name)
	}
	var entry yaml.Node
	if err := yaml.Unmarshal([]byte(settings), &entry); err != nil {
		t.Fatal(err)
	}
	s, err := newRenderedSettings(entry.Content[0])
	if err != nil {
		return nil, err
	}
	return registration.build(t.Context(), s)
}

func profileFromYAML(t *testing.T, source string) *selectedProfile {
	t.Helper()
	var config executionProfile
	if err := yaml.Unmarshal([]byte(source), &config); err != nil {
		t.Fatal(err)
	}
	return &selectedProfile{Name: "main", Config: config}
}

func TestProviderRejectsSettingsItDoesNotUse(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")
	for _, tt := range []struct{ provider, settings, unusedKey, unusedValue string }{
		{"gemini", "auth: {type: api_key, api_key: k}\n", "region", "us-east-1"},
		{"gemini", "auth: {type: api_key, api_key: k}\n", "base_url", "http://localhost"},
		{"ollama", "auth: {type: none}\n", "region", "us-east-1"},
		{"bedrock", "auth: {type: aws}\n", "base_url", "http://localhost"},
	} {
		t.Run(tt.provider+" "+tt.unusedKey, func(t *testing.T) {
			if _, err := providerFromYAML(t, tt.provider, tt.settings); err != nil {
				t.Fatalf("settings without the unused key: %v", err)
			}
			if _, err := providerFromYAML(t, tt.provider, tt.settings+tt.unusedKey+": "+tt.unusedValue+"\n"); err == nil {
				t.Fatal("settings with the unused key were accepted")
			}
		})
	}
}

func TestBuiltinProfileUsesEnvironment(t *testing.T) {
	for _, tt := range []struct {
		provider string
		key      string
	}{
		{"gemini", "GOOGLE_API_KEY"},
		{"claude", "ANTHROPIC_API_KEY"},
		{"openai", "OPENAI_API_KEY"},
	} {
		t.Run(tt.provider, func(t *testing.T) {
			t.Setenv(tt.key, "")
			profile, err := builtinProfile()
			if err != nil {
				t.Fatal(err)
			}
			if err := profile.buildProviders(t.Context(), []string{tt.provider}); err == nil || !strings.Contains(err.Error(), "auth.api_key") {
				t.Fatalf("empty credential error = %v", err)
			}
			t.Setenv(tt.key, "test-key")
			if err := profile.buildProviders(t.Context(), []string{tt.provider}); err != nil {
				t.Fatalf("build %s: %v", tt.provider, err)
			}
			if _, err := profile.builtProvider(tt.provider); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBuildProvidersBuildsEachProviderOnce(t *testing.T) {
	builds := 0
	useProviderRegistry(t, providerRegistration{name: "counted", aliases: []string{"alias"}, sampleEntry: "{}\n", build: func(context.Context, renderedSettings) (provider, error) {
		builds++
		return fakeProvider{}, nil
	}})
	profile := profileFromYAML(t, "providers:\n  counted: {}\n")
	if err := profile.buildProviders(t.Context(), []string{"alias", "counted", "counted"}); err != nil {
		t.Fatal(err)
	}
	if builds != 1 {
		t.Fatalf("builds = %d", builds)
	}
	if _, err := profile.builtProvider("alias"); err != nil {
		t.Fatal(err)
	}
	if _, err := profile.builtProvider("other"); err == nil {
		t.Fatal("unprepared provider was returned")
	}
	if err := profile.buildProviders(t.Context(), []string{"missing"}); err == nil || !strings.Contains(err.Error(), "unsupported provider") {
		t.Fatalf("unknown provider error = %v", err)
	}
}

func TestSampleProfilesListsEveryRegisteredProvider(t *testing.T) {
	var file profileFile
	if err := yaml.Unmarshal([]byte(sampleProfiles()), &file); err != nil {
		t.Fatal(err)
	}
	main := file.Profiles["main"]
	for _, name := range providerNames() {
		if _, ok := main.Providers[name]; !ok {
			t.Errorf("sample profile has no %s", name)
		}
	}
	if len(main.Providers) != len(providerRegistry) {
		t.Fatalf("sample providers = %d, registry = %d", len(main.Providers), len(providerRegistry))
	}
}

func TestConfiguredProviderRejectsDuplicateAliases(t *testing.T) {
	profile := profileFromYAML(t, "providers:\n  claude: {}\n  anthropic: {}\n")
	if _, _, err := profile.configuredProvider("anthropic"); err == nil || !strings.Contains(err.Error(), "duplicate aliases") {
		t.Fatalf("duplicate alias error = %v", err)
	}
}

func TestPrepareProjectBuildsOnlySelectedSkillProviders(t *testing.T) {
	useProviderRegistry(t,
		fakeRegistration("alpha", fakeProvider{}),
		providerRegistration{name: "beta", sampleEntry: "{}\n", build: func(context.Context, renderedSettings) (provider, error) {
			return nil, fmt.Errorf("beta has no credentials")
		}},
	)
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    config: {provider: alpha, model: m, tags: [one]}\n  - name: b\n    config: {provider: beta, model: m, tags: [two]}\n  - name: c\n    config: {provider: beta, model: m, tags: [one]}\n",
		"nodes/a/SKILL.md": "---\nname: a\ndescription: d\n---\na\n",
		"nodes/b/SKILL.md": "---\nname: b\ndescription: d\n---\nb\n",
		"nodes/c.sh":       "echo c\n",
	})
	plan, err := prepareProject(t.Context(), project, "", "", "one", "", "r1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.profile.builtProvider("alpha"); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareProject(t.Context(), project, "", "", "", "", "r2", false); err == nil || !strings.Contains(err.Error(), "beta has no credentials") {
		t.Fatalf("all nodes: %v", err)
	}
}

func TestSampleProfilesMatchesExamples(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("examples", "profiles.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != sampleProfiles() {
		t.Fatalf("examples/profiles.yml differs from sampleProfiles():\n%s", sampleProfiles())
	}
}

package main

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
	s, err := newProviderSettings(entry.Content[0])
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

func TestProviderSettingsRenderEnvAndRejectUnknownKeys(t *testing.T) {
	t.Setenv("KATABIRA_TEST_KEY", "rendered")
	var entry yaml.Node
	if err := yaml.Unmarshal([]byte("auth:\n  type: api_key\n  api_key: \"{{ env('KATABIRA_TEST_KEY') }}\"\nlist: [\"{{ env('KATABIRA_TEST_KEY') }}\"]\n"), &entry); err != nil {
		t.Fatal(err)
	}
	settings, err := newProviderSettings(entry.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	var known struct {
		Auth struct {
			Type   string `yaml:"type"`
			APIKey string `yaml:"api_key"`
		} `yaml:"auth"`
		List []string `yaml:"list"`
	}
	if err := settings.Decode(&known); err != nil {
		t.Fatal(err)
	}
	if known.Auth.APIKey != "rendered" || known.List[0] != "rendered" {
		t.Fatalf("decoded = %+v", known)
	}
	var partial struct {
		Auth struct {
			Type string `yaml:"type"`
		} `yaml:"auth"`
	}
	if err := settings.Decode(&partial); err == nil || !strings.Contains(err.Error(), "api_key") {
		t.Fatalf("unknown key error = %v", err)
	}
	if err := yaml.Unmarshal([]byte("auth:\n  api_key: \"{{ env('UNSET_KATABIRA_TEST_KEY') }}\"\n"), &entry); err != nil {
		t.Fatal(err)
	}
	if _, err := newProviderSettings(entry.Content[0]); err == nil || !strings.Contains(err.Error(), "auth.api_key") || !strings.Contains(err.Error(), "UNSET_KATABIRA_TEST_KEY") {
		t.Fatalf("missing env error = %v", err)
	}
}

func TestProviderRejectsSettingsItDoesNotUse(t *testing.T) {
	for _, tt := range []struct{ provider, settings, key string }{
		{"gemini", "auth: {type: api_key, api_key: k}\nregion: us-east-1\n", "region"},
		{"gemini", "auth: {type: api_key, api_key: k}\nbase_url: http://localhost\n", "base_url"},
		{"ollama", "auth: {type: none}\nregion: us-east-1\n", "region"},
		{"bedrock", "auth: {type: aws}\nbase_url: http://localhost\n", "base_url"},
	} {
		t.Run(tt.provider+" "+tt.key, func(t *testing.T) {
			if _, err := providerFromYAML(t, tt.provider, tt.settings); err == nil || !strings.Contains(err.Error(), "field "+tt.key+" not found") {
				t.Fatalf("err = %v", err)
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
	useProviderRegistry(t, providerRegistration{name: "counted", aliases: []string{"alias"}, sampleEntry: "{}\n", build: func(context.Context, providerSettings) (provider, error) {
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

func TestProviderSettingsKeepUnquotedScalarsAsWritten(t *testing.T) {
	var entry yaml.Node
	source := "base: &base\n  profile: 012345678901\nauth:\n  <<: *base\n  organization_id: 123456789012345678901234\n  api_key: 1.10\n  hex: 0x1F\n"
	if err := yaml.Unmarshal([]byte(source), &entry); err != nil {
		t.Fatal(err)
	}
	settings, err := newProviderSettings(entry.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Base struct {
			Profile string `yaml:"profile"`
		} `yaml:"base"`
		Auth struct {
			Profile        string `yaml:"profile"`
			OrganizationID string `yaml:"organization_id"`
			APIKey         string `yaml:"api_key"`
			Hex            string `yaml:"hex"`
		} `yaml:"auth"`
	}
	if err := settings.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Auth.Profile != "012345678901" || got.Auth.OrganizationID != "123456789012345678901234" || got.Auth.APIKey != "1.10" || got.Auth.Hex != "0x1F" {
		t.Fatalf("decoded = %+v", got.Auth)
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
		providerRegistration{name: "beta", sampleEntry: "{}\n", build: func(context.Context, providerSettings) (provider, error) {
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
	plan, err := prepareProject(t.Context(), project, "", "", "one", "r1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.profile.builtProvider("alpha"); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareProject(t.Context(), project, "", "", "", "r2"); err == nil || !strings.Contains(err.Error(), "beta has no credentials") {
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

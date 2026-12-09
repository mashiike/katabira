package katabira

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRenderedSettingsRenderEnvAndRejectUnknownKeys(t *testing.T) {
	t.Setenv("KATABIRA_TEST_KEY", "rendered")
	var entry yaml.Node
	if err := yaml.Unmarshal([]byte("auth:\n  type: api_key\n  api_key: \"{{ env('KATABIRA_TEST_KEY') }}\"\nlist: [\"{{ env('KATABIRA_TEST_KEY') }}\"]\n"), &entry); err != nil {
		t.Fatal(err)
	}
	settings, err := newRenderedSettings(entry.Content[0])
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
	if _, err := newRenderedSettings(entry.Content[0]); err == nil || !strings.Contains(err.Error(), "auth.api_key") || !strings.Contains(err.Error(), "UNSET_KATABIRA_TEST_KEY") {
		t.Fatalf("missing env error = %v", err)
	}
}

func TestRenderedSettingsKeepUnquotedScalarsAsWritten(t *testing.T) {
	var entry yaml.Node
	source := "base: &base\n  profile: 012345678901\nauth:\n  <<: *base\n  organization_id: 123456789012345678901234\n  api_key: 1.10\n  hex: 0x1F\n"
	if err := yaml.Unmarshal([]byte(source), &entry); err != nil {
		t.Fatal(err)
	}
	settings, err := newRenderedSettings(entry.Content[0])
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

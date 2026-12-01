package main

import (
	"slices"
	"strings"
	"testing"
)

func TestProfileTemplateAllowsOnlyEnv(t *testing.T) {
	t.Setenv("KATABIRA_TEST_KEY", "secret-value")
	got, err := renderProfileValue("prefix-{{ env('KATABIRA_TEST_KEY') }}")
	if err != nil || got != "prefix-secret-value" {
		t.Fatalf("render profile = %q, %v", got, err)
	}
	if _, err := renderProfileValue("{{ env('MISSING_KATABIRA_TEST_KEY', 'fallback') }}"); err != nil {
		t.Fatalf("env default: %v", err)
	}
	for _, expression := range []string{"{{ ref('a') }}", "{{ config('if', 'false') }}", "{{ shell_quote(env('KATABIRA_TEST_KEY')) }}"} {
		if _, err := renderProfileValue(expression); err == nil {
			t.Errorf("profile accepted %q", expression)
		}
	}
}

func TestNodeTemplateFindsRefsWithoutEvaluating(t *testing.T) {
	const source = `{{ env('UNSET_KATABIRA_TEST_FLAG', 'no') == 'yes' ? ref('a') : ref('b') }}`
	parsed, err := parseTemplate(source, nodeTemplate)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(parsed.refs, []string{"a", "b"}) {
		t.Fatalf("refs = %q", parsed.refs)
	}
	got, err := render(source, func(id string) (string, error) { return "run/" + id, nil })
	if err != nil || got.Text != "run/b" {
		t.Fatalf("render node = %+v, %v", got, err)
	}
}

func TestNodeTemplateRejectsDynamicRefAndConfig(t *testing.T) {
	for _, source := range []string{
		"{{ ref(env('KATABIRA_NODE_ID')) }}",
		"{{ config('if', 'false') }}",
		"{{ env('UNSET_KATABIRA_TEST_VALUE') }}",
	} {
		if strings.Contains(source, "UNSET_") {
			if _, err := render(source, nil); err == nil {
				t.Errorf("render accepted unset env in %q", source)
			}
			continue
		}
		if _, err := parseTemplate(source, nodeTemplate); err == nil {
			t.Errorf("prepare accepted %q", source)
		}
	}
}

func TestNodeTemplateShellQuoteAndQuotedDelimiter(t *testing.T) {
	got, err := render(`file={{ shell_quote(ref('a')) }} marker={{ '}}' }}`, func(string) (string, error) {
		return "a'b", nil
	})
	if err != nil || got.Text != "file='a'\\''b' marker=}}" {
		t.Fatalf("render = %+v, %v", got, err)
	}
}

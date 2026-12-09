package katabira

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

func initProject(path string, input io.Reader, output io.Writer) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if entries, err := os.ReadDir(path); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s is not empty", path)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	reader := bufio.NewReader(input)
	ask := func(label, fallback string) (string, error) {
		prompt := label + ": "
		if fallback != "" {
			prompt = label + " [" + fallback + "]: "
		}
		if _, err := io.WriteString(output, prompt); err != nil {
			return "", err
		}
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return "", err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			line = fallback
		}
		return line, nil
	}
	name, err := ask("Project name", filepath.Base(path))
	if err != nil {
		return err
	}
	providerName, err := ask("Provider ("+strings.Join(providerNames(), "/")+")", "gemini")
	if err != nil {
		return err
	}
	providerName = strings.ToLower(providerName)
	if _, ok := lookupRegistration(providerName); !ok {
		return fmt.Errorf("unsupported provider %q", providerName)
	}
	modelFallback := ""
	if canonicalProvider(providerName) == "gemini" {
		modelFallback = "gemini-flash-latest"
	}
	model, err := ask("Default model ID", modelFallback)
	if err != nil {
		return err
	}
	if model == "" {
		return fmt.Errorf("model ID is required")
	}
	var scalars []any
	for _, value := range []string{name, providerName, model} {
		data, err := yaml.Marshal(value)
		if err != nil {
			return err
		}
		scalars = append(scalars, strings.TrimSpace(string(data)))
	}
	files := sampleFiles()
	files["katabira.yml"] = fmt.Sprintf("# Project settings. Provider credentials are configured in profiles.yml.\nconfig-version: %s\nname: %s\nprofile: main\n\n# Defaults for Skill nodes; individual nodes can override these settings.\nnodes:\n  +provider: %s\n  +model: %s\n\n# Each endpoint runs only nodes with its tag. Set KATABIRA_WEBHOOK_TOKEN before serving.\nendpoints:\n  - path: /compare/gemini-claude\n    methods: [POST]\n    tag: gemini-claude\n    auth:\n      type: bearer\n      token: \"{{ env('KATABIRA_WEBHOOK_TOKEN') }}\"\n  - path: /compare/gemini-gpt\n    methods: [POST]\n    tag: gemini-gpt\n    auth:\n      type: bearer\n      token: \"{{ env('KATABIRA_WEBHOOK_TOKEN') }}\"\n  - path: /compare/claude-gpt\n    methods: [POST]\n    tag: claude-gpt\n    auth:\n      type: bearer\n      token: \"{{ env('KATABIRA_WEBHOOK_TOKEN') }}\"\n\n  # Endpoints answer asynchronously by default: 202 with an empty body, and the\n  # run continues in the background. Uncomment the examples below to try the\n  # other settings.\n  #\n  # A sync endpoint waits for the run: 200 when it succeeds, 500 when it fails,\n  # and 503 when it is canceled. The body is empty unless response is set, and\n  # response.body is rendered only for a successful run.\n  # - path: /compare/gemini-claude/sync\n  #   methods: [POST]\n  #   tag: gemini-claude\n  #   invocation: sync\n  #   auth:\n  #     type: bearer\n  #     token: \"{{ env('KATABIRA_WEBHOOK_TOKEN') }}\"\n  #   response:\n  #     content-type: application/json\n  #     body: '{\"run_id\": {{ run_id | tojson }}, \"status\": \"success\"}'\n  #\n  # An async endpoint answers 202 at once; invocation: async is the default.\n  # - path: /compare/gemini-claude/async\n  #   methods: [POST]\n  #   tag: gemini-claude\n  #   invocation: async\n  #   auth:\n  #     type: bearer\n  #     token: \"{{ env('KATABIRA_WEBHOOK_TOKEN') }}\"\n", append([]any{supportedConfigVersion}, scalars...)...)
	files["profiles.yml"] = sampleProfiles()
	files[".gitignore"] = ".katabira/\n"
	for rel, content := range files {
		file := filepath.Join(path, rel)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(content), 0644); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(output, "Created %s\n", path)
	return err
}

// sampleProfiles returns a profiles.yml whose main profile configures every
// registered provider with its sample entry.
func sampleProfiles() string {
	var out strings.Builder
	out.WriteString("# env() reads credential settings from environment variables at runtime.\n# Only providers used by selected Skill nodes are initialized.\nprofiles:\n  main:\n    providers:\n")
	for _, registration := range providerRegistry {
		fmt.Fprintf(&out, "      %s:\n", registration.name)
		for _, line := range strings.Split(strings.TrimSuffix(registration.sampleEntry, "\n"), "\n") {
			fmt.Fprintf(&out, "        %s\n", line)
		}
	}
	return out.String()
}

func skill(name, description, body string) string {
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s\n", name, description, body)
}

func skillWithAllowedTools(name, description, allowedTools, body string) string {
	return strings.Replace(skill(name, description, body), "\n---\n\n", "\nallowed-tools: "+allowedTools+"\n---\n\n", 1)
}

func skillWithTags(source string, tags ...string) string {
	return strings.Replace(source, "\n---\n\n", "\nmetadata:\n  tags: \""+strings.Join(tags, " ")+"\"\n---\n\n", 1)
}

const sampleSchema = `nodes:
  - name: criteria
    output:
      - name: request
        type: string
        description: Summary of the request
      - name: criteria
        type: array
        items: string
        description: Comparison criteria
      - name: report_dir
        type: string
        description: Directory under reports/ where the report is saved
  - name: gemini
    output: &research
      - name: model
        type: string
      - name: findings
        type: array
        items: string
  - name: claude
    output: *research
  - name: gpt
    output: *research
  - name: synthesis
    output:
      - name: comparison
        type: string
        description: Markdown that compares the models criterion by criterion
  - name: prepare-report
    description: Create the report directory
    config:
      tags: [gemini-claude, gemini-gpt, claude-gpt]
    output:
      - name: report_dir
        type: string
  - name: write-report
    output:
      - name: report_path
        type: string
        description: Path of the report returned by the Write tool
`

func sampleFiles() map[string]string {
	files := map[string]string{}
	root := "nodes/sample/"
	files[root+"criteria/SKILL.md"] = skillWithTags(skill("criteria", "Decide the criteria for comparing LLMs and where to save the report", `Read the request and decide request (a summary of it), criteria (the comparison criteria), and report_dir.
report_dir must be a relative path under reports/. If the request names a place to save the report, choose a name for it under reports/.
A shell node creates report_dir, and the report is written inside it.`), "gemini-claude", "gemini-gpt", "claude-gpt")
	for _, item := range []struct {
		id, subject string
		tags        []string
	}{
		{"gemini", "Google Gemini", []string{"gemini-claude", "gemini-gpt"}},
		{"claude", "Anthropic Claude", []string{"gemini-claude", "claude-gpt"}},
		{"gpt", "OpenAI GPT", []string{"gemini-gpt", "claude-gpt"}},
	} {
		files[root+item.id+"/SKILL.md"] = skillWithTags(skillWithAllowedTools(item.id, "Research "+item.subject+" against the comparison criteria", "WebSearch WebFetch",
			"Node execution ID of the comparison criteria: {{ ref('criteria') }}\n\n"+
				"Read request and criteria with ReadNodeResult. Research "+item.subject+" on the web with WebSearch, check the pages you need with WebFetch, and summarize how it fares on each criterion.\n"+
				"If WebSearch or WebFetch fails, answer from what you already know and say so in findings, along with the limits of that knowledge. Do not state recent facts you could not confirm as certain."), item.tags...)
	}
	files[root+"synthesis/SKILL.md"] = skillWithTags(skill("synthesis", "Combine the research on the selected models", `Read the research results selected for this run with ReadNodeResult.

{% if selected('gemini') %}
- Gemini: {{ ref('gemini') }}
{% endif %}
{% if selected('claude') %}
- Claude: {{ ref('claude') }}
{% endif %}
{% if selected('gpt') %}
- GPT: {{ ref('gpt') }}
{% endif %}

Write the differences for each criterion as Markdown in comparison.`), "gemini-claude", "gemini-gpt", "claude-gpt")
	files[root+"schema.yml"] = sampleSchema
	files[root+"prepare-report.sh"] = `#!/bin/sh
set -eu

criteria_result={{ ref('criteria') | shell_quote }}
report_dir=$(jq -er '.output.report_dir | select(type == "string" and length > 0)' "$criteria_result")
case "$report_dir" in
reports/*) ;;
*) echo "report_dir must be a relative path under reports/: $report_dir" >&2; exit 1 ;;
esac
case "/$report_dir/" in
*/../*) echo "report_dir must not contain ..: $report_dir" >&2; exit 1 ;;
esac
mkdir -p -- "$report_dir"
jq -n --arg dir "$report_dir" '{status:"success", output:{report_dir:$dir}}' > "$KATABIRA_RESULT_FILE"
`
	files[root+"write-report/SKILL.md"] = skillWithTags(skillWithAllowedTools("write-report", "Save the combined comparison as a report", "Edit(reports/**)", `Read these two node results with ReadNodeResult.

- Comparison: {{ ref('synthesis') }}
- Prepared report directory: {{ ref('prepare-report') }}

Turn the comparison into a readable Markdown report and save it with the Write tool as report.md in the report_dir of the prepared report directory.
Put the path that the Write tool returned in output.report_path.`), "gemini-claude", "gemini-gpt", "claude-gpt")
	return files
}

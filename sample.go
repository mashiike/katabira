package main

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
		if fallback == "" {
			fmt.Fprintf(output, "%s: ", label)
		} else {
			fmt.Fprintf(output, "%s [%s]: ", label, fallback)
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
	provider, err := ask("Provider (gemini/claude/openai/ollama)", "gemini")
	if err != nil {
		return err
	}
	provider = strings.ToLower(provider)
	switch provider {
	case "gemini", "claude", "openai", "ollama":
	default:
		return fmt.Errorf("unsupported provider %q", provider)
	}
	modelFallback := ""
	if provider == "gemini" {
		modelFallback = "gemini-flash-latest"
	}
	model, err := ask("Default model ID", modelFallback)
	if err != nil {
		return err
	}
	if model == "" {
		return fmt.Errorf("model ID is required")
	}
	var cfg projectConfig
	cfg.Name = name
	cfg.DefaultAgent.Provider = provider
	cfg.DefaultAgent.Model = model
	configData, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	files := sampleFiles()
	files["katabira.yml"] = string(configData)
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
	fmt.Fprintf(output, "Created %s\n", path)
	return nil
}

func skill(name, description, schema, body string) string {
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n```json output-schema\n%s\n```\n\n%s\n", name, description, schema, body)
}

func skillWithReportTool(name, description, schema, body string) string {
	return strings.Replace(skill(name, description, schema, body), "\n---\n\n", "\nallowed-tools: write_report\n---\n\n", 1)
}

const criteriaSchema = `{
  "type": "object",
  "required": ["request", "criteria", "report_dir"],
  "properties": {
    "request": {"type": "string", "minLength": 1},
    "criteria": {"type": "array", "minItems": 1, "items": {"type": "string"}},
    "report_dir": {"type": "string", "minLength": 1}
  },
  "additionalProperties": false
}`

const researchSchema = `{
  "type": "object",
  "required": ["model", "findings"],
  "properties": {
    "model": {"type": "string"},
    "findings": {"type": "array", "minItems": 1, "items": {"type": "string"}}
  },
  "additionalProperties": false
}`

const synthesisSchema = `{
  "type": "object",
  "required": ["comparison"],
  "properties": {"comparison": {"type": "string", "minLength": 1}},
  "additionalProperties": false
}`

const reportSchema = `{
  "type": "object",
  "required": ["report_path"],
  "properties": {"report_path": {"type": "string", "minLength": 1}},
  "additionalProperties": false
}`

func sampleFiles() map[string]string {
	files := map[string]string{}
	root := "nodes/sample/"
	files[root+"criteria/SKILL.md"] = skill("criteria", "入力からLLMの比較条件とレポート保存先を決める", criteriaSchema, `入力された依頼を整理し、request、比較条件、report_dir を決めてください。
入力に保存先があればそれを採用し、なければ reports/ 配下の適切な相対パスを選んでください。
report_dir は shell でディレクトリ作成に使われます。`)
	for _, item := range []struct{ id, subject string }{
		{"gemini", "Google Gemini"},
		{"claude", "Anthropic Claude"},
		{"gpt", "OpenAI GPT"},
	} {
		files[root+item.id+"/SKILL.md"] = skill(item.id, item.subject+"を比較条件に沿って調べる", researchSchema,
			"比較条件のノード実行 ID: {{ ref('criteria') }}\n\n"+
				"read_node_result で request と criteria を取得し、"+item.subject+" について比較条件ごとの特徴を整理してください。\n"+
				"このサンプルは事前学習済み知識を使います。確証のない最新情報は断定せず、情報の限界も findings に含めてください。")
	}
	files[root+"synthesis/SKILL.md"] = skill("synthesis", "Gemini、Claude、GPT の調査結果を統合する", synthesisSchema, `次の三つの調査結果を read_node_result で取得してください。

- Gemini: {{ ref('gemini') }}
- Claude: {{ ref('claude') }}
- GPT: {{ ref('gpt') }}

比較条件ごとの差を Markdown の comparison にまとめてください。`)
	files[root+"prepare-report.sh"] = `#!/bin/sh
set -eu

# {{ config('output_schema', '{"type":"object","required":["report_dir"],"properties":{"report_dir":{"type":"string","minLength":1}},"additionalProperties":false}') }}
criteria_result={{ ref('criteria') | shell_quote }}
report_dir=$(jq -er '.output.report_dir | select(type == "string" and length > 0)' "$criteria_result")
mkdir -p -- "$report_dir"
jq -n --arg dir "$report_dir" '{status:"success", output:{report_dir:$dir}}' > "$KATABIRA_RESULT_FILE"
`
	files[root+"write-report/SKILL.md"] = skillWithReportTool("write-report", "統合結果をレポートとして保存する", reportSchema, `次の二つのノード結果を read_node_result で取得してください。

- 比較結果: {{ ref('synthesis') }}
- 保存先の準備結果: {{ ref('prepare-report') }}

比較結果を読みやすい Markdown レポートにして、write_report ツールで保存してください。
ツールが返したパスを output.report_path に入れてください。`)
	return files
}

package katabira

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutputJSONSchema(t *testing.T) {
	optional, required := false, true
	schema, err := outputJSONSchema([]outputField{
		{Name: "title", Type: "string", Description: "見出し"},
		{Name: "count", Type: "integer", Required: &required},
		{Name: "tags", Type: "array", Items: "string"},
		{Name: "note", Type: "string", Required: &optional},
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		output  string
		wantErr bool
	}{
		{"全フィールドあり", `{"title":"a","count":1,"tags":["x","y"],"note":"n"}`, false},
		{"任意フィールドなし", `{"title":"a","count":1,"tags":[]}`, false},
		{"required: true のフィールドなし", `{"title":"a","tags":[]}`, true},
		{"required 省略のフィールドなし", `{"count":1,"tags":[]}`, true},
		{"未定義のキー", `{"title":"a","count":1,"tags":[],"extra":1}`, true},
		{"型違い", `{"title":"a","count":"1","tags":[]}`, true},
		{"配列要素の型違い", `{"title":"a","count":1,"tags":[1]}`, true},
		{"入れ子のオブジェクト", `{"title":{"a":1},"count":1,"tags":[]}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateOutput(schema, json.RawMessage(tt.output))
			if (err != nil) != tt.wantErr {
				t.Fatalf("validate %s: err = %v, wantErr %v", tt.output, err, tt.wantErr)
			}
		})
	}
	if !strings.Contains(schema, `"description": "見出し"`) {
		t.Errorf("description is missing from schema:\n%s", schema)
	}
}

func TestOutputJSONSchemaRejectsNonFlatFields(t *testing.T) {
	tests := []struct {
		name   string
		fields []outputField
	}{
		{"フィールドなし", nil},
		{"名前なし", []outputField{{Type: "string"}}},
		{"名前の重複", []outputField{{Name: "a", Type: "string"}, {Name: "a", Type: "number"}}},
		{"object 型", []outputField{{Name: "a", Type: "object"}}},
		{"配列の配列", []outputField{{Name: "a", Type: "array", Items: "array"}}},
		{"items なしの配列", []outputField{{Name: "a", Type: "array"}}},
		{"配列以外に items", []outputField{{Name: "a", Type: "string", Items: "string"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := outputJSONSchema(tt.fields); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestLoadNodeSchemas(t *testing.T) {
	skill := "---\nname: %s\ndescription: d\n---\nbody\n"
	base := map[string]string{
		"nodes/a/SKILL.md":       strings.Replace(skill, "%s", "a", 1),
		"nodes/a/assets/x.yml":   "not: a schema file\n",
		"nodes/b.sh":             "echo b\n",
		"nodes/c/SKILL.md":       strings.Replace(skill, "%s", "c", 1),
		"nodes/.hidden/bad.yaml": "broken: [\n",
	}
	tests := []struct {
		name    string
		files   map[string]string
		wantErr string
		want    map[string]bool
	}{
		{
			name: "yml と yaml の複数ファイルに分けて書ける",
			files: map[string]string{
				"nodes/schema.yml":      "nodes:\n  - name: a\n    output:\n      - {name: x, type: string}\n",
				"nodes/sub/more.yaml":   "nodes:\n  - name: b\n    output:\n      - {name: y, type: number}\n",
				"nodes/sub/README.md":   "ignored\n",
				"nodes/sub/empty.yml":   "",
				"nodes/sub/other.txt":   "nodes: [",
				"nodes/sub/notes.yaml":  "nodes: []\n",
				"nodes/sub/second.yaml": "",
			},
			want: map[string]bool{"a": true, "b": true, "c": false},
		},
		{
			name:    "存在しないノード",
			files:   map[string]string{"nodes/schema.yml": "nodes:\n  - name: missing\n    output:\n      - {name: x, type: string}\n"},
			wantErr: `unknown node "missing"`,
		},
		{
			name: "同じノードを二か所で定義",
			files: map[string]string{
				"nodes/one.yml": "nodes:\n  - name: a\n    output:\n      - {name: x, type: string}\n",
				"nodes/two.yml": "nodes:\n  - name: a\n    output:\n      - {name: x, type: string}\n",
			},
			wantErr: `node "a" is already defined`,
		},
		{
			name:    "未知のキー",
			files:   map[string]string{"nodes/schema.yml": "nodes:\n  - name: a\n    outputs:\n      - {name: x, type: string}\n"},
			wantErr: "outputs",
		},
		{
			name:    "入れ子の型",
			files:   map[string]string{"nodes/schema.yml": "nodes:\n  - name: a\n    output:\n      - {name: x, type: object}\n"},
			wantErr: `output field "x"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{}
			for k, v := range base {
				files[k] = v
			}
			for k, v := range tt.files {
				files[k] = v
			}
			project := writeProject(t, files)
			nodes, err := discover(project)
			if err != nil {
				t.Fatal(err)
			}
			err = loadNodeSchemas(project, nodes)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for id, has := range tt.want {
				if (nodes[id].Schema != "") != has {
					t.Errorf("%s schema = %q, want present=%v", id, nodes[id].Schema, has)
				}
			}
		})
	}
}

func TestResolveYAMLPath(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		want  string
	}{
		{"yml だけ", []string{"katabira.yml"}, "katabira.yml"},
		{"yaml だけ", []string{"katabira.yaml"}, "katabira.yaml"},
		{"両方あれば yml", []string{"katabira.yml", "katabira.yaml"}, "katabira.yml"},
		{"どちらもなければ yml", nil, "katabira.yml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("name: x\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := resolveYAMLPath(dir, "katabira")
			if err != nil {
				t.Fatal(err)
			}
			if got != filepath.Join(dir, tt.want) {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestSkillOutputSchemaFence(t *testing.T) {
	t.Parallel()
	fence := "```json output-schema\n[{\"name\": \"summary\", \"type\": \"string\"}]\n```\n"
	skill := "---\nname: a\ndescription: d\n---\nbefore\n%s\nafter\n"
	withFence := strings.Replace(skill, "%s", fence, 1)
	tests := []struct {
		name       string
		files      map[string]string
		wantErr    string
		wantSchema bool
	}{
		{
			name:       "フェンスの出力定義が使われ、本文からは消える",
			files:      map[string]string{"nodes/a/SKILL.md": withFence},
			wantSchema: true,
		},
		{
			name:  "フェンスがなければ出力定義もない",
			files: map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", "```json\n[]\n```\n", 1)},
		},
		{
			name: "スキーマファイルの config だけなら併用できる",
			files: map[string]string{
				"nodes/a/SKILL.md": withFence,
				"nodes/schema.yml": "nodes:\n  - name: a\n    config:\n      tags: [x]\n",
			},
			wantSchema: true,
		},
		{
			name: "スキーマファイルにも output があればエラー",
			files: map[string]string{
				"nodes/a/SKILL.md": withFence,
				"nodes/schema.yml": "nodes:\n  - name: a\n    output:\n      - {name: x, type: string}\n",
			},
			wantErr: "already declares its output in SKILL.md",
		},
		{
			name:    "知らないキー",
			files:   map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", "```json output-schema\n[{\"name\": \"s\", \"type\": \"string\", \"format\": \"x\"}]\n```\n", 1)},
			wantErr: "output-schema:",
		},
		{
			name:    "フィールドが空",
			files:   map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", "```json output-schema\n[]\n```\n", 1)},
			wantErr: "the field list is empty",
		},
		{
			name:    "フラットでない型",
			files:   map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", "```json output-schema\n[{\"name\": \"s\", \"type\": \"object\"}]\n```\n", 1)},
			wantErr: "type must be",
		},
		{
			name:    "フィールドの後ろに閉じ括弧が余る",
			files:   map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", "```json output-schema\n[{\"name\": \"s\", \"type\": \"string\"}]]\n```\n", 1)},
			wantErr: "unexpected data after the field list",
		},
		{
			name:    "フィールドの後ろに別の値",
			files:   map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", "```json output-schema\n[{\"name\": \"s\", \"type\": \"string\"}] {}\n```\n", 1)},
			wantErr: "unexpected data after the field list",
		},
		{
			name:    "null",
			files:   map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", "```json output-schema\nnull\n```\n", 1)},
			wantErr: "the field list is empty",
		},
		{
			name:    "フェンスが2つ",
			files:   map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", fence+fence, 1)},
			wantErr: "more than one",
		},
		{
			name:    "閉じていないフェンス",
			files:   map[string]string{"nodes/a/SKILL.md": strings.Replace(skill, "%s", "```json output-schema\n[]\n", 1)},
			wantErr: "unterminated",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			project := writeProject(t, tt.files)
			nodes, err := discover(project)
			if err != nil {
				t.Fatal(err)
			}
			err = loadNodeSources(nodes)
			if err == nil {
				err = loadNodeSchemas(project, nodes)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			n := nodes["a"]
			if got := n.Schema != ""; got != tt.wantSchema {
				t.Fatalf("schema set = %v, want %v", got, tt.wantSchema)
			}
			if !tt.wantSchema {
				return
			}
			if err := validateOutput(n.Schema, json.RawMessage(`{"summary":"ok"}`)); err != nil {
				t.Errorf("valid output rejected: %v", err)
			}
			if err := validateOutput(n.Schema, json.RawMessage(`{"summary":1}`)); err == nil {
				t.Error("output of the wrong type was accepted")
			}
			if n.Source != "before\n\nafter\n" {
				t.Errorf("source = %q, want the fence removed", n.Source)
			}
		})
	}
}

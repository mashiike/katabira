package katabira

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateProject(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"正しいプロジェクト", map[string]string{
			"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /hook\n    auth: {type: none}\n",
			"nodes/a.sh":   "echo a\n",
			"nodes/b.sh":   "# {{ ref('a') }}\necho b\n",
		}, "valid: 2 nodes, 1 endpoints"},
		{"知らないノードへの ref", map[string]string{
			"katabira.yml": "config-version: v0\nname: test\n",
			"nodes/a.sh":   "# {{ ref('nope') }}\n",
		}, `unknown ref "nope"`},
		{"endpoint の response の誤り", map[string]string{
			"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /hook\n    auth: {type: none}\n    invocation: sync\n    response: {content-type: text/plain, body: \"{{ output('nope') }}\"}\n",
			"nodes/a.sh":   "echo a\n",
		}, `unknown output "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := writeProject(t, tt.files)
			var out strings.Builder
			err := runCLI(t.Context(), []string{"validate", "--project", project}, strings.NewReader(""), &out)
			got := out.String()
			if err != nil {
				got = err.Error()
			}
			if !strings.Contains(got, tt.want) {
				t.Fatalf("validate = %q, want %q", got, tt.want)
			}
			if _, err := os.Stat(filepath.Join(project, ".katabira", "runs")); !os.IsNotExist(err) {
				t.Fatalf("runs directory: %v; validate must not create a run", err)
			}
		})
	}
}

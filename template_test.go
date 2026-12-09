package katabira

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func refRecorder(prefix string, called *[]string) func(string) (string, error) {
	return func(id string) (string, error) {
		*called = append(*called, id)
		return prefix + id, nil
	}
}

func TestProfileTemplateAllowsOnlyEnv(t *testing.T) {
	t.Setenv("KATABIRA_TEST_KEY", "secret-value")
	tests := []struct {
		name    string
		source  string
		want    string
		wantErr bool
	}{
		{"env", "prefix-{{ env('KATABIRA_TEST_KEY') }}", "prefix-secret-value", false},
		{"env の既定値", "{{ env('MISSING_KATABIRA_TEST_KEY', 'fallback') }}", "fallback", false},
		{"未設定の env", "{{ env('MISSING_KATABIRA_TEST_KEY') }}", "", true},
		{"env の引数が多すぎる", "{{ env('MISSING_KATABIRA_TEST_KEY', 'a', 'b') }}", "", true},
		{"ref は使えない", "{{ ref('a') }}", "", true},
		{"execute は使えない", "{{ execute }}", "", true},
		{"run_id は使えない", "{{ run_id }}", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := renderProfileValue(tt.source)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("render %q = %q, %v; want %q, wantErr %v", tt.source, got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestNodeTemplateVariables(t *testing.T) {
	tests := []struct {
		name     string
		source   string
		execute  bool
		want     string
		wantRefs []string
	}{
		{"ref", "x={{ ref('a') }}", false, "x=run/a", []string{"a"}},
		{"execute が false なら実行用の分岐を通らない", "{% if execute %}{{ ref('a') }}{% endif %}{{ ref('b') }}", false, "run/b", []string{"b"}},
		{"execute が true なら実行用の分岐を通る", "{% if execute %}{{ ref('a') }}{% endif %}{{ ref('b') }}", true, "run/arun/b", []string{"a", "b"}},
		{"run_id", "id={{ run_id }}", false, "id=r-1", nil},
		{"shell_quote フィルタ", "f={{ ref('a') | shell_quote }}", true, "f='run/a'", []string{"a"}},
		{"shell_quote で単引用符を逃がす", "f={{ \"it's\" | shell_quote }}", true, `f='it'\''s'`, nil},
		{"文字列中の閉じ記号", "m={{ '}}' }}", true, "m=}}", nil},
		{"組み込みフィルタ", "{{ 'abc' | upper }}-{{ ['a','b'] | join(',') }}", true, "ABC-a,b", nil},
		{"for と set", "{% set xs = ['a', 'b'] %}{% for x in xs %}{{ ref(x) }};{% endfor %}", false, "run/a;run/b;", []string{"a", "b"}},
		{"文字列でない値", "{{ 1 }} {{ 'a' if false else 2 }}", true, "1 2", nil},
		{"末尾の改行を残す", "echo hi\n", true, "echo hi\n", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var refs []string
			got, err := renderNodeTemplate(tt.source, nodeTemplateVars{Execute: tt.execute, RunID: "r-1", Ref: refRecorder("run/", &refs)})
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want || !slices.Equal(refs, tt.wantRefs) {
				t.Fatalf("render = %q refs %v, want %q refs %v", got, refs, tt.want, tt.wantRefs)
			}
		})
	}
}

func TestNodeTemplateRejects(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{"未定義の名前", "{{ foo }}"},
		{"GitHub Actions の式", "echo ${{ secrets.X }}"},
		{"docker の format", "docker inspect --format '{{.State}}' c"},
		{"閉じていない式", "only open {{ here"},
		{"include", "{% include 'x' %}"},
		{"import", "{% import 'x' as y %}"},
		{"extends", "{% extends 'x' %}"},
		{"macro", "{% macro m() %}x{% endmacro %}"},
		{"lipsum は登録しない", "{{ lipsum() }}"},
		{"bash の配列長", "n=${#ARR[@]}"},
		{"ref のエラーを伝える", "{{ ref('broken') }}"},
		{"フィルタを通した ref のエラー", "{{ ref('broken') | shell_quote }}"},
		{"default で隠れた ref のエラー", "{{ ref('broken') | default('x') }}"},
		{"リストの中の ref のエラー", "{{ [ref('broken')] | join(',') }}"},
		{"リストの中の env のエラー", "{{ [env('MISSING_KATABIRA_TEST_KEY')] | join(',') }}"},
		{"shell_quote を通した未定義の名前", "{{ foo | shell_quote }}"},
		{"output のエラーを伝える", "{{ output('broken') }}"},
		{"default で隠れた output のエラー", "{{ output('broken') | default('x') }}"},
		{"リストの中の output のエラー", "{{ [output('broken')] | join(',') }}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := renderNodeTemplate(tt.source, nodeTemplateVars{RunID: "r-1", Ref: func(id string) (string, error) {
				if id == "broken" {
					return "", fmt.Errorf("no result")
				}
				return id, nil
			}, Output: func(id string) (any, error) {
				if id == "broken" {
					return nil, fmt.Errorf("no result")
				}
				return id, nil
			}})
			if err == nil {
				t.Fatalf("render %q = %q, want an error", tt.source, got)
			}
		})
	}
}

func TestNodeTemplateRawKeepsLiteralBraces(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{"docker の format", "docker inspect --format '{% raw %}{{.State}}{% endraw %}' c", "docker inspect --format '{{.State}}' c"},
		{"GitHub Actions の式", "{% raw %}echo ${{ secrets.X }}{% endraw %}", "echo ${{ secrets.X }}"},
		{"bash の配列長", "n={% raw %}${#ARR[@]}{% endraw %}", "n=${#ARR[@]}"},
		{"式で書く", "n={{ '${#' }}ARR[@]}", "n=${#ARR[@]}"},
		{"JSON の波括弧", `{"a": {"b": 1}}`, `{"a": {"b": 1}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := renderNodeTemplate(tt.source, nodeTemplateVars{RunID: "r-1"})
			if err != nil || got != tt.want {
				t.Fatalf("render = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestNodeTemplateCommentSwallowsTextUntilClose(t *testing.T) {
	got, err := renderNodeTemplate("n=${#ARR[@]}\necho done #}\necho after", nodeTemplateVars{RunID: "r-1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "ARR") || !strings.Contains(got, "echo after") {
		t.Fatalf("render = %q; Jinja comment behavior changed", got)
	}
}

func TestEndpointResponseTemplateHidesEnvAndRef(t *testing.T) {
	t.Parallel()
	vars := endpointResponseTemplateVars{
		RunID: "run",
		Output: func(id string) (any, error) {
			if id == "broken" {
				return nil, fmt.Errorf("no result")
			}
			return "", nil
		},
		Status: func(string) (string, error) { return "success", nil },
	}
	for _, source := range []string{"{{ env('HOME') }}", "{{ ref('a') }}", "{{ selected('a') }}", "{{ output('broken') | default('x') }}"} {
		if got, err := renderEndpointResponseTemplate(source, vars); err == nil {
			t.Errorf("%s rendered %q; want an error", source, got)
		}
	}
	got, err := renderEndpointResponseTemplate("{{ run_id }} {{ status('a') }}", vars)
	if err != nil || got != "run success" {
		t.Fatalf("render = %q, %v", got, err)
	}
}

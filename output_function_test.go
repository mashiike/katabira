package katabira

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const zOutputSchemaYAML = "nodes:\n  - name: z\n    output:\n      - {name: summary, type: string}\n      - {name: count, type: integer}\n      - {name: tags, type: array, items: string}\n      - {name: note, type: string, required: false}\n"

const zScriptWritingSummaryCountTags = `printf '%s' '{"status":"success","output":{"summary":"say \"hi\"\nbye","count":3,"tags":["x","y"]}}' > "$KATABIRA_RESULT_FILE"` + "\n"

func readNodeResult(t *testing.T, project, runID, id string) nodeResult {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(runDirectory(project, runID), "nodes", id, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var result nodeResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func onlyRunID(t *testing.T, project string) string {
	t.Helper()
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	return runs[0].Name()
}

func TestOutputPassesUpstreamValuesToShellNodes(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "z.json")
	t.Setenv("KATABIRA_TEST_DUMP", dump)
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\n",
		"nodes/schema.yml": zOutputSchemaYAML,
		"nodes/z.sh":       zScriptWritingSummaryCountTags,
		"nodes/a.sh": "printf '%s' {{ output('z') | tojson | shell_quote }} > \"$KATABIRA_TEST_DUMP\"\n" +
			`printf '{"status":"success","output":"%s"}' {{ (output('z').count ~ '-' ~ output('z').tags[0] ~ '-' ~ (output('z').note is none)) | shell_quote }} > "$KATABIRA_RESULT_FILE"` + "\n",
		"nodes/plain.sh":  `printf '{"status":"success","output":"plain text"}' > "$KATABIRA_RESULT_FILE"` + "\n",
		"nodes/reader.sh": `printf '{"status":"success","output":"%s"}' {{ (output('plain') | upper) | shell_quote }} > "$KATABIRA_RESULT_FILE"` + "\n",
	})
	if err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard); err != nil {
		t.Fatal(err)
	}
	runID := onlyRunID(t, project)
	if a := readNodeResult(t, project, runID, "a"); a.Status != "success" || a.Raw != "3-x-True" {
		t.Fatalf("a = %+v; want integer 3 (not 3.0), the first tag, and a missing optional field as none", a)
	}
	if reader := readNodeResult(t, project, runID, "reader"); reader.Status != "success" || reader.Raw != "PLAIN TEXT" {
		t.Fatalf("reader = %+v; want the text output of a node without a schema", reader)
	}
	data, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Summary string   `json:"summary"`
		Count   int      `json:"count"`
		Tags    []string `json:"tags"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("tojson output %q: %v", data, err)
	}
	if got.Summary != "say \"hi\"\nbye" || got.Count != 3 || len(got.Tags) != 2 {
		t.Fatalf("tojson output = %+v", got)
	}
}

func TestMissingOptionalOutputFieldRendersAsNone(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\n",
		"nodes/schema.yml": zOutputSchemaYAML,
		"nodes/z.sh":       zScriptWritingSummaryCountTags,
		"nodes/a.sh":       `printf '{"status":"success","output":"%s"}' {{ (output('z').note ~ '|' ~ (output('z').note | default('d')) ~ '|' ~ (output('z').note | default('', true))) | shell_quote }} > "$KATABIRA_RESULT_FILE"` + "\n",
	})
	if err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if a := readNodeResult(t, project, onlyRunID(t, project), "a"); a.Status != "success" || a.Raw != "None|None|" {
		t.Fatalf("a = %+v; want none rendered as None, kept by default, and replaced by default with boolean true", a)
	}
}

func TestOutputFailsWhilePreparing(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{"項目名の誤り", "echo {{ output('z').summry | shell_quote }}\n", "prepare a"},
		{"ゼロ値での剰余は panic せずエラー", "echo {{ 7 % output('z').count }}\n", "template panicked"},
		{"自分自身の output", "echo {{ output('a') | shell_quote }}\n", "references itself"},
		{"存在しないノード", "echo {{ output('nope') | shell_quote }}\n", `unknown output "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := writeProject(t, map[string]string{
				"katabira.yml":     "config-version: v0\nname: test\n",
				"nodes/schema.yml": zOutputSchemaYAML,
				"nodes/z.sh":       zScriptWritingSummaryCountTags,
				"nodes/a.sh":       tt.source,
			})
			err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard)
			if err == nil || !strings.Contains(err.Error(), "prepare a") || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("run error = %v; want a preparation error containing %q", err, tt.want)
			}
		})
	}
}

func TestOutputInsideValueBranchIsNotDeclared(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\n",
		"nodes/schema.yml": "nodes:\n  - name: a\n    config: {tags: [t]}\n    output:\n      - {name: flag, type: boolean}\n  - name: b\n    config: {tags: [t]}\n  - name: c\n    config: {tags: [t]}\n",
		"nodes/a.sh":       `printf '{"status":"success","output":{"flag":true}}' > "$KATABIRA_RESULT_FILE"` + "\n",
		"nodes/b.sh":       `printf '{"status":"success","output":"b"}' > "$KATABIRA_RESULT_FILE"` + "\n",
		"nodes/c.sh":       "{% if output('a').flag %}echo {{ output('b') | shell_quote }}{% endif %}\n" + `printf '{"status":"success","output":"c"}' > "$KATABIRA_RESULT_FILE"` + "\n",
	})
	if err := runProjectWithTag(t.Context(), project, strings.NewReader("go"), io.Discard, "", "", "", "t", ""); err == nil {
		t.Fatal("run succeeded; want c to fail")
	}
	c := readNodeResult(t, project, onlyRunID(t, project), "c")
	if c.Status != "failed" || !strings.Contains(c.Remarks, `output "b" was not declared during preparation`) {
		t.Fatalf("c = %+v", c)
	}
}

func TestOutputReadsSavedResultsOnResume(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ready")
	t.Setenv("KATABIRA_TEST_READY", marker)
	project := writeProject(t, map[string]string{
		"katabira.yml":     "config-version: v0\nname: test\n",
		"nodes/schema.yml": zOutputSchemaYAML,
		"nodes/z.sh":       zScriptWritingSummaryCountTags,
		"nodes/a.sh":       "test -f \"$KATABIRA_TEST_READY\" || exit 1\n" + `printf '{"status":"success","output":"%s"}' {{ output('z').count | shell_quote }} > "$KATABIRA_RESULT_FILE"` + "\n",
	})
	if err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard); err == nil {
		t.Fatal("first run succeeded; want a to fail")
	}
	runID := onlyRunID(t, project)
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := runProjectWithTag(t.Context(), project, nil, io.Discard, runID, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if a := readNodeResult(t, project, runID, "a"); a.Status != "success" || a.Raw != "3" {
		t.Fatalf("a = %+v", a)
	}
}

func TestDecodeOutputValueConvertsBySchema(t *testing.T) {
	t.Parallel()
	schema, err := outputJSONSchema([]outputField{{Name: "n", Type: "integer"}, {Name: "f", Type: "number"}, {Name: "list", Type: "array", Items: "integer"}})
	if err != nil {
		t.Fatal(err)
	}
	value, err := decodeOutputValue(schema, json.RawMessage(`{"n":3.0,"f":1.5,"list":[1,2]}`))
	if err != nil {
		t.Fatal(err)
	}
	fields, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("value = %#v, want an object", value)
	}
	list, ok := fields["list"].([]any)
	if !ok || len(list) != 2 || fields["n"] != int64(3) || fields["f"] != 1.5 || list[1] != int64(2) {
		t.Fatalf("value = %#v", value)
	}
	for _, output := range []string{
		`{"n":3.5,"f":1,"list":[]}`,
		`{"n":1e30,"f":1,"list":[]}`,
		`{"n":9223372036854775808,"f":1,"list":[]}`,
		`{"n":"3","f":1,"list":[]}`,
		`{"n":1,"f":1,"list":"x"}`,
	} {
		if got, err := decodeOutputValue(schema, json.RawMessage(output)); err == nil {
			t.Errorf("decode %s = %#v, want an error", output, got)
		}
	}
	placeholder, err := outputPlaceholder(schema)
	if err != nil {
		t.Fatal(err)
	}
	zero, ok := placeholder.(map[string]any)
	if !ok {
		t.Fatalf("placeholder = %#v, want an object", placeholder)
	}
	zeroList, ok := zero["list"].([]any)
	if !ok || len(zeroList) != 1 || zero["n"] != int64(0) {
		t.Fatalf("placeholder = %#v", placeholder)
	}
}

func TestOutputWithoutSchemaKeepsWrittenJSON(t *testing.T) {
	tests := []struct {
		name    string
		written string
		tojson  string
		printed string
	}{
		{"オブジェクトはオブジェクトのまま", `{"a":1}`, `{"a":1}`, ""},
		{"JSON を入れた文字列は文字列のまま", `"{\"a\":1}"`, `"{\"a\":1}"`, `{"a":1}`},
		{"文字列", `"hello"`, `"hello"`, "hello"},
		{"整数は 123.0 でなく 123", `123`, `123`, "123"},
		{"小数", `1.5`, `1.5`, "1.5"},
		{"配列", `[1,"a",{"b":2.5}]`, `[1,"a",{"b":2.5}]`, ""},
		{"真偽値", `true`, `true`, ""},
		{"int64 に収まらない整数は桁を保つ", `12345678901234567890`, `12345678901234567890`, "12345678901234567890"},
		{"1.0 は 1.0 のまま", `1.0`, `1.0`, "1.0"},
		{"float64 に収まらない数も JSON のまま", `1e400`, `1e400`, "1e400"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			dump, resultFile := filepath.Join(dir, "dump"), filepath.Join(dir, "b.json")
			if err := os.WriteFile(resultFile, []byte(`{"status":"success","output":`+tt.written+`}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("KATABIRA_TEST_DUMP", dump)
			t.Setenv("KATABIRA_TEST_B", resultFile)
			project := writeProject(t, map[string]string{
				"katabira.yml": "config-version: v0\nname: test\n",
				"nodes/b.sh":   `cat "$KATABIRA_TEST_B" > "$KATABIRA_RESULT_FILE"` + "\n",
				"nodes/a.sh": "printf '%s\\n%s' {{ output('b') | tojson | shell_quote }} {{ output('b') | string | shell_quote }} > \"$KATABIRA_TEST_DUMP\"\n" +
					`printf '{"status":"success","output":"ok"}' > "$KATABIRA_RESULT_FILE"` + "\n",
			})
			if err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(dump)
			if err != nil {
				t.Fatal(err)
			}
			tojson, printed, _ := strings.Cut(string(data), "\n")
			if tojson != tt.tojson {
				t.Errorf("output('b') | tojson = %s, want %s", tojson, tt.tojson)
			}
			if tt.printed != "" && printed != tt.printed {
				t.Errorf("output('b') printed = %q, want %q", printed, tt.printed)
			}
		})
	}
}

func TestOutputFieldsWithoutSchemaAreReadWhenTheNodeRuns(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "dump")
	t.Setenv("KATABIRA_TEST_DUMP", dump)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\n",
		"nodes/b.sh":   `printf '{"status":"success","output":{"a":1}}' > "$KATABIRA_RESULT_FILE"` + "\n",
		"nodes/a.sh": "printf '%s' {{ output('b').a | shell_quote }} > \"$KATABIRA_TEST_DUMP\"\n" +
			`printf '{"status":"success","output":"ok"}' > "$KATABIRA_RESULT_FILE"` + "\n",
	})
	if err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard); err != nil {
		t.Fatalf("run error = %v; reading a field of an output without a schema is discouraged but allowed", err)
	}
	data, err := os.ReadFile(dump)
	if err != nil || string(data) != "1" {
		t.Fatalf("output('b').a = %q, %v; want 1", data, err)
	}
}

func TestOutputNullIsNoOutput(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\n",
		"nodes/b.sh":   `printf '{"status":"success","output":null}' > "$KATABIRA_RESULT_FILE"` + "\n",
	})
	if err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard); err == nil {
		t.Fatal("run succeeded; a success result whose output is null has no output")
	}
	if b := readNodeResult(t, project, onlyRunID(t, project), "b"); b.Status != "failed" || !strings.Contains(b.Remarks, "no output") {
		t.Fatalf("b = %+v", b)
	}
}

func TestDecodeJSONValue(t *testing.T) {
	got, err := decodeJSONValue([]byte(`{"a":[1,{"b":2.5}],"c":null,"d":12345678901234567890}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": []any{int64(1), map[string]any{"b": json.Number("2.5")}}, "c": nil, "d": json.Number("12345678901234567890")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decodeJSONValue = %#v, want %#v; nested integers must become int64 and other numbers keep their text", got, want)
	}
	if _, err := decodeJSONValue([]byte(`1 2`)); err == nil {
		t.Fatal("decodeJSONValue accepted data after the JSON value")
	}
}

func TestFromJSONDecodesText(t *testing.T) {
	tests := []struct {
		name    string
		written string
		want    string
		fails   bool
	}{
		{"JSON を入れた文字列を JSON に戻す", `"{\"a\":[1,2]}"`, `{"a":[1,2]}`, false},
		{"JSON でない文字列はノードの実行時に失敗する", `"hello"`, "", true},
		{"文字列でない値は失敗する", `{"a":1}`, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			dump, resultFile := filepath.Join(dir, "dump"), filepath.Join(dir, "b.json")
			if err := os.WriteFile(resultFile, []byte(`{"status":"success","output":`+tt.written+`}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("KATABIRA_TEST_DUMP", dump)
			t.Setenv("KATABIRA_TEST_B", resultFile)
			project := writeProject(t, map[string]string{
				"katabira.yml": "config-version: v0\nname: test\n",
				"nodes/b.sh":   `cat "$KATABIRA_TEST_B" > "$KATABIRA_RESULT_FILE"` + "\n",
				"nodes/a.sh": "printf '%s' {{ output('b') | fromjson | tojson | shell_quote }} > \"$KATABIRA_TEST_DUMP\"\n" +
					`printf '{"status":"success","output":"ok"}' > "$KATABIRA_RESULT_FILE"` + "\n",
			})
			err := runProject(t.Context(), project, strings.NewReader("go"), io.Discard)
			if tt.fails {
				if err == nil || strings.Contains(err.Error(), "prepare") {
					t.Fatalf("run error = %v; fromjson must fail when the node runs, not while preparing", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(dump)
			if err != nil || string(data) != tt.want {
				t.Fatalf("output('b') | fromjson | tojson = %q, %v; want %s", data, err, tt.want)
			}
		})
	}
}

func TestFromJSONPassesPreparationAndServeStartup(t *testing.T) {
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nendpoints:\n  - path: /hook\n    auth: {type: none}\n    invocation: sync\n" +
			"    response: {content-type: application/json, body: \"{{ (output('z').summary | fromjson).x | tojson }}\"}\n",
		"nodes/schema.yml": zOutputSchemaYAML,
		"nodes/z.sh":       zScriptWritingSummaryCountTags,
		"nodes/a.sh":       "echo {{ (output('z').summary | fromjson).x | shell_quote }}\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatalf("prepare error = %v; fromjson of a placeholder must not be decoded", err)
	}
	server.close()
}

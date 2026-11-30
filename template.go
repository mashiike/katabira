package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"text/template"
)

var (
	callPattern = regexp.MustCompile(`\{\{\s*(ref|config)\(\s*'([^']+)'(?:\s*,\s*'([^']*)')?\s*\)(\s*\|\s*shell_quote)?\s*\}\}`)
	strayCall   = regexp.MustCompile(`\{\{\s*(ref|config)\s*\(`)
)

type renderResult struct {
	Text   string
	Refs   []string
	Config map[string]string
}

// render accepts the small dbt-like expression surface used by the prototype,
// then delegates evaluation to Go's text/template engine.
func render(source string, resolve func(string) (string, error)) (renderResult, error) {
	var refs []string
	configs := map[string]string{}
	converted := callPattern.ReplaceAllStringFunc(source, func(raw string) string {
		m := callPattern.FindStringSubmatch(raw)
		if m[1] == "ref" {
			return "{{ ref " + strconv.Quote(m[2]) + m[4] + " }}"
		}
		return "{{ config " + strconv.Quote(m[2]) + " " + strconv.Quote(m[3]) + " }}"
	})
	if strayCall.MatchString(converted) {
		return renderResult{}, fmt.Errorf("unsupported template call; use ref('name') or config('key', 'value')")
	}
	t, err := template.New("node").Option("missingkey=error").Funcs(template.FuncMap{
		"ref": func(id string) (string, error) {
			refs = append(refs, id)
			return resolve(id)
		},
		"config": func(key, value string) string {
			configs[key] = value
			return ""
		},
		"shell_quote": func(value string) string {
			return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
		},
	}).Parse(converted)
	if err != nil {
		return renderResult{}, err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, nil); err != nil {
		return renderResult{}, err
	}
	return renderResult{Text: out.String(), Refs: refs, Config: configs}, nil
}

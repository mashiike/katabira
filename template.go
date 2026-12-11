package katabira

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/nikolalohinski/gonja/v2/builtins"
	"github.com/nikolalohinski/gonja/v2/config"
	"github.com/nikolalohinski/gonja/v2/exec"
	"github.com/nikolalohinski/gonja/v2/loaders"
	"github.com/nikolalohinski/gonja/v2/parser"
)

const templateIdentifier = "/template"

var templateControlStructures = []string{"if", "for", "raw", "set"}

var templateGlobalFunctions = []string{"range", "dict", "namespace", "cycler", "joiner"}

// nodeTemplateVars are the values a SKILL.md or .sh node template sees.
// Execute is false while dependencies are collected and true when the node runs.
// Placeholders is true when Output and Input return placeholders instead of
// real values, as while preparing and at serve startup.
// Ref returns where an upstream result is stored; Output returns its output
// value; Input returns the run's input value.
type nodeTemplateVars struct {
	Kind         string
	Execute      bool
	Placeholders bool
	RunID        string
	Ref          func(id string) (string, error)
	Output       func(id string) (any, error)
	Input        func() (any, error)
	Selected     func(id string) (bool, error)
	GCPSecret    func(name string) (string, error)
}

// renderNodeTemplate renders a node body with env, ref, output, input,
// selected, execute, and run_id. A failed env, ref, output, or input call
// fails the render even when the template swallowed the error, as default and
// list literals do.
func renderNodeTemplate(source string, vars nodeTemplateVars) (string, error) {
	var calls callErrors
	ref := vars.Ref
	if ref == nil {
		ref = func(string) (string, error) { return "", fmt.Errorf("ref is not available") }
	}
	output := vars.Output
	if output == nil {
		output = func(string) (any, error) { return nil, fmt.Errorf("output is not available") }
	}
	input := vars.Input
	if input == nil {
		input = func() (any, error) { return nil, fmt.Errorf("input is not available") }
	}
	selected := vars.Selected
	if selected == nil {
		selected = func(string) (bool, error) { return false, nil }
	}
	data := map[string]any{
		"env":      calls.recordEnv(),
		"ref":      calls.record(ref),
		"output":   calls.recordOutput(output),
		"input":    calls.recordInput(input),
		"selected": calls.recordSelected(selected),
		"execute":  vars.Execute,
		"run_id":   vars.RunID,
	}
	if vars.Kind == "shell" {
		secret := vars.GCPSecret
		if !vars.Execute || vars.Placeholders {
			secret = func(string) (string, error) { return "", nil }
		} else if secret == nil {
			secret = func(string) (string, error) { return "", fmt.Errorf("gcp_secret is not available") }
		}
		data["gcp_secret"] = calls.record(secret)
	}
	return calls.check(renderTemplate(source, data, vars.Placeholders))
}

// endpointResponseTemplateVars are the values an endpoint's response.body
// sees. env and ref are left out so that a response cannot expose secrets or
// where a run is stored.
type endpointResponseTemplateVars struct {
	Placeholders bool
	RunID        string
	Output       func(id string) (any, error)
	Status       func(id string) (string, error)
}

// renderEndpointResponseTemplate renders an endpoint's response.body with
// output, status, and run_id.
func renderEndpointResponseTemplate(source string, vars endpointResponseTemplateVars) (string, error) {
	var calls callErrors
	return calls.check(renderTemplate(source, map[string]any{
		"output": calls.recordOutput(vars.Output),
		"status": calls.record(vars.Status),
		"run_id": vars.RunID,
	}, vars.Placeholders))
}

// renderProfileValue renders a string field in a profile. Only env is available.
func renderProfileValue(value string) (string, error) {
	var calls callErrors
	return calls.check(renderTemplate(value, map[string]any{"env": calls.recordEnv()}, false))
}

type callErrors []error

func (c *callErrors) record(fn func(string) (string, error)) func(string) (string, error) {
	return func(arg string) (string, error) {
		value, err := fn(arg)
		if err != nil {
			*c = append(*c, err)
		}
		return value, err
	}
}

func (c *callErrors) recordOutput(fn func(string) (any, error)) func(string) (any, error) {
	return func(id string) (any, error) {
		value, err := fn(id)
		if err != nil {
			*c = append(*c, err)
		}
		return value, err
	}
}

func (c *callErrors) recordInput(fn func() (any, error)) func() (any, error) {
	return func() (any, error) {
		value, err := fn()
		if err != nil {
			*c = append(*c, err)
		}
		return value, err
	}
}

func (c *callErrors) recordEnv() func(string, ...string) (string, error) {
	return func(name string, fallback ...string) (string, error) {
		value, err := templateEnv(name, fallback...)
		if err != nil {
			*c = append(*c, err)
		}
		return value, err
	}
}

func (c *callErrors) recordSelected(fn func(string) (bool, error)) func(string) (bool, error) {
	return func(id string) (bool, error) {
		selected, err := fn(id)
		if err != nil {
			*c = append(*c, err)
		}
		return selected, err
	}
}

func (c *callErrors) check(rendered string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if len(*c) > 0 {
		return "", errors.Join(*c...)
	}
	return rendered, nil
}

func templateEnv(name string, fallback ...string) (string, error) {
	if value, ok := os.LookupEnv(name); ok {
		return value, nil
	}
	switch len(fallback) {
	case 0:
		return "", fmt.Errorf("environment variable %q is not set", name)
	case 1:
		return fallback[0], nil
	default:
		return "", fmt.Errorf("env takes a name and an optional default")
	}
}

func shellQuoteFilter(_ *exec.Evaluator, in *exec.Value, params *exec.VarArgs) *exec.Value {
	if in.IsError() {
		return in
	}
	if len(params.Args) > 0 || len(params.KwArgs) > 0 {
		return exec.AsValue(fmt.Errorf("shell_quote takes no arguments"))
	}
	return exec.AsValue("'" + strings.ReplaceAll(in.String(), "'", `'\''`) + "'")
}

// fromJSONFilter is the fromjson filter: it decodes a JSON text into its value,
// the reverse of tojson, with numbers as decodeJSONValue gives them.
func fromJSONFilter(_ *exec.Evaluator, in *exec.Value, params *exec.VarArgs) *exec.Value {
	if in.IsError() {
		return in
	}
	if len(params.Args) > 0 || len(params.KwArgs) > 0 {
		return exec.AsValue(fmt.Errorf("fromjson takes no arguments"))
	}
	if !in.IsString() {
		return exec.AsValue(fmt.Errorf("fromjson needs a string, got %s", in.String()))
	}
	value, err := decodeJSONValue([]byte(in.String()))
	if err != nil {
		return exec.AsValue(fmt.Errorf("fromjson: %w", err))
	}
	return exec.AsValue(value)
}

// placeholderFromJSONFilter is fromjson while templates are rendered with
// placeholders: the text it would decode is not known yet, so it gives a value
// that answers every field.
func placeholderFromJSONFilter(_ *exec.Evaluator, in *exec.Value, params *exec.VarArgs) *exec.Value {
	if in.IsError() {
		return in
	}
	if len(params.Args) > 0 || len(params.KwArgs) > 0 {
		return exec.AsValue(fmt.Errorf("fromjson takes no arguments"))
	}
	return exec.AsValue(unknownShapePlaceholder{})
}

// renderTemplate renders source with data. placeholders is true when data
// holds placeholders rather than real values, so that fromjson does not try to
// decode them. A panic inside Gonja, such as an integer modulo by zero, is
// returned as an error instead of ending the process.
func renderTemplate(source string, data map[string]any, placeholders bool) (rendered string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			rendered, err = "", fmt.Errorf("template panicked: %v", recovered)
		}
	}()
	cfg := config.New()
	cfg.StrictUndefined = true
	cfg.KeepTrailingNewline = true
	loader, err := loaders.NewMemoryLoader(map[string]string{templateIdentifier: source})
	if err != nil {
		return "", err
	}
	controls := map[string]parser.ControlStructureParser{}
	for _, name := range templateControlStructures {
		control, ok := builtins.ControlStructures.Get(name)
		if !ok {
			return "", fmt.Errorf("template control structure %q is not available", name)
		}
		controls[name] = control
	}
	globals := map[string]any{}
	for _, name := range templateGlobalFunctions {
		fn, ok := builtins.GlobalFunctions.Get(name)
		if !ok {
			return "", fmt.Errorf("template global %q is not available", name)
		}
		globals[name] = fn
	}
	filters := exec.NewFilterSet(map[string]exec.FilterFunction{}).Update(builtins.Filters)
	if err := filters.Register("shell_quote", shellQuoteFilter); err != nil {
		return "", err
	}
	fromJSON := fromJSONFilter
	if placeholders {
		fromJSON = placeholderFromJSONFilter
	}
	if err := filters.Register("fromjson", fromJSON); err != nil {
		return "", err
	}
	environment := &exec.Environment{
		Context:           exec.NewContext(globals),
		Filters:           filters,
		Tests:             builtins.Tests,
		ControlStructures: exec.NewControlStructureSet(controls),
		Methods:           builtins.Methods,
	}
	tpl, err := exec.NewTemplate(templateIdentifier, cfg, loader, environment)
	if err != nil {
		return "", err
	}
	return tpl.ExecuteToString(exec.NewContext(data))
}

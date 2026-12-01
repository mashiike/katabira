package main

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
)

type templateScope int

const (
	profileTemplate templateScope = iota // env only
	nodeTemplate                         // env, ref, and shell_quote
)

type templatePart struct {
	text       string
	expression string
}

type parsedTemplate struct {
	parts []templatePart
	refs  []string
}

type renderResult struct {
	Text string
	Refs []string
}

// parseTemplate inspects every expression without evaluating it. This finds
// refs even inside conditional expressions that would not run during prepare.
func parseTemplate(source string, scope templateScope) (parsedTemplate, error) {
	var parsed parsedTemplate
	for len(source) > 0 {
		start := strings.Index(source, "{{")
		if start < 0 {
			parsed.parts = append(parsed.parts, templatePart{text: source})
			break
		}
		if start > 0 {
			parsed.parts = append(parsed.parts, templatePart{text: source[:start]})
		}
		end, err := expressionEnd(source[start+2:])
		if err != nil {
			return parsedTemplate{}, err
		}
		code := strings.TrimSpace(source[start+2 : start+2+end])
		if code == "" {
			return parsedTemplate{}, fmt.Errorf("empty template expression")
		}
		tree, err := parser.Parse(code)
		if err != nil {
			return parsedTemplate{}, fmt.Errorf("template expression %q: %w", code, err)
		}
		visitor := &templateVisitor{scope: scope}
		ast.Walk(&tree.Node, visitor)
		if visitor.err != nil {
			return parsedTemplate{}, fmt.Errorf("template expression %q: %w", code, visitor.err)
		}
		if _, err := expr.Compile(code, templateOptions(scope, func(string) (string, error) { return "", nil })...); err != nil {
			return parsedTemplate{}, fmt.Errorf("template expression %q: %w", code, err)
		}
		for _, ref := range visitor.refs {
			if !slices.Contains(parsed.refs, ref) {
				parsed.refs = append(parsed.refs, ref)
			}
		}
		parsed.parts = append(parsed.parts, templatePart{expression: code})
		source = source[start+2+end+2:]
	}
	return parsed, nil
}

// expressionEnd ignores closing delimiters inside quoted string literals.
func expressionEnd(source string) (int, error) {
	var quote byte
	escaped := false
	for i := 0; i+1 < len(source); i++ {
		c := source[i]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			quote = c
			continue
		}
		if c == '}' && source[i+1] == '}' {
			return i, nil
		}
	}
	return 0, fmt.Errorf("unterminated template expression")
}

type templateVisitor struct {
	scope templateScope
	refs  []string
	err   error
}

func (v *templateVisitor) Visit(node *ast.Node) {
	if v.err != nil {
		return
	}
	call, ok := (*node).(*ast.CallNode)
	if !ok {
		return
	}
	callee, ok := call.Callee.(*ast.IdentifierNode)
	if !ok {
		v.err = fmt.Errorf("only template functions may be called")
		return
	}
	switch callee.Value {
	case "env":
		if len(call.Arguments) < 1 || len(call.Arguments) > 2 {
			v.err = fmt.Errorf("env requires a name and optional default")
			return
		}
		for _, arg := range call.Arguments {
			if _, ok := arg.(*ast.StringNode); !ok {
				v.err = fmt.Errorf("env arguments must be string literals")
				return
			}
		}
	case "ref":
		if v.scope != nodeTemplate {
			v.err = fmt.Errorf("ref is not available in profiles")
			return
		}
		if len(call.Arguments) != 1 {
			v.err = fmt.Errorf("ref requires one literal node ID")
			return
		}
		id, ok := call.Arguments[0].(*ast.StringNode)
		if !ok || id.Value == "" {
			v.err = fmt.Errorf("ref requires one literal node ID")
			return
		}
		v.refs = append(v.refs, id.Value)
	case "shell_quote":
		if v.scope != nodeTemplate || len(call.Arguments) != 1 {
			v.err = fmt.Errorf("shell_quote requires one value in a node template")
		}
	default:
		v.err = fmt.Errorf("unsupported template function %q", callee.Value)
	}
}

func templateOptions(scope templateScope, resolve func(string) (string, error)) []expr.Option {
	options := []expr.Option{
		expr.DisableAllBuiltins(),
		expr.Function("env", func(args ...any) (any, error) {
			name := args[0].(string)
			if value, ok := os.LookupEnv(name); ok {
				return value, nil
			}
			if len(args) == 2 {
				return args[1].(string), nil
			}
			return nil, fmt.Errorf("environment variable %q is not set", name)
		}, new(func(string) string), new(func(string, string) string)),
		expr.AsKind(reflect.String),
	}
	if scope == nodeTemplate {
		options = append(options,
			expr.Function("ref", func(args ...any) (any, error) {
				return resolve(args[0].(string))
			}, new(func(string) string)),
			expr.Function("shell_quote", func(args ...any) (any, error) {
				return "'" + strings.ReplaceAll(args[0].(string), "'", "'\\''") + "'", nil
			}, new(func(string) string)),
		)
	}
	return options
}

func renderTemplate(parsed parsedTemplate, scope templateScope, resolve func(string) (string, error)) (string, error) {
	options := templateOptions(scope, resolve)
	var out strings.Builder
	for _, part := range parsed.parts {
		if part.expression == "" {
			out.WriteString(part.text)
			continue
		}
		program, err := expr.Compile(part.expression, options...)
		if err != nil {
			return "", fmt.Errorf("template expression %q: %w", part.expression, err)
		}
		value, err := expr.Run(program, nil)
		if err != nil {
			return "", fmt.Errorf("template expression %q: %w", part.expression, err)
		}
		out.WriteString(value.(string))
	}
	return out.String(), nil
}

// render is used by SKILL.md and .sh nodes.
func render(source string, resolve func(string) (string, error)) (renderResult, error) {
	parsed, err := parseTemplate(source, nodeTemplate)
	if err != nil {
		return renderResult{}, err
	}
	text, err := renderTemplate(parsed, nodeTemplate, resolve)
	if err != nil {
		return renderResult{}, err
	}
	return renderResult{Text: text, Refs: parsed.refs}, nil
}

// renderProfileValue is for string fields in a profile. It cannot resolve refs.
func renderProfileValue(value string) (string, error) {
	parsed, err := parseTemplate(value, profileTemplate)
	if err != nil {
		return "", err
	}
	return renderTemplate(parsed, profileTemplate, nil)
}

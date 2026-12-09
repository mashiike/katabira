package katabira

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nikolalohinski/gonja/v2/exec"
	"gopkg.in/yaml.v3"
)

type nodeSchemaFile struct {
	Nodes []nodeSchema `yaml:"nodes"`
}

type nodeSchema struct {
	Name        string        `yaml:"name"`
	Description string        `yaml:"description"`
	Config      nodeConfig    `yaml:"config"`
	Output      []outputField `yaml:"output"`
}

type outputField struct {
	Name        string `yaml:"name" json:"name"`
	Type        string `yaml:"type" json:"type"`
	Items       string `yaml:"items" json:"items"`
	Description string `yaml:"description" json:"description"`
	Required    *bool  `yaml:"required" json:"required"`
}

var scalarOutputTypes = map[string]bool{"string": true, "number": true, "integer": true, "boolean": true}

// resolveYAMLPath returns dir/stem.yml or dir/stem.yaml, whichever exists.
// When both exist it logs a warning and returns the .yml path. When neither
// exists it returns the .yml path so callers report the usual not-exist error.
func resolveYAMLPath(dir, stem string) (string, error) {
	yml := filepath.Join(dir, stem+".yml")
	yamlPath := filepath.Join(dir, stem+".yaml")
	ymlExists, err := fileExists(yml)
	if err != nil {
		return "", err
	}
	yamlExists, err := fileExists(yamlPath)
	if err != nil {
		return "", err
	}
	switch {
	case ymlExists && yamlExists:
		slog.Warn("both .yml and .yaml exist; using .yml", "used", yml, "ignored", yamlPath)
		return yml, nil
	case yamlExists:
		return yamlPath, nil
	default:
		return yml, nil
	}
}

func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// loadNodeSchemas reads every .yml and .yaml file under nodes/ outside Skill
// directories. It sets each listed node's SchemaConfig from config: and, when
// output: is present, Schema to the JSON Schema built from its fields. It
// runs after loadNodeSources, so a Skill node whose SKILL.md already declared
// an output-schema fence is refused here.
func loadNodeSchemas(project string, nodes map[string]*node) error {
	root := filepath.Join(project, "nodes")
	definedIn := map[string]string{}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			isSkill, err := fileExists(filepath.Join(path, "SKILL.md"))
			if err != nil {
				return err
			}
			if isSkill {
				return filepath.SkipDir
			}
			return nil
		}
		if ext := filepath.Ext(d.Name()); ext != ".yml" && ext != ".yaml" {
			return nil
		}
		rel, err := filepath.Rel(project, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var file nodeSchemaFile
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		if err := decoder.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("%s: %w", rel, err)
		}
		for _, entry := range file.Nodes {
			n := nodes[entry.Name]
			if n == nil {
				return fmt.Errorf("%s: unknown node %q", rel, entry.Name)
			}
			if previous, ok := definedIn[entry.Name]; ok {
				return fmt.Errorf("%s: node %q is already defined in %s", rel, entry.Name, previous)
			}
			definedIn[entry.Name] = rel
			n.SchemaConfig = entry.Config
			if n.Kind == "shell" {
				n.Description = entry.Description
			}
			if len(entry.Output) == 0 {
				continue
			}
			if n.Schema != "" {
				return fmt.Errorf("%s: node %q already declares its output in SKILL.md", rel, entry.Name)
			}
			schema, err := outputJSONSchema(entry.Output)
			if err != nil {
				return fmt.Errorf("%s: node %q: %w", rel, entry.Name, err)
			}
			n.Schema = schema
		}
		return nil
	})
}

// outputJSONSchema builds a JSON Schema for a flat output object. Fields are
// required unless required: false, and no other keys are allowed.
func outputJSONSchema(fields []outputField) (string, error) {
	return fieldJSONSchema(fields, "output")
}

func fieldJSONSchema(fields []outputField, kind string) (string, error) {
	if len(fields) == 0 {
		return "", fmt.Errorf("%s must list at least one field", kind)
	}
	properties := map[string]any{}
	required := []string{}
	for _, field := range fields {
		if field.Name == "" {
			return "", fmt.Errorf("%s field name is required", kind)
		}
		if _, ok := properties[field.Name]; ok {
			return "", fmt.Errorf("duplicate %s field %q", kind, field.Name)
		}
		property := map[string]any{}
		switch {
		case scalarOutputTypes[field.Type]:
			if field.Items != "" {
				return "", fmt.Errorf("%s field %q: items is only for type array", kind, field.Name)
			}
			property["type"] = field.Type
		case field.Type == "array":
			if !scalarOutputTypes[field.Items] {
				return "", fmt.Errorf("%s field %q: items must be string, number, integer, or boolean", kind, field.Name)
			}
			property["type"] = "array"
			property["items"] = map[string]any{"type": field.Items}
		default:
			return "", fmt.Errorf("%s field %q: type must be string, number, integer, boolean, or array", kind, field.Name)
		}
		if field.Description != "" {
			property["description"] = field.Description
		}
		properties[field.Name] = property
		if field.Required == nil || *field.Required {
			required = append(required, field.Name)
		}
	}
	data, err := json.MarshalIndent(map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             required,
		"additionalProperties": false,
	}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// outputSchemaShape is the part of an output JSON Schema that output() needs:
// each field's type and, for arrays, the type of its items.
type outputSchemaShape struct {
	Properties map[string]struct {
		Type  string `json:"type"`
		Items struct {
			Type string `json:"type"`
		} `json:"items"`
	} `json:"properties"`
}

func parseOutputSchemaShape(schema string) (outputSchemaShape, error) {
	var shape outputSchemaShape
	if err := json.Unmarshal([]byte(schema), &shape); err != nil {
		return shape, fmt.Errorf("output schema: %w", err)
	}
	return shape, nil
}

// outputPlaceholder is what output(id) returns while templates are prepared,
// before node id has run. For a node with an output schema it is an object
// with every field, optional ones included, set to the zero value of its type;
// an array holds one zero item so that [0] does not fail. For a node
// without a schema it is unknownShapePlaceholder.
func outputPlaceholder(schema string) (any, error) {
	if schema == "" {
		return unknownShapePlaceholder{}, nil
	}
	shape, err := parseOutputSchemaShape(schema)
	if err != nil {
		return nil, err
	}
	value := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(shape.Properties)) {
		property := shape.Properties[name]
		if property.Type == "array" {
			item, err := zeroOutputValue(property.Items.Type)
			if err != nil {
				return nil, fmt.Errorf("output field %q: %w", name, err)
			}
			value[name] = []any{item}
			continue
		}
		zero, err := zeroOutputValue(property.Type)
		if err != nil {
			return nil, fmt.Errorf("output field %q: %w", name, err)
		}
		value[name] = zero
	}
	return value, nil
}

// unknownShapePlaceholder stands for a value whose shape no schema declares,
// such as output(id) of a node without an output schema or input() without an
// endpoint input schema, while templates are prepared. Reading its fields is
// discouraged but allowed, so it answers every field and item with itself and
// a misspelled field fails only when the node runs.
type unknownShapePlaceholder struct{}

// GetAttribute answers value.name with the placeholder.
func (unknownShapePlaceholder) GetAttribute(string) (*exec.Value, bool) {
	return exec.AsValue(unknownShapePlaceholder{}), true
}

// GetItem answers value[key] with the placeholder.
func (unknownShapePlaceholder) GetItem(any) (*exec.Value, bool) {
	return exec.AsValue(unknownShapePlaceholder{}), true
}

// String renders the placeholder as an empty string.
func (unknownShapePlaceholder) String() string { return "" }

func zeroOutputValue(fieldType string) (any, error) {
	switch fieldType {
	case "string":
		return "", nil
	case "integer":
		return int64(0), nil
	case "number":
		return float64(0), nil
	case "boolean":
		return false, nil
	}
	return nil, fmt.Errorf("unsupported type %q", fieldType)
}

// decodeOutputValue is what output(id) returns once node id has succeeded.
// For a node with an output schema it is an object holding every schema
// field: integer fields are int64 so that templates print 3 rather than 3.0,
// and optional fields missing from the output are nil. For a node without a
// schema it is the JSON value the node wrote as its output, decoded by
// decodeJSONValue.
func decodeOutputValue(schema string, output json.RawMessage) (any, error) {
	if schema == "" {
		value, err := decodeJSONValue(output)
		if err != nil {
			return nil, fmt.Errorf("output: %w", err)
		}
		return value, nil
	}
	shape, err := parseOutputSchemaShape(schema)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return nil, fmt.Errorf("output: %w", err)
	}
	value := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(shape.Properties)) {
		property := shape.Properties[name]
		raw, ok := fields[name]
		if !ok || raw == nil {
			value[name] = nil
			continue
		}
		if property.Type != "array" {
			converted, err := convertOutputValue(property.Type, raw)
			if err != nil {
				return nil, fmt.Errorf("output field %q: %w", name, err)
			}
			value[name] = converted
			continue
		}
		items, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("output field %q: not an array", name)
		}
		converted := make([]any, len(items))
		for i, item := range items {
			if converted[i], err = convertOutputValue(property.Items.Type, item); err != nil {
				return nil, fmt.Errorf("output field %q[%d]: %w", name, i, err)
			}
		}
		value[name] = converted
	}
	return value, nil
}

// decodeJSONValue decodes one JSON value for a template. Integers that fit in
// int64 become int64 so that templates print 3 rather than 3.0; every other
// number stays a json.Number holding its JSON text, so that no digit is lost.
// Objects, arrays, strings, booleans, and null keep their JSON shape, so tojson
// gives the same JSON back.
func decodeJSONValue(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("after the JSON value: %w", err)
		}
		return nil, fmt.Errorf("unexpected data after the JSON value")
	}
	return convertJSONIntegers(value), nil
}

func convertJSONIntegers(value any) any {
	switch value := value.(type) {
	case json.Number:
		if integer, err := value.Int64(); err == nil {
			return integer
		}
	case map[string]any:
		for key, item := range value {
			value[key] = convertJSONIntegers(item)
		}
	case []any:
		for i, item := range value {
			value[i] = convertJSONIntegers(item)
		}
	}
	return value
}

func convertOutputValue(fieldType string, raw any) (any, error) {
	number, isNumber := raw.(json.Number)
	switch {
	case fieldType == "integer" && isNumber:
		if integer, err := number.Int64(); err == nil {
			return integer, nil
		}
		float, err := number.Float64()
		if err != nil || float != math.Trunc(float) || float < math.MinInt64 || float >= math.MaxInt64 {
			return nil, fmt.Errorf("not an integer within the int64 range: %s", number)
		}
		return int64(float), nil
	case fieldType == "number" && isNumber:
		return number.Float64()
	case fieldType == "integer" || fieldType == "number":
		return nil, fmt.Errorf("not a number")
	}
	return raw, nil
}

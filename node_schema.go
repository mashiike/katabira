package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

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
	Name        string `yaml:"name"`
	Type        string `yaml:"type"`
	Items       string `yaml:"items"`
	Description string `yaml:"description"`
	Required    *bool  `yaml:"required"`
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
// output: is present, Schema to the JSON Schema built from its fields.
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

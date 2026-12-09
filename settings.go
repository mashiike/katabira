package katabira

import (
	"bytes"
	"encoding/json"
	"fmt"

	"gopkg.in/yaml.v3"
)

// renderedSettings is a settings section, such as a provider's profiles.yml
// entry or an endpoint's auth in katabira.yml, with every scalar rendered by
// env(). Its owner reads it into its own type with Decode. Scalars keep their
// text as written, so an unquoted 012345 stays 012345.
type renderedSettings struct {
	entry *yaml.Node
}

func newRenderedSettings(entry *yaml.Node) (renderedSettings, error) {
	rendered, err := renderSettingsNode(entry, "")
	if err != nil {
		return renderedSettings{}, err
	}
	return renderedSettings{entry: rendered}, nil
}

// renderSettingsNode returns a copy of node with aliases resolved and every
// string value rendered by env(). Mapping keys are not rendered. keyPath is the
// dotted key path of node, used in errors.
func renderSettingsNode(node *yaml.Node, keyPath string) (*yaml.Node, error) {
	if node.Kind == yaml.AliasNode {
		return renderSettingsNode(node.Alias, keyPath)
	}
	out := *node
	out.Content = nil
	switch node.Kind {
	case yaml.ScalarNode:
		rendered, err := renderProfileValue(node.Value)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", keyPath, err)
		}
		out.Value = rendered
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			child := key.Value
			if keyPath != "" {
				child = keyPath + "." + key.Value
			}
			value, err := renderSettingsNode(node.Content[i+1], child)
			if err != nil {
				return nil, err
			}
			out.Content = append(out.Content, key, value)
		}
	default:
		for i, item := range node.Content {
			rendered, err := renderSettingsNode(item, fmt.Sprintf("%s[%d]", keyPath, i))
			if err != nil {
				return nil, err
			}
			out.Content = append(out.Content, rendered)
		}
	}
	return &out, nil
}

// encodeJSON returns the settings as JSON for a plugin. Scalars keep their
// text: an unquoted scalar becomes a JSON number, boolean, or null only when
// its text is exactly that JSON value, so 1.10 stays 1.10 and 012345 becomes
// the string "012345" rather than an octal number.
func (s renderedSettings) encodeJSON() ([]byte, error) {
	value, err := settingsJSONValue(s.entry)
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func settingsJSONValue(node *yaml.Node) (any, error) {
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return map[string]any{}, nil
		}
		return settingsJSONValue(node.Content[0])
	case yaml.MappingNode:
		object := make(map[string]any, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			value, err := settingsJSONValue(node.Content[i+1])
			if err != nil {
				return nil, err
			}
			object[node.Content[i].Value] = value
		}
		return object, nil
	case yaml.SequenceNode:
		array := make([]any, 0, len(node.Content))
		for _, item := range node.Content {
			value, err := settingsJSONValue(item)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		return array, nil
	case yaml.ScalarNode:
		if node.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return node.Value, nil
		}
		switch node.ShortTag() {
		case "!!null":
			return nil, nil
		case "!!bool", "!!int", "!!float":
			if json.Valid([]byte(node.Value)) {
				return json.RawMessage(node.Value), nil
			}
		}
		return node.Value, nil
	}
	return nil, fmt.Errorf("unsupported YAML node kind %d in settings", node.Kind)
}

// Decode reads the settings into out and rejects keys that out does not have.
func (s renderedSettings) Decode(out any) error {
	data, err := yaml.Marshal(s.entry)
	if err != nil {
		return err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	return decoder.Decode(out)
}

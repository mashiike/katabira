package main

import (
	"bytes"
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

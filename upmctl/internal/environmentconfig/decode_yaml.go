package environmentconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	yaml "gopkg.in/yaml.v3"
)

// Decode accepts one strict EnvironmentConfig document in JSON or YAML. Valid
// JSON is always handled by DecodeJSON so duplicate JSON key detection and
// JSON-specific representation checks remain authoritative. Other input is
// interpreted as YAML and must satisfy DecodeYAML's safe YAML restrictions.
func Decode(contents []byte) (EnvironmentConfig, error) {
	if json.Valid(contents) {
		return DecodeJSON(contents)
	}
	return DecodeYAML(contents)
}

// DecodeYAML strictly decodes one EnvironmentConfig YAML document. It rejects
// YAML features that have no safe, deterministic JSON equivalent (anchors,
// aliases, merge keys, nulls, non-string map keys, duplicate keys, and
// non-JSON scalar types), then sends the resulting JSON data model through
// exactly the same defaults and semantic validation as DecodeJSON.
func DecodeYAML(contents []byte) (EnvironmentConfig, error) {
	jsonContents, err := strictYAMLToJSON(contents)
	if err != nil {
		return EnvironmentConfig{}, fmt.Errorf("decode environment config YAML: %w", err)
	}
	return decodeJSONDocument(jsonContents, "YAML")
}

func strictYAMLToJSON(contents []byte) ([]byte, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(contents))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("YAML document is empty")
		}
		return nil, err
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return nil, errors.New("YAML document must contain exactly one root value")
	}

	var trailing yaml.Node
	if err := decoder.Decode(&trailing); err != nil {
		if !errors.Is(err, io.EOF) {
			return nil, err
		}
	} else {
		return nil, errors.New("multiple YAML documents are not allowed")
	}

	var output bytes.Buffer
	if err := appendYAMLAsJSON(&output, document.Content[0]); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func appendYAMLAsJSON(output *bytes.Buffer, node *yaml.Node) error {
	if node == nil {
		return errors.New("YAML node is missing")
	}
	if node.Anchor != "" {
		return errors.New("YAML anchors are not allowed")
	}
	if node.Kind == yaml.AliasNode || node.Alias != nil {
		return errors.New("YAML aliases are not allowed")
	}

	switch node.Kind {
	case yaml.MappingNode:
		return appendYAMLMappingAsJSON(output, node)
	case yaml.SequenceNode:
		return appendYAMLSequenceAsJSON(output, node)
	case yaml.ScalarNode:
		return appendYAMLScalarAsJSON(output, node)
	default:
		return errors.New("YAML node kind is not supported")
	}
}

func appendYAMLMappingAsJSON(output *bytes.Buffer, node *yaml.Node) error {
	if node.ShortTag() != "!!map" {
		return errors.New("YAML mapping tag is not supported")
	}
	if len(node.Content)%2 != 0 {
		return errors.New("YAML mapping has an incomplete key/value pair")
	}

	seen := make(map[string]struct{}, len(node.Content)/2)
	output.WriteByte('{')
	for index := 0; index < len(node.Content); index += 2 {
		if index > 0 {
			output.WriteByte(',')
		}
		key := node.Content[index]
		if err := validateYAMLMapKey(key, seen); err != nil {
			return err
		}
		encodedKey, err := json.Marshal(key.Value)
		if err != nil {
			return fmt.Errorf("encode YAML mapping key: %w", err)
		}
		output.Write(encodedKey)
		output.WriteByte(':')
		if err := appendYAMLAsJSON(output, node.Content[index+1]); err != nil {
			return err
		}
	}
	output.WriteByte('}')
	return nil
}

func validateYAMLMapKey(key *yaml.Node, seen map[string]struct{}) error {
	if key == nil || key.Anchor != "" || key.Kind == yaml.AliasNode || key.Alias != nil {
		return errors.New("YAML mapping keys must be unanchored strings")
	}
	if key.Value == "<<" {
		return errors.New("YAML merge keys are not allowed")
	}
	if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" {
		return errors.New("YAML mapping keys must be strings")
	}
	if _, exists := seen[key.Value]; exists {
		return errors.New("duplicate YAML mapping key")
	}
	seen[key.Value] = struct{}{}
	return nil
}

func appendYAMLSequenceAsJSON(output *bytes.Buffer, node *yaml.Node) error {
	if node.ShortTag() != "!!seq" {
		return errors.New("YAML sequence tag is not supported")
	}
	output.WriteByte('[')
	for index, child := range node.Content {
		if index > 0 {
			output.WriteByte(',')
		}
		if err := appendYAMLAsJSON(output, child); err != nil {
			return err
		}
	}
	output.WriteByte(']')
	return nil
}

func appendYAMLScalarAsJSON(output *bytes.Buffer, node *yaml.Node) error {
	switch node.ShortTag() {
	case "!!str":
		encoded, err := json.Marshal(node.Value)
		if err != nil {
			return fmt.Errorf("encode YAML string: %w", err)
		}
		output.Write(encoded)
		return nil
	case "!!bool":
		switch {
		case strings.EqualFold(node.Value, "true"):
			output.WriteString("true")
			return nil
		case strings.EqualFold(node.Value, "false"):
			output.WriteString("false")
			return nil
		default:
			return errors.New("YAML boolean scalar is not supported")
		}
	case "!!int":
		var value int
		if err := node.Decode(&value); err != nil {
			return errors.New("YAML integer is outside the supported integer range")
		}
		output.WriteString(strconv.Itoa(value))
		return nil
	case "!!null":
		return errors.New("YAML null values are not allowed")
	default:
		return errors.New("YAML scalar type is not supported")
	}
}

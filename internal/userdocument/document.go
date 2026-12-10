// Package userdocument converts safe human-authored YAML to JSON for existing
// typed validation. It does not decode managed storage or protocol messages.
package userdocument

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// JSON accepts one mapping with JSON-compatible values. YAML literal and folded
// strings retain their decoded content; aliases, explicit tags and ambiguous
// keys are refused before the caller's existing strict field checks.
func JSON(raw []byte) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("user document must use UTF-8")
	}
	// JSON has string escapes and permitted Unicode characters that YAML does
	// not share. Validate JSON directly before considering the YAML syntax.
	if json.Valid(raw) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		value, err := jsonValue(decoder, 0)
		if err != nil {
			return nil, err
		}
		if _, ok := value.(map[string]any); !ok {
			return nil, fmt.Errorf("expected a YAML or JSON object")
		}
		if _, err := decoder.Token(); err != io.EOF {
			return nil, fmt.Errorf("expected exactly one YAML or JSON document")
		}
		return json.Marshal(value)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	var document, extra yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	if decoder.Decode(&extra) != io.EOF {
		return nil, fmt.Errorf("expected exactly one YAML or JSON document")
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("expected a YAML or JSON object")
	}
	value, err := nodeValue(document.Content[0], 0)
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

// jsonValue retains exact numbers and standard JSON string decoding while
// enforcing the same duplicate-key and nesting limits as human YAML.
func jsonValue(decoder *json.Decoder, depth int) (any, error) {
	if depth > 100 {
		return nil, fmt.Errorf("configuration nesting exceeds 100 levels")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delimiter, compound := token.(json.Delim)
	if !compound {
		return token, nil
	}
	switch delimiter {
	case '{':
		value := map[string]any{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, fmt.Errorf("JSON object keys must be strings")
			}
			if _, exists := value[key]; exists {
				return nil, fmt.Errorf("duplicate field %q", key)
			}
			item, err := jsonValue(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			value[key] = item
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return value, nil
	case '[':
		value := []any{}
		for decoder.More() {
			item, err := jsonValue(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			value = append(value, item)
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return value, nil
	default:
		return nil, fmt.Errorf("unexpected JSON delimiter")
	}
}

func nodeValue(node *yaml.Node, depth int) (any, error) {
	if depth > 100 {
		return nil, fmt.Errorf("configuration nesting exceeds 100 levels")
	}
	if node.Anchor != "" || node.Kind == yaml.AliasNode || node.Style&yaml.TaggedStyle != 0 {
		return nil, fmt.Errorf("YAML anchors, aliases and explicit tags are unsupported")
	}
	switch node.Kind {
	case yaml.MappingNode:
		if node.Tag != "!!map" {
			break
		}
		value := map[string]any{}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" || key.Style&yaml.TaggedStyle != 0 {
				return nil, fmt.Errorf("YAML object keys must be untagged strings")
			}
			if _, exists := value[key.Value]; exists {
				return nil, fmt.Errorf("duplicate field %q", key.Value)
			}
			item, err := nodeValue(node.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			value[key.Value] = item
		}
		return value, nil
	case yaml.SequenceNode:
		if node.Tag != "!!seq" {
			break
		}
		value := make([]any, len(node.Content))
		for i, child := range node.Content {
			item, err := nodeValue(child, depth+1)
			if err != nil {
				return nil, err
			}
			value[i] = item
		}
		return value, nil
	case yaml.ScalarNode:
		switch node.Tag {
		case "!!str":
			return node.Value, nil
		case "!!int":
			value, ok := new(big.Int).SetString(strings.ReplaceAll(node.Value, "_", ""), 0)
			if !ok {
				return nil, fmt.Errorf("invalid YAML integer")
			}
			return json.Number(value.String()), nil
		case "!!bool":
			var value bool
			if err := node.Decode(&value); err != nil {
				return nil, err
			}
			return value, nil
		case "!!float":
			// The YAML resolver may classify an overflowing decimal integer as
			// float. Preserve its exact integer value before any float conversion.
			if integer, ok := new(big.Int).SetString(strings.ReplaceAll(node.Value, "_", ""), 10); ok {
				return json.Number(integer.String()), nil
			}
			var value float64
			if err := node.Decode(&value); err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
				return nil, fmt.Errorf("YAML numbers must be finite JSON numbers")
			}
			return value, nil
		case "!!null":
			return nil, nil
		}
	}
	return nil, fmt.Errorf("unsupported YAML value/tag %q", node.Tag)
}

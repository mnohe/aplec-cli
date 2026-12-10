package agentcli

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sync"
	"unicode/utf8"
)

// wireSchema implements only the assertion vocabulary used by the authoritative
// provider contract. Strict decoding fails closed if that vocabulary expands.
type wireSchema struct {
	Type                 json.RawMessage        `json:"type"`
	Properties           map[string]*wireSchema `json:"properties"`
	Required             []string               `json:"required"`
	AdditionalProperties *bool                  `json:"additionalProperties"`
	Items                *wireSchema            `json:"items"`
	Enum                 []any                  `json:"enum"`
	MinLength            *int                   `json:"minLength"`
	Pattern              string                 `json:"pattern"`
	Minimum              *float64               `json:"minimum"`
	MaxItems             *int                   `json:"maxItems"`
}

var outcomeWireContract struct {
	sync.Once
	schema wireSchema
	err    error
}

// decodeFreshOutcome validates the actual provider wire document before Go's
// pointer/slice decoding can collapse absent fields and explicit nulls. Retained
// invocation journals keep their historical encoding and exact replay rules.
func decodeFreshOutcome(data []byte, out *Outcome) error {
	outcomeWireContract.Do(func() {
		outcomeWireContract.err = strict([]byte(outcomeSchema), &outcomeWireContract.schema)
	})
	if outcomeWireContract.err != nil {
		return fmt.Errorf("unsupported provider contract: %w", outcomeWireContract.err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if err := outcomeWireContract.schema.validate(value, "$"); err != nil {
		return err
	}
	return strict(data, out)
}

func (s *wireSchema) validate(value any, path string) error {
	var types []string
	var single string
	if err := json.Unmarshal(s.Type, &single); err == nil {
		types = []string{single}
	} else if err := json.Unmarshal(s.Type, &types); err != nil {
		return fmt.Errorf("invalid contract type at %s", path)
	}
	typeOK := false
	for _, typ := range types {
		switch typ {
		case "null":
			typeOK = typeOK || value == nil
		case "object":
			_, ok := value.(map[string]any)
			typeOK = typeOK || ok
		case "array":
			_, ok := value.([]any)
			typeOK = typeOK || ok
		case "string":
			_, ok := value.(string)
			typeOK = typeOK || ok
		case "boolean":
			_, ok := value.(bool)
			typeOK = typeOK || ok
		case "integer":
			n, ok := value.(float64)
			typeOK = typeOK || ok && math.Trunc(n) == n
		default:
			return fmt.Errorf("unsupported contract type %q", typ)
		}
	}
	if !typeOK {
		return fmt.Errorf("%s has incorrect type", path)
	}
	if len(s.Enum) > 0 {
		found := false
		for _, allowed := range s.Enum {
			found = found || reflect.DeepEqual(value, allowed)
		}
		if !found {
			return fmt.Errorf("%s has unsupported value", path)
		}
	}
	switch v := value.(type) {
	case map[string]any:
		for _, key := range s.Required {
			if _, ok := v[key]; !ok {
				return fmt.Errorf("%s.%s is required", path, key)
			}
		}
		for key, item := range v {
			child, known := s.Properties[key]
			if !known {
				if s.AdditionalProperties != nil && !*s.AdditionalProperties {
					return fmt.Errorf("%s.%s is unknown", path, key)
				}
				continue
			}
			if err := child.validate(item, path+"."+key); err != nil {
				return err
			}
		}
	case []any:
		if s.MaxItems != nil && len(v) > *s.MaxItems {
			return fmt.Errorf("%s has too many items", path)
		}
		if s.Items != nil {
			for i, item := range v {
				if err := s.Items.validate(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case string:
		if s.MinLength != nil && utf8.RuneCountInString(v) < *s.MinLength {
			return fmt.Errorf("%s is too short", path)
		}
		if s.Pattern != "" {
			re, err := regexp.Compile(s.Pattern)
			if err != nil {
				return fmt.Errorf("invalid contract pattern: %w", err)
			}
			if !re.MatchString(v) {
				return fmt.Errorf("%s does not match required pattern", path)
			}
		}
	case float64:
		if s.Minimum != nil && v < *s.Minimum {
			return fmt.Errorf("%s is below minimum", path)
		}
	}
	return nil
}

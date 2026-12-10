package core

// This codec deliberately accepts only deterministic block YAML over the JSON
// value model. No general YAML parser, implicit timestamp or constructor runs.
import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

var yamlKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
var yamlPlain = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_./@+-]*$`)
var yamlInteger = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
var yamlNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

func genericJSON(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("invalid UTF-8 JSON evidence")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	v, err := jsonValue(decoder, 0)
	if err != nil {
		return nil, err
	}
	if _, err = decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing JSON evidence")
	}
	return v, nil
}
func jsonValue(decoder *json.Decoder, depth int) (any, error) {
	if depth > 100 {
		return nil, fmt.Errorf("JSON evidence nesting bound exceeded")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if delimiter, ok := token.(json.Delim); ok {
		switch delimiter {
		case '{':
			mapping := map[string]any{}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, fmt.Errorf("invalid JSON object key")
				}
				if _, exists := mapping[key]; exists {
					return nil, fmt.Errorf("duplicate JSON evidence key %q", key)
				}
				value, err := jsonValue(decoder, depth+1)
				if err != nil {
					return nil, err
				}
				mapping[key] = value
			}
			if close, err := decoder.Token(); err != nil || close != json.Delim('}') {
				return nil, fmt.Errorf("invalid JSON object ending")
			}
			return mapping, nil
		case '[':
			items := []any{}
			for decoder.More() {
				value, err := jsonValue(decoder, depth+1)
				if err != nil {
					return nil, err
				}
				items = append(items, value)
			}
			if close, err := decoder.Token(); err != nil || close != json.Delim(']') {
				return nil, fmt.Errorf("invalid JSON array ending")
			}
			return items, nil
		default:
			return nil, fmt.Errorf("invalid JSON delimiter")
		}
	}
	return token, nil
}
func quotedYAML(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	var quoted strings.Builder
	for _, r := range strings.TrimSuffix(b.String(), "\n") {
		// JSON permits literal C1 characters that YAML rejects or treats as a
		// line break. Escape them without changing the decoded string, in keys
		// as well as values. C0 characters are already escaped by json.Encoder.
		if r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 || r == 0xfffe || r == 0xffff {
			fmt.Fprintf(&quoted, "\\u%04x", r)
		} else {
			quoted.WriteRune(r)
		}
	}
	return quoted.String()
}
func yamlScalar(v any) (string, error) {
	switch value := v.(type) {
	case nil:
		return "null", nil
	case bool:
		if value {
			return "true", nil
		}
		return "false", nil
	case string:
		lower := strings.ToLower(value)
		if yamlPlain.MatchString(value) && lower != "null" && lower != "true" && lower != "false" && lower != ".nan" && lower != ".inf" {
			return value, nil
		}
		return quotedYAML(value), nil
	case json.Number:
		s := value.String()
		if !yamlNumber.MatchString(s) {
			return "", fmt.Errorf("invalid YAML number")
		}
		return s, nil
	case []any:
		if len(value) == 0 {
			return "[]", nil
		}
	case map[string]any:
		if len(value) == 0 {
			return "{}", nil
		}
	}
	return "", fmt.Errorf("unsupported YAML scalar %T", v)
}
func yamlBlock(v any) bool {
	switch value := v.(type) {
	case map[string]any:
		return len(value) > 0
	case []any:
		return len(value) > 0
	}
	return false
}
func emitYAML(v any, indent int) ([]string, error) {
	prefix := strings.Repeat(" ", indent)
	var lines []string
	switch value := v.(type) {
	case map[string]any:
		if len(value) > 0 {
			keys := make([]string, 0, len(value))
			for key := range value {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				rendered := key
				if !yamlKey.MatchString(key) {
					rendered = quotedYAML(key)
				}
				if yamlBlock(value[key]) {
					lines = append(lines, prefix+rendered+":")
					nested, err := emitYAML(value[key], indent+2)
					if err != nil {
						return nil, err
					}
					lines = append(lines, nested...)
				} else {
					scalar, err := yamlScalar(value[key])
					if err != nil {
						return nil, err
					}
					lines = append(lines, prefix+rendered+": "+scalar)
				}
			}
			return lines, nil
		}
	case []any:
		if len(value) > 0 {
			for _, item := range value {
				if yamlBlock(item) {
					lines = append(lines, prefix+"-")
					nested, err := emitYAML(item, indent+2)
					if err != nil {
						return nil, err
					}
					lines = append(lines, nested...)
				} else {
					scalar, err := yamlScalar(item)
					if err != nil {
						return nil, err
					}
					lines = append(lines, prefix+"- "+scalar)
				}
			}
			return lines, nil
		}
	}
	scalar, err := yamlScalar(v)
	return []string{prefix + scalar}, err
}
func marshalYAML(value any) ([]byte, error) {
	v, err := genericJSON(value)
	if err != nil {
		return nil, err
	}
	lines, err := emitYAML(v, 0)
	if err != nil {
		return nil, err
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}
func parseYAMLScalar(s string) (any, error) {
	switch s {
	case "null":
		return nil, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "[]":
		return []any{}, nil
	case "{}":
		return map[string]any{}, nil
	}
	if strings.HasPrefix(s, "\"") {
		var value string
		if err := json.Unmarshal([]byte(s), &value); err != nil {
			return nil, err
		}
		return value, nil
	}
	if yamlNumber.MatchString(s) {
		return json.Number(s), nil
	}
	lower := strings.ToLower(s)
	if yamlPlain.MatchString(s) && lower != "null" && lower != "true" && lower != "false" && lower != ".nan" && lower != ".inf" {
		return s, nil
	}
	return nil, fmt.Errorf("unsupported YAML scalar %q", s)
}
func yamlPair(s string) (string, string, bool) {
	quoted := false
	escaped := false
	for i, b := range []byte(s) {
		if escaped {
			escaped = false
			continue
		}
		if b == '\\' && quoted {
			escaped = true
			continue
		}
		if b == '"' {
			quoted = !quoted
			continue
		}
		if b == ':' && !quoted && (i+1 == len(s) || s[i+1] == ' ') {
			return s[:i], strings.TrimPrefix(s[i+1:], " "), true
		}
	}
	return "", "", false
}
func yamlIndent(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }
func parseYAMLBlock(lines []string, index, indent, depth int) (any, int, error) {
	if depth > 100 || index >= len(lines) || yamlIndent(lines[index]) != indent {
		return nil, index, fmt.Errorf("invalid YAML indentation/depth")
	}
	text := lines[index][indent:]
	if text == "-" || strings.HasPrefix(text, "- ") {
		var items []any
		for index < len(lines) && yamlIndent(lines[index]) == indent {
			text = lines[index][indent:]
			if text != "-" && !strings.HasPrefix(text, "- ") {
				break
			}
			index++
			var item any
			var err error
			if text == "-" {
				item, index, err = parseYAMLBlock(lines, index, indent+2, depth+1)
			} else {
				item, err = parseYAMLScalar(text[2:])
			}
			if err != nil {
				return nil, index, err
			}
			items = append(items, item)
		}
		return items, index, nil
	}
	if _, _, ok := yamlPair(text); ok {
		mapping := map[string]any{}
		for index < len(lines) && yamlIndent(lines[index]) == indent {
			key, value, ok := yamlPair(lines[index][indent:])
			if !ok {
				break
			}
			if strings.HasPrefix(key, "\"") {
				var decoded string
				if err := json.Unmarshal([]byte(key), &decoded); err != nil {
					return nil, index, err
				}
				key = decoded
			} else if !yamlKey.MatchString(key) {
				return nil, index, fmt.Errorf("invalid YAML key")
			}
			if _, exists := mapping[key]; exists {
				return nil, index, fmt.Errorf("duplicate YAML key %q", key)
			}
			index++
			var item any
			var err error
			if value == "" {
				item, index, err = parseYAMLBlock(lines, index, indent+2, depth+1)
			} else {
				item, err = parseYAMLScalar(value)
			}
			if err != nil {
				return nil, index, err
			}
			mapping[key] = item
		}
		return mapping, index, nil
	}
	if indent != 0 {
		return nil, index, fmt.Errorf("nested YAML scalar on own line")
	}
	value, err := parseYAMLScalar(text)
	return value, index + 1, err
}
func unmarshalYAML(raw []byte, out any) error {
	if !utf8.Valid(raw) || bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) || bytes.ContainsAny(raw, "\r\x00\t") || len(raw) == 0 || raw[len(raw)-1] != '\n' {
		return fmt.Errorf("invalid YAML encoding")
	}
	lines := strings.Split(string(raw[:len(raw)-1]), "\n")
	for _, line := range lines {
		if line == "" {
			return fmt.Errorf("blank YAML line")
		}
	}
	value, end, err := parseYAMLBlock(lines, 0, 0, 0)
	if err != nil {
		return err
	}
	if end != len(lines) {
		return fmt.Errorf("unexpected YAML content")
	}
	canonical, err := marshalYAML(value)
	if err != nil || !bytes.Equal(canonical, raw) {
		return fmt.Errorf("noncanonical YAML")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}

// EncodeYAML emits the storage binding's deterministic safe block subset.
func EncodeYAML(value any) ([]byte, error) { return marshalYAML(value) }

// DecodeYAML reads safe human configuration: mapping order, blank/comment-only
// lines and CRLF are allowed; constructors, aliases and duplicate keys are not.
func DecodeYAML(raw []byte, out any) error {
	if !utf8.Valid(raw) || bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) || bytes.ContainsRune(raw, 0) {
		return fmt.Errorf("invalid YAML encoding")
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if strings.ContainsAny(text, "\r\t") {
		return fmt.Errorf("unsupported YAML whitespace")
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		lines = append(lines, line)
	}
	value, end, err := parseYAMLBlock(lines, 0, 0, 0)
	if err != nil {
		return err
	}
	if end != len(lines) {
		return fmt.Errorf("unexpected YAML document content")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}

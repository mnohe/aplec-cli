package userdocument

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUserDocumentSupportsLiteralFoldedAndExactNumbers(t *testing.T) {
	raw := []byte("owner: |\n  Exact line one\n  Exact line two\nscope: >-\n  folded first\n  folded second\nquoted: '001'\nlarge: 184467440737095516161\ncommands:\n  - name: implementer\n    args: ['a b', '${literal}']\n")
	normalised, err := JSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Owner    string      `json:"owner"`
		Scope    string      `json:"scope"`
		Quoted   string      `json:"quoted"`
		Large    json.Number `json:"large"`
		Commands []struct {
			Name string   `json:"name"`
			Args []string `json:"args"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(normalised, &got); err != nil {
		t.Fatal(err)
	}
	if got.Owner != "Exact line one\nExact line two\n" || got.Scope != "folded first folded second" || got.Quoted != "001" || got.Large != "184467440737095516161" || got.Commands[0].Args[0] != "a b" || got.Commands[0].Args[1] != "${literal}" {
		t.Fatal("human YAML changed decoded strings, literal arguments or exact integers")
	}
}

func TestUserDocumentRejectsAmbiguousYAML(t *testing.T) {
	for _, raw := range []string{
		"x: &anchor value\n", "x: *alias\n", "x: !!str value\n", "x: !custom value\n", "x: one\nx: two\n", "1: value\n", "x: .nan\n", "x: .inf\n", "x: one\n---\nx: two\n", "x: {nested: 1, nested: 2}\n", `{"x":1,"x":2}`,
	} {
		t.Run(strings.ReplaceAll(raw, "\n", " "), func(t *testing.T) {
			if _, err := JSON([]byte(raw)); err == nil {
				t.Fatal("accepted an ambiguous or non-JSON-compatible document")
			}
		})
	}
}

func TestUserDocumentRejectsNonUTF8(t *testing.T) {
	for _, raw := range [][]byte{
		{0xff, 0xfe, 'x', 0, ':', 0, ' ', 0, '1', 0, '\n', 0},
		{0xfe, 0xff, 0, 'x', 0, ':', 0, ' ', 0, '1', 0, '\n'},
		{'x', ':', ' ', 0xff},
	} {
		if _, err := JSON(raw); err == nil {
			t.Fatal("accepted non-UTF-8 user configuration")
		}
	}
}

func TestUserDocumentPreservesJSONStringsAndExactNumbers(t *testing.T) {
	raw := []byte("{\"literal\":\"\u007f\u0085\u009b\ufffe\uffff\u2028\u2029\U0001f680\",\"\u009b\":\"literal key\"," + `"escaped":"\ud83d\ude80\/","\ud83d\ude80":"pair key","integer":184467440737095516161,"decimal":0.123456789012345678901234567890,"exponent":1e999}`)
	converted, err := JSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	decode := func(raw []byte) map[string]any {
		t.Helper()
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		var value map[string]any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	want, got := decode(raw), decode(converted)
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("JSON field %s changed: got %#v, want %#v", key, got[key], value)
		}
	}
}

func TestUserDocumentJSONRetainsStructuralValidation(t *testing.T) {
	for _, raw := range []string{
		`{"a":1,"\u0061":2}`, `{"nested":{"a":1,"\u0061":2}}`,
		`[]`, `null`, `"scalar"`, `123`,
		`{"x":` + strings.Repeat(`[`, 101) + `0` + strings.Repeat(`]`, 101) + `}`,
	} {
		if _, err := JSON([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid object structure: %.80s", raw)
		}
	}
	if _, err := JSON([]byte(`{"empty_array":[],"empty_object":{},"null":null,"bool":false}`)); err != nil {
		t.Fatal(err)
	}
}

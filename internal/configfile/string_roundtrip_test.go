package configfile

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"
)

func TestCanonicalYAMLControlStringsRoundTrip(t *testing.T) {
	type configuration struct {
		Owner  string            `json:"owner_instructions"`
		Labels map[string]string `json:"labels"`
	}
	values := []string{"ordinary Unicode: € 😀", "literal \\u009b escape", "first\r\nsecond\n"}
	for r := rune(0); r < 0x20; r++ {
		values = append(values, string(r))
	}
	for r := rune(0x7f); r <= 0x9f; r++ {
		values = append(values, string(r))
	}
	for _, r := range []rune{0x2028, 0x2029, 0xfffe, 0xffff} {
		values = append(values, string(r))
	}
	for _, value := range values {
		t.Run(fmt.Sprintf("%q", value), func(t *testing.T) {
			want := configuration{Owner: "before" + value + "after", Labels: map[string]string{"key" + value: "value" + value}}
			encoded, err := Encode(want)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.HasPrefix(bytes.TrimSpace(encoded), []byte("{")) {
				t.Fatal("canonical output is not YAML")
			}
			var got configuration
			if err := Decode(encoded, &got, true); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("canonical YAML changed a decoded key or value: %v; output %q; got %+v", err, encoded, got)
			}
		})
	}
}

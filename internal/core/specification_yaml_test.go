package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGitSpecificationYAMLBlockStringsPreserveWorkingTokensAndJSONCompatibility(t *testing.T) {
	store := gitSpecificationStore(t)
	directory := filepath.Join(store.path, "specs")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "feature.adoc"), []byte("= Feature\nActual scoped requirements.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	declaration := []byte("id: demo:feature\ntitle: >-\n  Feature with\n  a wrapped title\nentry_point: specs/feature.adoc\nrequirements:\n  - id: UC-001\n    title: |-\n      Literal first line\n      Literal second line\n    path: specs/feature.adoc\n    variants: [nominal]\n")
	path := filepath.Join(directory, "feature.aplec.yaml")
	if err := os.WriteFile(path, declaration, 0600); err != nil {
		t.Fatal(err)
	}
	first, token, err := ReadWorkingSpecifications(store.path)
	if err != nil || len(first) != 1 || first["demo:feature"].Title != "Feature with a wrapped title" || first["demo:feature"].Requirements[0].Title != "Literal first line\nLiteral second line" {
		t.Fatalf("authored YAML specification did not validate: %v", err)
	}
	_, repeatedToken, err := ReadWorkingSpecifications(store.path)
	if err != nil || token == "" || token != repeatedToken {
		t.Fatal("read-only YAML validation changed its working-content token")
	}
	changed := strings.Replace(string(declaration), "a wrapped title", "an amended title", 1)
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	_, changedToken, err := ReadWorkingSpecifications(store.path)
	if err != nil || changedToken == token {
		t.Fatal("authoring changes did not invalidate the original content token")
	}
	decoded, err := decodeSpecDeclaration(declaration)
	if err != nil {
		t.Fatal(err)
	}
	legacy, _ := json.Marshal(decoded)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "feature.aplec.json"), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	compatible, _, err := ReadWorkingSpecifications(store.path)
	if err != nil || !reflect.DeepEqual(first, compatible) {
		t.Fatalf("legacy JSON declarations no longer have the same decoded meaning: %v", err)
	}
}

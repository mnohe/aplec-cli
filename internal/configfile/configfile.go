// Package configfile binds human-authored YAML configuration and machine JSON.
package configfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/userdocument"
)

// MaxBytes bounds human configuration and request decoding.
const MaxBytes = 8 << 20

// Decode accepts one JSON-compatible human YAML or machine JSON document.
// Strict decoding rejects unknown fields in either representation.
func Decode(raw []byte, target any, strict bool) error {
	return DecodeWithLimit(raw, target, strict, MaxBytes)
}

// DecodeWithLimit retains a caller's existing document bound, including the
// larger reviewed-import request limit. The caller also bounds file reads.
func DecodeWithLimit(raw []byte, target any, strict bool, limit int) error {
	if limit <= 0 || len(raw) > limit {
		return fmt.Errorf("configuration exceeds its %d MiB bound", limit/(1024*1024))
	}
	var err error
	raw, err = userdocument.JSON(raw)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if strict {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("configuration must contain exactly one document")
	}
	return nil
}

// Encode writes canonical YAML without changing strings or argument boundaries.
func Encode(value any) ([]byte, error) { return core.EncodeYAML(value) }

// Read reads a bounded regular configuration file.
func Read(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxBytes {
		return nil, fmt.Errorf("configuration must be a regular file no larger than 8 MiB")
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil || len(raw) > MaxBytes {
		return nil, fmt.Errorf("cannot read bounded configuration")
	}
	return raw, nil
}

// Create atomically publishes a private new configuration without replacing it.
func Create(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".aplec-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = f.Chmod(0600)
	if err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		// Linking the fully written sibling is an atomic, exclusive publication.
		// Existing YAML and backups are never replaced, including during races.
		err = os.Link(f.Name(), path)
	}
	return err
}

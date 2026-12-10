package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"github.com/mnohe/aplec/internal/storepaths"
	"github.com/mnohe/aplec/internal/telemetry"
	"io"
	"os"
	"path/filepath"
)

func daemonDir() (string, error) {
	dir, err := storepaths.DaemonDir()
	if err != nil {
		return "", err
	}
	return dir, os.MkdirAll(dir, 0700)
}

type registration = telemetry.Store

func registrations(dir string) ([]registration, error) {
	items, err := storepaths.Registrations(dir)
	if err != nil {
		return nil, err
	}
	result := make([]registration, 0, len(items))
	for _, r := range items {
		result = append(result, registration{Product: r.Product, Store: r.Store, Path: r.Path})
	}
	return result, nil
}
func registeredPaths(dir string) ([]string, error) {
	return storepaths.RegisteredPaths(dir)
}
func productCommand(words []string, out io.Writer) error {
	if len(words) != 2 || words[0] != "add" {
		return errors.New("use product add REPO")
	}
	p, e := filepath.Abs(words[1])
	if e != nil {
		return e
	}
	s, e := core.ReadSnapshot(p)
	if e != nil {
		return e
	}
	if !core.ValidProductID(s.ProductID) {
		return errors.New("register a datastore with a declared product ID")
	}
	dir, e := daemonDir()
	if e != nil {
		return e
	}
	lock, e := runner.LockDaemon(filepath.Join(dir, "registration.lock"))
	if e != nil {
		return e
	}
	defer lock.Close()
	items, e := registrations(dir)
	if e != nil {
		return e
	}
	for _, r := range items {
		if r.Product == s.ProductID {
			a, e1 := os.Stat(p)
			b, e2 := os.Stat(r.Path)
			if e1 == nil && e2 == nil && os.SameFile(a, b) && s.StoreID == r.Store {
				return encode(out, r)
			}
			return fmt.Errorf("product %s is already registered at %s", r.Product, r.Path)
		}
	}
	r := registration{Product: s.ProductID, Store: s.StoreID, Path: p}
	f, e := os.CreateTemp(dir, "registration-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(r)
	if e = errors.Join(e, f.Close()); e != nil {
		return e
	}
	if e = os.Rename(f.Name(), filepath.Join(dir, "product-"+s.ProductID+".json")); e != nil {
		return e
	}
	return encode(out, r)
}
func daemonCommand(words []string, o options, in io.Reader, out io.Writer) error {
	if len(words) != 1 {
		return fmt.Errorf("use daemon start|stop|restart|status|log --config FILE")
	}
	switch words[0] {
	case "start", "stop", "restart", "status", "log", "serve":
		return managedDaemonCommand(words, o, in, out)
	default:
		return fmt.Errorf("unknown daemon operation %q", words[0])
	}
}

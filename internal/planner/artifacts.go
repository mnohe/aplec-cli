package planner

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func resolvedPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := existingPath(path)
	if err == nil {
		return resolved, nil
	}
	parent := filepath.Dir(path)
	if !os.IsNotExist(err) || parent == path {
		return "", err
	}
	if _, statErr := os.Lstat(path); statErr == nil {
		return "", fmt.Errorf("report path contains a broken symbolic link: %s", path)
	}
	resolved, err = resolvedPath(parent)
	return filepath.Join(resolved, filepath.Base(path)), err
}

func safeOutput(output string, stores []string) error {
	destination, err := resolvedPath(output)
	if err != nil {
		return fmt.Errorf("resolve report output %s: %w", output, err)
	}
	for _, store := range stores {
		root, err := resolvedPath(store)
		if err != nil {
			return fmt.Errorf("resolve datastore %s: %w", store, err)
		}
		runtimeDir, err := resolvedPath(root + ".runtime")
		if err != nil {
			return fmt.Errorf("resolve datastore runtime %s: %w", root, err)
		}
		for _, path := range []string{root, runtimeDir} {
			rel, err := filepath.Rel(path, destination)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("report output must be outside the datastore and its runtime directory")
			}
		}
	}
	return nil
}

func writeArtifacts(dir string, full Schedule, report Report, baseURL string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	artifacts := []struct {
		name   string
		render func(io.Writer) error
	}{
		{"schedule.json", func(w io.Writer) error { return writeJSON(w, full) }},
		{"report.json", func(w io.Writer) error { return writeJSON(w, report) }},
		{"diagnostics.json", func(w io.Writer) error { return writeJSON(w, full.Diagnostics) }},
		{"schedule.csv", func(w io.Writer) error { return writeCSV(w, report.Tasks) }},
		{"board.html", func(w io.Writer) error { return writeHTML(w, report, baseURL, false) }},
		{"gantt.html", func(w io.Writer) error { return writeHTML(w, report, baseURL, true) }},
	}
	temps := make([]string, 0, len(artifacts))
	defer func() {
		for _, path := range temps {
			_ = os.Remove(path)
		}
	}()
	for _, artifact := range artifacts {
		f, err := os.CreateTemp(dir, ".aplec-forecast-")
		if err != nil {
			return err
		}
		temps = append(temps, f.Name())
		renderErr := artifact.render(f)
		closeErr := f.Close()
		if renderErr != nil {
			return fmt.Errorf("render %s: %w", artifact.name, renderErr)
		}
		if closeErr != nil {
			return closeErr
		}
	}
	for i, artifact := range artifacts {
		if err := os.Rename(temps[i], filepath.Join(dir, artifact.name)); err != nil {
			return fmt.Errorf("publish %s: %w", artifact.name, err)
		}
	}
	return nil
}

func formatDate(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func writeCSV(w io.Writer, tasks []Row) error {
	c := csv.NewWriter(w)
	if err := c.Write([]string{"product", "project", "task", "title", "state", "priority", "kind", "start", "end", "finish_forecast"}); err != nil {
		return err
	}
	for _, t := range tasks {
		if err := c.Write([]string{
			csvText(t.Product), csvText(t.Project), csvText(t.ID), csvText(t.Title), csvText(t.State),
			fmt.Sprint(t.Priority), t.Kind, formatDate(t.Start), formatDate(t.End), fmt.Sprint(t.FinishForecast),
		}); err != nil {
			return err
		}
	}
	c.Flush()
	return c.Error()
}

func csvText(value string) string {
	if v := strings.TrimSpace(value); len(v) > 0 && strings.ContainsRune("=+-@", rune(v[0])) {
		// Spreadsheet clients can interpret native task titles as formulas.
		return "'" + value
	}
	return value
}

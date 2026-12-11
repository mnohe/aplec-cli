package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// validationRegistry locates records without decoding unrelated task files.
// Cross-record integrity is checked only by ValidateStoreFiles.
type validationRegistry struct {
	Format        string `json:"format"`
	FormatVersion int    `json:"format_version"`
	Revision      int64  `json:"revision"`
	SchemaVersion int    `json:"schema_version"`
	ProductID     string `json:"product_id"`
	StoreID       string `json:"store_id"`
}

// StoreIdentity is the stable identity declared by a datastore. Reading it does
// not validate unrelated task authoring or use Git commits as identifiers.
type StoreIdentity struct {
	StoreID   string `json:"store_id"`
	ProductID string `json:"product_id,omitempty"`
}

// ReadStoreIdentity checks the dedicated store and its declaration without
// decoding task records. Commands apply their own record or whole-store checks.
func ReadStoreIdentity(path string) (StoreIdentity, error) {
	root, err := dedicatedRoot(context.Background(), path)
	if err != nil {
		return StoreIdentity{}, err
	}
	registry, _, err := readValidationRegistry(root)
	if err != nil {
		return StoreIdentity{}, err
	}
	if !validID(registry.StoreID) || registry.ProductID != "" && !ValidProductID(registry.ProductID) {
		return StoreIdentity{}, fmt.Errorf("invalid datastore identity")
	}
	return StoreIdentity{StoreID: registry.StoreID, ProductID: registry.ProductID}, nil
}

func readValidationFile(root, relative string) ([]byte, error) {
	if !safeGitPath(relative) {
		return nil, fmt.Errorf("unsafe record path %q", relative)
	}
	path := root
	for _, part := range strings.Split(relative, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		// Windows junctions can be irregular reparse points rather than
		// symlinks. Neither is an ordinary canonical record component.
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return nil, fmt.Errorf("record path must not contain links: %s", relative)
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxCanonicalFileBytes {
		return nil, fmt.Errorf("record must be a bounded regular file: %s", relative)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxCanonicalFileBytes+1))
	if err == nil && len(data) > maxCanonicalFileBytes {
		return nil, fmt.Errorf("record size bound exceeded: %s", relative)
	}
	return data, err
}

func readValidationRegistry(root string) (validationRegistry, []byte, error) {
	data, err := readValidationFile(root, markerPath)
	if err != nil {
		return validationRegistry{}, nil, err
	}
	registry, err := decodeStoreMetadata(data)
	return registry, data, err
}

func decodeStoreMetadata(data []byte) (validationRegistry, error) {
	var registry validationRegistry
	var fields map[string]any
	if err := unmarshalYAML(data, &fields); err != nil {
		return registry, err
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return registry, err
	}
	if err := json.Unmarshal(raw, &registry); err != nil {
		return registry, err
	}
	if registry.Format != CanonicalFormat || registry.FormatVersion != CanonicalFormatVersion || !supportedSchema(registry.SchemaVersion) {
		return registry, fmt.Errorf("unsupported datastore format or schema")
	}
	return registry, nil
}

// ValidateTaskFile validates the selected editable record, not its neighbours,
// project documents, receipts or dependency graph. A planning task may be
// incomplete. Reference existence and cycles belong to store validation.
func ValidateTaskFile(root, id string) (Task, error) {
	registry, _, err := readValidationRegistry(root)
	if err != nil {
		return Task{}, err
	}
	path := taskRecordPath(Task{ID: id})
	if _, err := readValidationFile(root, path); os.IsNotExist(err) && registry.ProductID != "" {
		id = registry.ProductID + "-" + id
		path = taskRecordPath(Task{ID: id})
	}
	data, err := readValidationFile(root, path)
	if err != nil {
		return Task{}, err
	}
	var task Task
	if err := decodeDocument(data, "task", id, &task); err != nil {
		return Task{}, err
	}
	if taskRecordPath(task) != path || !validID(task.ID) || strings.TrimSpace(task.Title) == "" {
		return Task{}, fmt.Errorf("invalid task identity, title or record path")
	}
	identity := Snapshot{ProductID: registry.ProductID}
	if !validIDProfile(task.IDProfile) || task.IDProfile == "native-v1" && !NativeTaskID(task.ID, identity.ProductID) {
		return Task{}, fmt.Errorf("invalid task ID profile for %s", task.ID)
	}
	if task.VerificationFailures < 0 {
		return Task{}, fmt.Errorf("task %s has a negative verification failure count", task.ID)
	}
	if !ValidComponent(task.Component) || !validGrouping(task.Project) {
		return Task{}, fmt.Errorf("invalid component or grouping for %s", task.ID)
	}
	if err := validateWorkflowTask(task); err != nil {
		return Task{}, err
	}
	if task.State != "" && !slices.Contains([]string{"planning", "ready", "ongoing", "waiting", "paused", "done", "cancelled"}, task.State) {
		return Task{}, fmt.Errorf("invalid task state for %s", task.ID)
	}
	if err := validateTaskResources(task); err != nil {
		return Task{}, err
	}
	if err := validateRoleSessions(task.RoleSessions); err != nil {
		return Task{}, err
	}
	if err := validatePlanningAuthoring(task.Planning); err != nil {
		return Task{}, err
	}
	if err := validateActionTask(task); err != nil {
		return Task{}, err
	}
	seen := map[string]bool{}
	for _, dependency := range task.Dependencies {
		if !validID(dependency) || dependency == task.ID || seen[dependency] {
			return Task{}, fmt.Errorf("invalid or duplicate dependency %q", dependency)
		}
		seen[dependency] = true
	}
	return task, nil
}

// ValidateStoreFiles audits the current editable records together, including
// graph, queue, history and receipt consistency. It never writes or commits.
func ValidateStoreFiles(path string) (Snapshot, error) {
	root, err := dedicatedRoot(context.Background(), path)
	if err != nil {
		return Snapshot{}, err
	}
	_, marker, err := readValidationRegistry(root)
	if err != nil {
		return Snapshot{}, err
	}
	commit, err := gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef+"^{commit}")
	if err != nil {
		return Snapshot{}, err
	}
	files, err := readTree(context.Background(), root, commit)
	if err != nil {
		return Snapshot{}, err
	}
	files[markerPath] = canonicalFile{Mode: "100644", Data: marker}
	var paths []string
	for name := range files {
		if managedRecordPath(name) {
			delete(files, name)
		}
	}
	for _, dir := range []string{"tasks", "receipts", "histories", "assessments", "dispositions", "remediation_plans", "reconciliations", "migrations"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, walkErr error) error {
			if os.IsNotExist(walkErr) && path == filepath.Join(root, dir) {
				return nil
			}
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return fmt.Errorf("managed record path contains link: %s", path)
			}
			if entry.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			paths = append(paths, filepath.ToSlash(relative))
			return nil
		})
		if err != nil {
			return Snapshot{}, err
		}
	}
	slices.Sort(paths)
	for _, relative := range paths {
		data, err := readValidationFile(root, relative)
		if err != nil {
			return Snapshot{}, err
		}
		files[relative] = canonicalFile{Mode: "100644", Data: data}
	}
	authored, err := readWorkingSpecFiles(root)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot, _, err := decodeFiles(files, func(s *Snapshot) error {
		if err := (authorityReader{}).hydrateSpecifications(context.Background(), root, commit, files, s); err != nil {
			return err
		}
		return evaluateSpecFiles(s, authored)
	})
	return snapshot, err
}

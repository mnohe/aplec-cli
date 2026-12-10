package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Collection directories are reserved for managed records. Their filenames are
// derived from identity, so metadata never needs a growing path registry.
var recordCollections = map[string]string{
	"assessments": "assessments", "finding_dispositions": "dispositions",
	"remediation_plans": "remediation_plans", "reconciliations": "reconciliations",
}

func receiptRecordPath(id string) string {
	return fmt.Sprintf("receipts/%x.yaml", sha256.Sum256([]byte(id)))
}

// reserveReceiptIDs reads only identities actually retained as issued records.
// Dependency references may name future work and are not reservation evidence.
func reserveReceiptIDs(s *Snapshot, receipts []receipt) error {
	if s.IssuedTaskIDs == nil {
		s.IssuedTaskIDs = map[string]bool{}
	}
	add := func(id string) {
		if id != "" {
			s.IssuedTaskIDs[id] = true
		}
	}
	for _, r := range receipts {
		var result Result
		if err := json.Unmarshal(r.Result, &result); err != nil {
			return fmt.Errorf("receipt %s: %w", r.ID, err)
		}
		if result.Task != nil {
			add(result.Task.ID)
		}
		for _, task := range result.RelatedTasks {
			add(task.ID)
		}
		for _, task := range result.ImportedSubmissionBaselines {
			add(task.ID)
		}
		if result.RemediationPlan != nil {
			for _, task := range result.RemediationPlan.Tasks {
				add(task.ID)
			}
		}
		if result.Reconciliation != nil {
			for _, work := range result.Reconciliation.Packages {
				add(work.TaskID)
			}
		}
		if result.IDMigration != nil {
			for old, id := range result.IDMigration.Tasks {
				add(old)
				add(id)
			}
		}
	}
	return nil
}
func taskHistoryPath(id string) string { return "histories/tasks/" + filePart(id) + ".yaml" }
func taskIDFromRecordPath(p string) (string, error) {
	if !strings.HasPrefix(p, "tasks/") || !strings.HasSuffix(p, ".adoc") {
		return "", fmt.Errorf("invalid task record path %q", p)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(p, "tasks/"), ".adoc")
	if strings.HasPrefix(id, "legacy-") {
		raw, err := hex.DecodeString(strings.TrimPrefix(id, "legacy-"))
		if err != nil {
			return "", err
		}
		id = string(raw)
	}
	if !validID(id) || taskRecordPath(Task{ID: id}) != p {
		return "", fmt.Errorf("invalid deterministic task path %q", p)
	}
	return id, nil
}
func managedRecordPath(p string) bool {
	p = strings.ToLower(p)
	for _, prefix := range []string{"tasks/", "receipts/", "histories/", "assessments/", "dispositions/", "remediation_plans/", "reconciliations/", "migrations/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// readRecordLayout discovers records by their deterministic paths. It checks
// layout integrity independently of domain validation and specification loading.
func readRecordLayout(files map[string]canonicalFile) (Snapshot, []receipt, error) {
	var zero Snapshot
	fail := func(err error) (Snapshot, []receipt, error) { return zero, nil, err }
	if err := validateFileMap(files); err != nil {
		return fail(err)
	}
	marker, ok := files[markerPath]
	if !ok {
		return fail(fmt.Errorf("missing canonical store.yaml declaration"))
	}
	var meta map[string]any
	if err := unmarshalYAML(marker.Data, &meta); err != nil {
		return fail(err)
	}
	if meta["format"] != CanonicalFormat || fmt.Sprint(meta["format_version"]) != fmt.Sprint(CanonicalFormatVersion) {
		return fail(fmt.Errorf("unsupported canonical format declaration"))
	}
	if _, exists := files["history.yaml"]; exists {
		return fail(fmt.Errorf("history.yaml is not a managed history path"))
	}
	for _, key := range []string{"tasks", "receipts", "issued_task_ids", "id_migrations", "history", "assessments", "finding_dispositions", "remediation_plans", "reconciliations"} {
		if _, ok := meta[key]; ok {
			return fail(fmt.Errorf("inline %s is forbidden", key))
		}
	}
	delete(meta, "format")
	delete(meta, "format_version")
	meta["issued_task_ids"] = meta["additional_task_reservations"]
	delete(meta, "additional_task_reservations")
	raw, err := json.Marshal(meta)
	if err != nil {
		return fail(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var s Snapshot
	if err := decoder.Decode(&s); err != nil {
		return fail(err)
	}
	s.FormatVersion = CanonicalFormatVersion
	s.Tasks = map[string]Task{}
	histories := map[string][]Event{}
	collections := map[string]map[string]any{}
	for field := range recordCollections {
		collections[field] = map[string]any{}
	}
	var receipts []receipt
	for p, file := range files {
		if !managedRecordPath(p) {
			continue
		}
		if file.Mode != "100644" {
			return fail(fmt.Errorf("managed record must be regular: %s", p))
		}
		switch {
		case strings.HasPrefix(p, "tasks/"):
			id, err := taskIDFromRecordPath(p)
			if err != nil {
				return fail(err)
			}
			var task Task
			if err := decodeDocument(file.Data, "task", id, &task); err != nil {
				return fail(err)
			}
			s.Tasks[id] = task
		case strings.HasPrefix(p, "receipts/"):
			var document receiptDocument
			if err := DecodeYAML(file.Data, &document); err != nil {
				return fail(err)
			}
			if p != receiptRecordPath(document.ID) {
				return fail(fmt.Errorf("receipt path identity mismatch: %s", p))
			}
			receipts = append(receipts, receipt{ID: document.ID, Digest: document.Digest, Result: json.RawMessage(document.ResultJSON)})
		case p == "histories/store/events.yaml":
			if err := unmarshalYAML(file.Data, &s.History); err != nil {
				return fail(err)
			}
			if s.History == nil {
				return fail(fmt.Errorf("store history must be an explicit sequence"))
			}
		case strings.HasPrefix(p, "histories/tasks/"):
			taskPath := "tasks/" + strings.TrimSuffix(strings.TrimPrefix(p, "histories/tasks/"), ".yaml") + ".adoc"
			id, err := taskIDFromRecordPath(taskPath)
			if err != nil || p != taskHistoryPath(id) {
				return fail(fmt.Errorf("invalid task history path %s", p))
			}
			var events []Event
			if err := unmarshalYAML(file.Data, &events); err != nil {
				return fail(err)
			}
			if events == nil {
				return fail(fmt.Errorf("task history must be an explicit sequence"))
			}
			histories[id] = events
		case strings.HasPrefix(p, "migrations/"):
			var m IDMigration
			if err := unmarshalYAML(file.Data, &m); err != nil {
				return fail(err)
			}
			if p != "migrations/"+filePart(m.OperationID)+".yaml" {
				return fail(fmt.Errorf("migration path mismatch"))
			}
			s.IDMigrations = append(s.IDMigrations, m)
		default:
			found := false
			for field, dir := range recordCollections {
				if !strings.HasPrefix(p, dir+"/") {
					continue
				}
				var value map[string]any
				if err := unmarshalYAML(file.Data, &value); err != nil {
					return fail(err)
				}
				identity := "id"
				if field == "reconciliations" {
					identity = "operation_id"
				}
				id, ok := value[identity].(string)
				if !ok || id == "" || p != dir+"/"+filePart(id)+".yaml" {
					return fail(fmt.Errorf("record path identity mismatch: %s", p))
				}
				collections[field][id] = value
				found = true
			}
			if !found {
				return fail(fmt.Errorf("unknown managed record path %s", p))
			}
		}
	}
	if _, ok := files["histories/store/events.yaml"]; !ok {
		return fail(fmt.Errorf("missing store history"))
	}
	for id, task := range s.Tasks {
		events, ok := histories[id]
		if !ok {
			return fail(fmt.Errorf("missing task history %s", id))
		}
		task.History = events
		s.Tasks[id] = task
		delete(histories, id)
	}
	if len(histories) != 0 {
		return fail(fmt.Errorf("orphan task history"))
	}
	raw, err = json.Marshal(collections)
	if err != nil {
		return fail(err)
	}
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return fail(err)
	}
	sort.Slice(s.IDMigrations, func(i, j int) bool { return s.IDMigrations[i].Revision < s.IDMigrations[j].Revision })
	sort.Slice(receipts, func(i, j int) bool { return receipts[i].ID < receipts[j].ID })
	return s, receipts, nil
}

func decodeFiles(files map[string]canonicalFile, loadSpecs ...func(*Snapshot) error) (Snapshot, []receipt, error) {
	var zero Snapshot
	s, receipts, err := readRecordLayout(files)
	if err != nil {
		return zero, nil, err
	}
	reconstructed := s
	reconstructed.IssuedTaskIDs = nil
	reserveIDs(&reconstructed)
	if err := reserveReceiptIDs(&reconstructed, receipts); err != nil {
		return zero, nil, err
	}
	for id := range s.IssuedTaskIDs {
		if reconstructed.IssuedTaskIDs[id] {
			return zero, nil, fmt.Errorf("additional task reservation %s is reconstructable from durable records", id)
		}
	}
	if len(loadSpecs) > 0 {
		if err := loadSpecs[0](&s); err != nil {
			return zero, nil, err
		}
	} else {
		documents, err := documentsFromSpecFiles(specificationFiles(files), "working")
		if err != nil {
			return zero, nil, err
		}
		s.Specifications = map[string]Specification{}
		for id, doc := range documents {
			s.Specifications[id] = Specification{ID: id, Current: "working", Revisions: map[string]SpecRevision{"working": doc}}
		}
	}
	reserveIDs(&s)
	prepareWorkflowTasks(&s)
	if err := ValidateSnapshot(s); err != nil {
		return zero, nil, err
	}
	if err := validateReceipts(s, receipts); err != nil {
		return zero, nil, err
	}
	if err := reserveReceiptIDs(&s, receipts); err != nil {
		return zero, nil, err
	}
	if err := validateIDLedger(s); err != nil {
		return zero, nil, err
	}
	return s, receipts, nil
}

func renderFiles(s Snapshot, receipts []receipt, old map[string]canonicalFile) (map[string]canonicalFile, error) {
	if _, ok := old[markerPath]; ok {
		if _, _, err := readRecordLayout(old); err != nil {
			return nil, err
		}
	}
	files := map[string]canonicalFile{}
	for p, file := range old {
		if !managedRecordPath(p) {
			files[p] = file
		}
	}
	if err := installTrackingBundle(files, false); err != nil {
		return nil, err
	}
	write := func(p string, value any) error {
		raw, err := marshalYAML(value)
		if err == nil {
			files[p] = canonicalFile{"100644", raw}
		}
		return err
	}
	stateAny, err := genericJSON(s)
	if err != nil {
		return nil, err
	}
	meta := stateAny.(map[string]any)
	for field, dir := range recordCollections {
		values, _ := meta[field].(map[string]any)
		for id, value := range values {
			if err := write(dir+"/"+filePart(id)+".yaml", value); err != nil {
				return nil, err
			}
		}
		delete(meta, field)
	}
	for _, m := range s.IDMigrations {
		if err := write("migrations/"+filePart(m.OperationID)+".yaml", m); err != nil {
			return nil, err
		}
	}
	for _, key := range []string{"projects", "tasks", "history", "id_migrations", "issued_task_ids"} {
		delete(meta, key)
	}
	reconstructable := s
	reconstructable.IssuedTaskIDs = nil
	reserveIDs(&reconstructable)
	if err := reserveReceiptIDs(&reconstructable, receipts); err != nil {
		return nil, err
	}
	additional := map[string]bool{}
	for id, issued := range s.IssuedTaskIDs {
		if issued && !reconstructable.IssuedTaskIDs[id] {
			additional[id] = true
		}
	}
	if len(additional) > 0 {
		meta["additional_task_reservations"] = additional
	}
	meta["format"] = CanonicalFormat
	meta["format_version"] = CanonicalFormatVersion
	if err := write(markerPath, meta); err != nil {
		return nil, err
	}
	events := s.History
	if events == nil {
		events = []Event{}
	}
	if err := write("histories/store/events.yaml", events); err != nil {
		return nil, err
	}
	for id, t := range s.Tasks {
		previous := old[taskRecordPath(t)].Data
		if len(previous) == 0 {
			for _, m := range s.IDMigrations {
				for oldID, target := range m.Tasks {
					if target == t.ID {
						previous = old[taskRecordPath(Task{ID: oldID})].Data
					}
				}
			}
		}
		document, err := genericJSON(t)
		if err != nil {
			return nil, err
		}
		fields := document.(map[string]any)
		delete(fields, "state")
		delete(fields, "wait_gate")
		raw, err := renderDocument(document, "task", t.ID, t.Title, previous)
		if err != nil {
			return nil, err
		}
		files[taskRecordPath(t)] = canonicalFile{"100644", raw}
		events := t.History
		if events == nil {
			events = []Event{}
		}
		if err := write(taskHistoryPath(id), events); err != nil {
			return nil, err
		}
	}
	// Retain the entire original receipt file, including its YAML spelling.
	for _, r := range receipts {
		p := receiptRecordPath(r.ID)
		if prior, ok := old[p]; ok {
			var doc receiptDocument
			if prior.Mode == "100644" && DecodeYAML(prior.Data, &doc) == nil && doc.ID == r.ID && doc.Digest == r.Digest && doc.ResultJSON == string(r.Result) {
				files[p] = prior
				continue
			}
		}
		if err := write(p, receiptDocument{ID: r.ID, Digest: r.Digest, ResultJSON: string(r.Result)}); err != nil {
			return nil, err
		}
	}
	if _, _, err := readRecordLayout(files); err != nil {
		return nil, err
	}
	return files, nil
}

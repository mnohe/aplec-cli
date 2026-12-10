package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type nativeRecord struct {
	Version      int    `json:"version"`
	Provider     string `json:"provider"`
	StoreID      string `json:"store_id"`
	TaskID       string `json:"task_id"`
	ExecutionKey string `json:"execution_key"`
	Role         string `json:"role"`
	SessionID    string `json:"session_id"`
	Invocation   string `json:"invocation"`
}
type invocationRecord struct {
	ID        string                             `json:"id"`
	Status    string                             `json:"status"`
	StartedAt string                             `json:"started_at"`
	Error     string                             `json:"error"`
	Outcome   *struct{ Outcome, Summary string } `json:"outcome"`
	Receipt   *core.Result                       `json:"receipt"`
}

func readMetadata(path string, out any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("metadata is not a regular unlinked file")
	}
	if info.Size() > 1024*1024 {
		return fmt.Errorf("metadata exceeds 1MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 1024*1024+1))
	if err = dec.Decode(out); err != nil {
		return err
	}
	var extra any
	if err = dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("trailing or malformed metadata")
	}
	return nil
}
func safePart(s string) bool {
	return s != "" && s != "." && s != ".." && filepath.Base(s) == s && !strings.ContainsAny(s, "\\/\x00")
}
func discover(ctx context.Context, o Options, observed string) ([]source, []Event) {
	var sources []source
	var events []Event
	knownTasks, knownSessions := map[string]bool{}, map[string]bool{}
	for _, path := range o.Stores {
		if ctx.Err() != nil {
			return sources, events
		}
		base := Event{StorePath: path, SourcePath: path, ObservedAt: observed}
		authority, err := core.ReadAuthorityContext(ctx, path)
		if err != nil {
			events = append(events, diagnostic(base, "error", "read datastore: "+err.Error()))
			continue
		}
		snapshot := authority.Snapshot
		for _, selected := range o.Tasks {
			if _, ok := snapshot.Tasks[snapshot.ResolveTaskID(selected)]; ok {
				knownTasks[selected] = true
			}
		}
		base.StoreID = snapshot.StoreID
		base.AuthorityRef = authority.Ref
		base.AuthorityCommit = authority.Commit
		base.SnapshotRevision = snapshot.Revision
		if expected := o.ExpectedStoreIDs[path]; expected != "" && expected != snapshot.StoreID {
			events = append(events, diagnostic(base, "error", "datastore identity changed; expected "+expected))
			continue
		}
		root := path + ".runtime"
		storeStart := len(sources)
		eventStart := len(events)
		if authority.CheckoutWarning != "" {
			events = append(events, diagnostic(base, "warning", authority.CheckoutWarning))
		}
		matched := map[string]bool{}
		appendSource := func(e Event, isJSON bool, terminal ...bool) {
			if e.SessionID != "" {
				knownSessions[e.SessionID] = true
			}
			if len(sources) >= maxSources {
				return
			}
			if selected(o, e) {
				sources = append(sources, source{base: e, json: isJSON, terminal: len(terminal) > 0 && terminal[0]})
				matched[e.TaskID] = true
			}
		}
		appendMeta := func(e Event) {
			if e.SessionID != "" {
				knownSessions[e.SessionID] = true
			}
			if selected(o, e) {
				events = append(events, e)
				matched[e.TaskID] = true
			}
		}
		entries, readErr := os.ReadDir(root)
		if info, e := os.Lstat(root); e == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			readErr = fmt.Errorf("runtime directory is linked or not a directory")
		}
		if readErr != nil && !os.IsNotExist(readErr) {
			e := base
			e.SourcePath = root
			events = append(events, diagnostic(e, "error", "read runtime: "+readErr.Error()))
		}
		if readErr == nil {
			if len(entries) > maxSources {
				entries = entries[:maxSources]
				e := base
				e.SourcePath = root
				events = append(events, diagnostic(e, "error", "runtime entry limit reached; inspect raw evidence for additional sources"))
			}
			for _, entry := range entries {
				if ctx.Err() != nil {
					return sources, events
				}
				name := entry.Name()
				full := filepath.Join(root, name)
				e := base
				e.SourcePath = full
				if name == "daemon.log" && o.Compose {
					e.Kind, e.Level = "daemon", "info"
					appendSource(e, false)
					continue
				}
				if strings.HasSuffix(name, ".session.json") {
					var s runner.Session
					if err := readMetadata(full, &s); err != nil {
						events = append(events, diagnostic(e, "error", "read runner session: "+err.Error()))
						continue
					}
					if !safePart(s.SessionID) || name != s.SessionID+".session.json" || s.StoreID != snapshot.StoreID || s.TaskID == "" || s.Project == "" || s.Attempt < 1 || (s.Role != "implementer" && s.Role != "verifier") {
						events = append(events, diagnostic(e, "error", "foreign or malformed runner session identity"))
						continue
					}
					resolved, ok := resolveTask(snapshot, s.TaskID)
					if !ok {
						events = append(events, diagnostic(e, "error", "runner session task is absent from current snapshot and aliases"))
						continue
					}
					e.TaskID = resolved.ID
					e.Project = resolved.Project
					if e.TaskID != s.TaskID {
						e.RecordedTaskID = s.TaskID
					}
					if resolveProject(snapshot, s.Project) != resolved.Project {
						events = append(events, diagnostic(e, "error", "runner project identity disagrees with task snapshot"))
						continue
					}
					e.Role = s.Role
					e.ExecutionKey = s.ExecutionKey
					e.SessionID = s.SessionID
					e.Attempt = s.Attempt
					e.Timestamp = s.StartedAt
					e.Kind = "runner.status"
					e.Level = "info"
					e.Message = "execution " + s.Status + ": " + s.Detail
					if s.Status == "uncertain" || s.Status == "recoverable" || s.ExitCode != nil && *s.ExitCode != 0 {
						e.Level = "error"
					}
					appendMeta(e)
					for attempt := 1; attempt <= s.Attempt && attempt <= 10000; attempt++ {
						log := e
						log.Attempt = attempt
						log.SourcePath = filepath.Join(root, fmt.Sprintf("%s.%d.log", s.SessionID, attempt))
						log.Kind = "runner.output"
						appendSource(log, false, attempt < s.Attempt || s.Status == "exited" || s.Status == "recovered" || s.Status == "unclaimed")
					}
					if s.Attempt > 10000 {
						events = append(events, diagnostic(e, "error", "attempt limit reached; inspect raw session evidence"))
					}
					expectedLog := filepath.Join(root, fmt.Sprintf("%s.%d.log", s.SessionID, s.Attempt))
					if s.LogPath != "" && filepath.Clean(s.LogPath) != expectedLog && selected(o, e) {
						events = append(events, diagnostic(e, "warning", "retained log path differs from selected store; reading only its local runtime counterpart"))
					}
				} else if strings.HasSuffix(name, ".agent") {
					if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
						events = append(events, diagnostic(e, "error", "provider directory is linked or malformed"))
						continue
					}
					nativePath := filepath.Join(full, "native.json")
					var n nativeRecord
					if err := readMetadata(nativePath, &n); err != nil {
						e.SourcePath = nativePath
						events = append(events, diagnostic(e, "error", "read native binding: "+err.Error()))
						continue
					}
					if n.Version != 1 || n.StoreID != snapshot.StoreID || n.SessionID+".agent" != name || !safePart(n.SessionID) || n.TaskID == "" || (n.Role != "implementer" && n.Role != "verifier") || (n.Provider != "codex" && n.Provider != "claude") {
						events = append(events, diagnostic(e, "error", "foreign or unsupported native binding"))
						continue
					}
					runnerPath := filepath.Join(root, n.SessionID+".session.json")
					if _, err := os.Lstat(runnerPath); err == nil {
						var retained runner.Session
						if err := readMetadata(runnerPath, &retained); err != nil || retained.StoreID != n.StoreID || retained.TaskID != n.TaskID || retained.Role != n.Role || retained.ExecutionKey != n.ExecutionKey {
							events = append(events, diagnostic(e, "error", "native binding disagrees with retained runner identity"))
							continue
						}
					}
					e.TaskID = n.TaskID
					e.ExecutionKey = n.ExecutionKey
					e.Role = n.Role
					e.SessionID = n.SessionID
					e.Provider = n.Provider
					if task, ok := snapshot.Tasks[n.TaskID]; ok {
						e.Project = task.Project
					} else { // Retired native identities are historical evidence, never rewritten.
						for _, migration := range snapshot.IDMigrations {
							if target, ok := migration.Tasks[e.TaskID]; ok {
								e.RecordedTaskID = n.TaskID
								e.TaskID = target
							}
						}
						if task, ok := snapshot.Tasks[e.TaskID]; ok {
							e.Project = task.Project
						} else {
							events = append(events, diagnostic(e, "warning", "native binding names a task absent from current snapshot"))
							continue
						}
					}
					children, err := os.ReadDir(full)
					if err != nil {
						events = append(events, diagnostic(e, "error", "read provider directory: "+err.Error()))
						continue
					}
					foundCurrent := n.Invocation == ""
					for index, child := range children {
						if ctx.Err() != nil {
							return sources, events
						}
						if index >= maxSources {
							events = append(events, diagnostic(e, "error", "provider entry limit reached"))
							break
						}
						file := child.Name()
						if file == "native.json" || file == "outcome.schema.json" || !strings.HasSuffix(file, ".json") || strings.HasSuffix(file, ".result.json") {
							continue
						}
						invPath := filepath.Join(full, file)
						invBase := e
						invBase.SourcePath = invPath
						var inv invocationRecord
						if err := readMetadata(invPath, &inv); err != nil {
							events = append(events, diagnostic(invBase, "error", "read invocation: "+err.Error()))
							continue
						}
						if !safePart(inv.ID) || file != inv.ID+".json" {
							events = append(events, diagnostic(invBase, "error", "invocation identity differs from filename"))
							continue
						}
						if inv.ID == n.Invocation {
							foundCurrent = true
						}
						invBase.InvocationID = inv.ID
						invBase.Timestamp = inv.StartedAt
						invBase.Kind = "invocation.status"
						invBase.Level = "info"
						invBase.Message = "provider execution " + inv.Status
						if inv.Error != "" {
							invBase.Level = "error"
							invBase.Message += ": " + inv.Error
						}
						if inv.Outcome != nil {
							invBase.Message += "; reported outcome " + inv.Outcome.Outcome + ": " + inv.Outcome.Summary
							if inv.Outcome.Outcome == "failed" || inv.Outcome.Outcome == "blocked" {
								invBase.Level = "error"
							}
						}
						if inv.Receipt != nil {
							if inv.Receipt.StoreID != snapshot.StoreID || inv.Receipt.Revision < 1 || inv.Receipt.Revision > snapshot.Revision || inv.Receipt.Task != nil && inv.Receipt.Task.ID != n.TaskID {
								events = append(events, diagnostic(invBase, "error", "foreign or stale invocation receipt"))
								continue
							}
							invBase.Message += fmt.Sprintf("; retained receipt %s at revision %d (consult canonical history)", inv.Receipt.Action, inv.Receipt.Revision)
						}
						appendMeta(invBase)
						stdout := invBase
						stdout.SourcePath = filepath.Join(full, inv.ID+".stdout.jsonl")
						stdout.Kind = "provider.stdout"
						appendSource(stdout, true, inv.Status == "error" || inv.Status == "applied" || inv.Status == "superseded" || inv.Status == "final" || inv.Status == "pending")
						stderr := invBase
						stderr.SourcePath = filepath.Join(full, inv.ID+".stderr.log")
						stderr.Kind = "provider.stderr"
						appendSource(stderr, false, inv.Status == "error" || inv.Status == "applied" || inv.Status == "superseded" || inv.Status == "final" || inv.Status == "pending")
					}
					if !foundCurrent {
						e.SourcePath = nativePath
						events = append(events, diagnostic(e, "error", "current invocation metadata is missing"))
					}
				}
			}
		}
		// Role/session selectors choose a task through validated execution identity.
		// Canonical events remain explicitly unbound to historical sessions/roles.
		historyCount := 0
		taskIDs := make([]string, 0, len(snapshot.Tasks))
		for id := range snapshot.Tasks {
			taskIDs = append(taskIDs, id)
		}
		sort.Strings(taskIDs)
		for _, id := range taskIDs {
			if ctx.Err() != nil {
				return sources, events
			}
			task := snapshot.Tasks[id]
			if !match(o.Projects, task.Project) || !match(o.Tasks, id) || (len(o.Roles) > 0 || len(o.Sessions) > 0) && !matched[id] {
				continue
			}
			history := task.History
			historyStart := 0
			if len(history) > 10000 {
				historyStart = len(history) - 10000
				history = history[historyStart:]
				events = append(events, diagnostic(base, "warning", "canonical history scan limited to newest 10000 events per task"))
			}
			for index, record := range history {
				if ctx.Err() != nil {
					return sources, events
				}
				if historyCount >= 10000 {
					break
				}
				historyCount++
				event := base
				event.SourcePath = path + "#task-history/" + id
				event.TaskID = id
				event.Project = task.Project
				event.ExecutionKey = record.ExecutionKey
				event.RecordedTaskID = record.TaskID
				event.Canonical = true
				event.Kind = "canonical." + record.Action
				event.Timestamp = record.At
				event.Revision = record.Revision
				event.Level = "info"
				event.Offset = int64(historyStart + index)
				event.Message = record.Action
				if record.Reason != "" {
					event.Message += ": " + record.Reason
				}
				for _, evidence := range record.Evidence {
					event.Message += "; " + evidence.Summary
				}
				if strings.Contains(record.Action, "verify") {
					for _, evidence := range record.Evidence {
						if strings.Contains(strings.ToLower(evidence.Summary), "failed") {
							event.Level = "error"
						}
					}
				}
				event.key = fmt.Sprintf("%s:%s:%d:%s:%d", path, id, record.Revision, record.OperationID, historyStart+index)
				events = append(events, event)
			}
		}
		if historyCount >= 10000 {
			events = append(events, diagnostic(base, "warning", "canonical history scan bound reached; raw snapshot retains complete history"))
		}
		after, err := core.ReadAuthorityContext(ctx, path)
		if err != nil || after.Snapshot.StoreID != snapshot.StoreID {
			sources = sources[:storeStart]
			events = events[:eventStart]
			events = append(events, diagnostic(base, "error", "datastore disappeared or changed identity during inspection"))
		} else if after.Commit != authority.Commit {
			events = append(events, diagnostic(base, "warning", "authority advanced during runtime inspection; canonical events belong to the recorded immutable commit"))
		}
	}
	// An explicitly selected identity must be observable in at least one source.
	// Check the complete portfolio rather than each store separately: a task or
	// session in one store need not exist in every other selected store.
	selection := Event{SourcePath: "log selection", ObservedAt: observed}
	for _, task := range o.Tasks {
		if !knownTasks[task] {
			events = append(events, diagnostic(selection, "error", "selected task is absent from the observed stores: "+task))
		}
	}
	for _, session := range o.Sessions {
		if !knownSessions[session] {
			events = append(events, diagnostic(selection, "error", "selected session is absent from retained execution evidence: "+session))
		}
	}
	if len(sources) >= maxSources {
		events = append(events, diagnostic(Event{SourcePath: "runtime discovery", ObservedAt: observed}, "error", "source limit reached; narrow the store/task selection"))
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].base.SourcePath < sources[j].base.SourcePath })
	return sources, events
}

func resolveTask(s core.Snapshot, id string) (core.Task, bool) {
	for _, m := range s.IDMigrations {
		if next, ok := m.Tasks[id]; ok {
			id = next
		}
	}
	task, ok := s.Tasks[id]
	return task, ok
}
func resolveProject(s core.Snapshot, id string) string {
	return id
}

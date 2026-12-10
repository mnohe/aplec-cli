// Package logs observes retained Aplec execution evidence without opening a writable store.
package logs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

var ErrInspection = errors.New("log inspection failed; see diagnostic events")

const MaxLineBytes = 64 * 1024
const maxSources = 4096
const maxInitialBytes = 2 * 1024 * 1024
const pollBudget = 32 * 1024

type Options struct {
	Compose                                  bool
	Stores, Projects, Tasks, Roles, Sessions []string
	ExpectedStoreIDs                         map[string]string
	Tail                                     int
	Follow, Verbose                          bool
	Format                                   string
	PollInterval                             time.Duration
	onReady                                  func() // Internal subscription-start synchronization for follow regressions.
}

// Event distinguishes authoritative task history from execution output. Timestamp
// can be absent; ObservedAt is always the observation time, not an invented event time.
type Event struct {
	StorePath        string `json:"store_path"`
	StoreID          string `json:"store_id,omitempty"`
	AuthorityRef     string `json:"authority_ref,omitempty"`
	AuthorityCommit  string `json:"authority_commit,omitempty"`
	SnapshotRevision int64  `json:"snapshot_revision,omitempty"`
	Project          string `json:"project,omitempty"`
	TaskID           string `json:"task_id,omitempty"`
	RecordedTaskID   string `json:"recorded_task_id,omitempty"`
	ExecutionKey     string `json:"execution_key,omitempty"`
	Role             string `json:"role,omitempty"`
	SessionID        string `json:"session_id,omitempty"`
	InvocationID     string `json:"invocation_id,omitempty"`
	Attempt          int    `json:"attempt,omitempty"`
	Provider         string `json:"provider,omitempty"`
	SourcePath       string `json:"source_path"`
	Offset           int64  `json:"offset,omitempty"`
	Generation       int    `json:"generation,omitempty"`
	Timestamp        string `json:"timestamp,omitempty"`
	ObservedAt       string `json:"observed_at"`
	Kind             string `json:"kind"`
	Level            string `json:"level"`
	Message          string `json:"message"`
	Canonical        bool   `json:"canonical,omitempty"`
	Partial          bool   `json:"partial,omitempty"`
	Revision         int64  `json:"revision,omitempty"`
	Raw              string `json:"raw,omitempty"`
	key              string
}

type source struct {
	base     Event
	json     bool
	terminal bool
}

func normalized(o Options) (Options, error) {
	if len(o.Stores) == 0 {
		return o, fmt.Errorf("log requires at least one explicit --store")
	}
	if o.Tail < 0 || o.Tail > 10000 {
		return o, fmt.Errorf("tail must be between 0 and 10000")
	}
	if o.Format == "" {
		o.Format = "text"
	}
	if o.Format != "text" && o.Format != "json" {
		return o, fmt.Errorf("log format must be text or json")
	}
	if o.PollInterval == 0 {
		o.PollInterval = 150 * time.Millisecond
	}
	if o.PollInterval < 10*time.Millisecond {
		return o, fmt.Errorf("log polling interval must be at least 10ms")
	}
	families := []*[]string{&o.Stores, &o.Projects, &o.Tasks, &o.Roles, &o.Sessions}
	for i, f := range families {
		var out []string
		seen := map[string]bool{}
		for _, value := range *f {
			values := []string{value}
			if i > 0 {
				values = strings.Split(value, ",")
			}
			for _, v := range values {
				v = strings.TrimSpace(v)
				if v == "" {
					return o, fmt.Errorf("log selectors cannot be empty")
				}
				if i == 0 {
					absolute, err := filepath.Abs(v)
					if err != nil {
						return o, err
					}
					v = filepath.Clean(absolute)
				}
				if !seen[v] {
					seen[v] = true
					out = append(out, v)
				}
			}
		}
		sort.Strings(out)
		*f = out
	}
	for _, role := range o.Roles {
		if role != "implementer" && role != "verifier" {
			return o, fmt.Errorf("role must be implementer or verifier")
		}
	}
	if len(o.ExpectedStoreIDs) > 0 {
		qualified := make(map[string]string, len(o.ExpectedStoreIDs))
		for path, id := range o.ExpectedStoreIDs {
			if strings.TrimSpace(path) == "" || strings.TrimSpace(id) == "" {
				return o, fmt.Errorf("expected store identity requires an explicit path and StoreID")
			}
			absolute, err := filepath.Abs(path)
			if err != nil {
				return o, err
			}
			absolute = filepath.Clean(absolute)
			if previous, exists := qualified[absolute]; exists && previous != id {
				return o, fmt.Errorf("conflicting expected identities for the same store path")
			}
			qualified[absolute] = id
		}
		o.ExpectedStoreIDs = qualified
	}
	return o, nil
}
func match(values []string, value string) bool {
	if len(values) == 0 {
		return true
	}
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
func selected(o Options, e Event) bool {
	return match(o.Projects, e.Project) && match(o.Tasks, e.TaskID) && match(o.Roles, e.Role) && match(o.Sessions, e.SessionID)
}
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || r == '\u202a' || r == '\u202b' || r == '\u202c' || r == '\u202d' || r == '\u202e' || r == '\u2066' || r == '\u2067' || r == '\u2068' || r == '\u2069' {
			return ' '
		}
		return r
	}, s)
}
func diagnostic(base Event, level, message string) Event {
	base.Kind = "diagnostic"
	base.Level = level
	base.Message = message
	base.key = "diagnostic:" + base.SourcePath + ":" + message
	return base
}
func eventKey(e Event) string {
	if e.key != "" {
		return e.key
	}
	sum := sha256.Sum256([]byte(e.SourcePath + e.Kind + e.Message + e.Timestamp + fmt.Sprint(e.Revision)))
	return fmt.Sprintf("%x", sum)
}
func render(out io.Writer, o Options, e Event) error {
	e.Message = Clean(e.Message)
	if o.Format == "json" {
		if !o.Verbose {
			e.Raw = ""
		}
		return json.NewEncoder(out).Encode(e)
	}
	if o.Compose {
		if e.Kind == "daemon" {
			_, err := fmt.Fprintln(out, e.Message)
			return err
		}
		id := e.TaskID
		if id == "" {
			id = "daemon"
		}
		_, err := fmt.Fprintf(out, "%s | %s\n", Clean(id), e.Message)
		return err
	}
	suffix := ""
	if e.InvocationID != "" {
		suffix += " invocation=" + e.InvocationID
	}
	if e.Attempt > 0 {
		suffix += fmt.Sprintf(" attempt=%d", e.Attempt)
	}
	if e.SessionID != "" {
		suffix += " session=" + e.SessionID
	}
	if e.Role != "" {
		suffix += " role=" + e.Role
	}
	stamp := e.Timestamp
	if stamp == "" {
		stamp = "observed " + e.ObservedAt
	}
	_, err := fmt.Fprintf(out, "%s [%s / %s] %s %s%s | %s (%s:%d)\n", Clean(stamp), Clean(e.StorePath), Clean(e.TaskID), Clean(e.Level), Clean(e.Kind), Clean(suffix), e.Message, Clean(e.SourcePath), e.Offset)
	if err == nil && o.Verbose && e.Raw != "" {
		_, err = fmt.Fprintf(out, "  raw: %s\n", Clean(e.Raw))
	}
	return err
}

// Read returns one bounded snapshot. Diagnostics are returned alongside valid
// observations; ErrInspection signals source failures without hiding other stores.
func Read(o Options) ([]Event, error) {
	return ReadContext(context.Background(), o)
}

// ReadContext returns a bounded snapshot and preserves cancellation for callers
// that coalesce refresh requests. It creates no background inspection goroutine.
func ReadContext(ctx context.Context, o Options) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	o.Follow = false
	var events []Event
	err := observe(ctx, o, func(e Event) error {
		e.Message = Clean(e.Message)
		if !o.Verbose {
			e.Raw = ""
		}
		events = append(events, e)
		return nil
	})
	if ctx.Err() != nil {
		return events, ctx.Err()
	}
	return events, err
}

// Run prints a snapshot or follows new files, invocations, metadata and task history.
// JSON output is newline-delimited events. Cancellation returns cleanly.
func Run(ctx context.Context, o Options, out io.Writer) error {
	clean, err := normalized(o)
	if err != nil {
		return err
	}
	return observe(ctx, clean, func(e Event) error { return render(out, clean, e) })
}

func observe(ctx context.Context, o Options, emit func(Event) error) error {
	var err error
	o, err = normalized(o)
	if err != nil {
		return err
	}
	states := map[string]*fileState{}
	seen := map[string]bool{}
	lastDiagnostics := map[string]bool{}
	inspectionFailed := false
	initial := true
	for {
		if ctx.Err() != nil {
			return nil
		}
		sources, metadata := discover(ctx, o, time.Now().UTC().Format(time.RFC3339Nano))
		if ctx.Err() != nil {
			return nil
		}
		var batch []Event
		currentDiagnostics := map[string]bool{}
		add := func(e Event) {
			if e.Kind == "diagnostic" {
				key := eventKey(e)
				currentDiagnostics[key] = true
				if e.Level == "error" {
					inspectionFailed = true
				}
				if !lastDiagnostics[key] {
					batch = append(batch, e)
				}
				return
			}
			key := eventKey(e)
			if !seen[key] {
				seen[key] = true
				batch = append(batch, e)
			}
		}
		for _, e := range metadata {
			add(e)
		}
		if initial {
			batch = initialTail(batch, o.Tail)
		} else {
			for _, e := range batch {
				if visible(o, e) {
					if err := emit(e); err != nil {
						return err
					}
				}
			}
			batch = nil
		}
		for _, src := range sources {
			if ctx.Err() != nil {
				return nil
			}
			state := states[src.base.SourcePath]
			fresh := state == nil
			if fresh {
				state = &fileState{}
				states[src.base.SourcePath] = state
			}
			events := state.read(ctx, src, initial, o.Follow, o.Tail, o.Verbose)
			// A source created after follow starts is read from the beginning regardless of tail0.
			for _, e := range events {
				if initial && o.Tail == 0 && e.Kind != "diagnostic" {
					continue
				}
				if e.Kind == "diagnostic" {
					add(e)
				} else {
					batch = append(batch, e)
				}
				if !initial {
					for _, event := range batch {
						if visible(o, event) {
							if err := emit(event); err != nil {
								return err
							}
						}
					}
					batch = nil
				}
			}
			if initial {
				batch = initialTail(batch, o.Tail)
			}
		}
		active := map[string]bool{}
		for _, src := range sources {
			active[src.base.SourcePath] = true
		}
		for path := range states {
			if !active[path] {
				delete(states, path)
			}
		}
		// Bound retained identities even for a long-running follower. Metadata older than
		// this window may be repeated; never keep an unbounded deduplication journal.
		if len(seen) > 100000 {
			seen = map[string]bool{}
		}
		lastDiagnostics = currentDiagnostics
		if initial {
			var diagnostics, regular []Event
			for _, e := range batch {
				if e.Kind == "diagnostic" {
					diagnostics = append(diagnostics, e)
				} else {
					regular = append(regular, e)
				}
			}
			regular = ordered(regular)
			if len(regular) > o.Tail {
				regular = regular[len(regular)-o.Tail:]
			}
			batch = append(regular, diagnostics...)
		}
		for _, e := range batch {
			if !visible(o, e) {
				continue
			}
			if err := emit(e); err != nil {
				return err
			}
		}
		if !o.Follow {
			if inspectionFailed {
				return ErrInspection
			}
			return nil
		}
		if initial && o.onReady != nil {
			o.onReady()
		}
		initial = false
		timer := time.NewTimer(o.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// ordered merges source-local sequences by their next observed timestamp. It does
// not reorder a source whose own provider timestamps are nonmonotonic.
func ordered(events []Event) []Event {
	groups := map[string][]Event{}
	var paths []string
	for _, e := range events {
		if _, ok := groups[e.SourcePath]; !ok {
			paths = append(paths, e.SourcePath)
		}
		groups[e.SourcePath] = append(groups[e.SourcePath], e)
	}
	sort.Strings(paths)
	var out []Event
	for len(paths) > 0 {
		best := 0
		for i := 1; i < len(paths); i++ {
			a, b := groups[paths[i]][0], groups[paths[best]][0]
			at, bt := a.Timestamp, b.Timestamp
			if at == "" {
				at = a.ObservedAt
			}
			if bt == "" {
				bt = b.ObservedAt
			}
			if at < bt {
				best = i
			}
		}
		path := paths[best]
		out = append(out, groups[path][0])
		groups[path] = groups[path][1:]
		if len(groups[path]) == 0 {
			paths = append(paths[:best], paths[best+1:]...)
		}
	}
	return out
}

func visible(o Options, e Event) bool {
	return o.Verbose || e.Level == "error" || !(strings.HasSuffix(e.Kind, ".thinking") || strings.HasSuffix(e.Kind, ".reasoning") || strings.HasSuffix(e.Kind, ".progress"))
}
func initialTail(batch []Event, tail int) []Event {
	var diagnostics, regular []Event
	for _, e := range batch {
		if e.Kind == "diagnostic" {
			diagnostics = append(diagnostics, e)
		} else {
			regular = append(regular, e)
		}
	}
	regular = ordered(regular)
	if len(regular) > tail {
		regular = regular[len(regular)-tail:]
	}
	return append(regular, diagnostics...)
}

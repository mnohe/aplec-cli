package core

import (
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

// NativeProjectID is the native authoring convention. Imported and pre-convention
// records retain their source identities and are never silently normalized.
func NativeProjectID(id string) bool {
	if len(id) != 4 {
		return false
	}
	for _, c := range id {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}
func NativeTaskID(id, project string) bool {
	if !NativeProjectID(project) || !strings.HasPrefix(id, project+"-") {
		return false
	}
	suffix := strings.TrimPrefix(id, project+"-")
	if len(suffix) != 4 && len(suffix) != 6 {
		return false
	}
	for _, c := range suffix {
		if !(c >= '0' && c <= '9') && !(c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
func validIDProfile(p string) bool { return p == "" || p == "native-v1" || p == "imported-v1" }
func reserveIDs(s *Snapshot) {
	if s.IssuedTaskIDs == nil {
		s.IssuedTaskIDs = map[string]bool{}
	}
	if s.IssuedProjectIDs == nil {
		s.IssuedProjectIDs = map[string]bool{}
	}
	for id, t := range s.Tasks {
		s.IssuedTaskIDs[id] = true
		for _, e := range t.History {
			if e.TaskID != "" {
				s.IssuedTaskIDs[e.TaskID] = true
			}
		}
	}
	for id := range s.Projects {
		s.IssuedProjectIDs[id] = true
	}
	for _, e := range s.History {
		if e.TaskID != "" {
			s.IssuedTaskIDs[e.TaskID] = true
		}
	}
	for _, m := range s.IDMigrations {
		for old, id := range m.Tasks {
			s.IssuedTaskIDs[old] = true
			s.IssuedTaskIDs[id] = true
		}
		for old, id := range m.Projects {
			s.IssuedProjectIDs[old] = true
			s.IssuedProjectIDs[id] = true
		}
	}
}
func allocateTaskID(s Snapshot, project string, random io.Reader) (string, error) {
	if !NativeProjectID(project) {
		return "", fmt.Errorf("automatic task IDs require a four-letter uppercase native project code; migrate the project first")
	}
	if _, ok := s.Projects[project]; !ok {
		return "", fmt.Errorf("unknown task project")
	}
	used4 := 0
	used6 := 0
	for id, issued := range s.IssuedTaskIDs {
		if issued && NativeTaskID(id, project) {
			if len(id) == 9 {
				used4++
			} else {
				used6++
			}
		}
	}
	digits := 4
	size := 1 << 16
	if used4 >= size {
		digits = 6
		size = 1 << 24
		if used6 >= size {
			return "", fmt.Errorf("task ID namespace exhausted")
		}
	}
	var raw [3]byte
	var start int
	// Random candidates are checked while BEGIN IMMEDIATE holds the writer lock.
	// A bounded retry then walks the namespace, guaranteeing progress near capacity.
	for attempt := 0; attempt < 64; attempt++ {
		if _, err := io.ReadFull(random, raw[:digits/2]); err != nil {
			return "", fmt.Errorf("task ID randomness: %w", err)
		}
		id := project + "-" + strings.ToUpper(hex.EncodeToString(raw[:digits/2]))
		start = 0
		for _, b := range raw[:digits/2] {
			start = start*256 + int(b)
		}
		if !s.IssuedTaskIDs[id] {
			return id, nil
		}
	}
	for offset := 1; offset < size; offset++ {
		id := fmt.Sprintf("%s-%0*X", project, digits, (start+offset)%size)
		if !s.IssuedTaskIDs[id] {
			return id, nil
		}
	}
	return "", fmt.Errorf("task ID namespace exhausted")
}
func retiredSession(s Snapshot, session string) bool {
	if session == "" {
		return false
	}
	for _, m := range s.IDMigrations {
		for _, ids := range m.RetiredRuntimeSessions {
			for _, id := range ids {
				if id == session {
					return true
				}
			}
		}
		for _, id := range m.RetiredLastSessions {
			if id == session {
				return true
			}
		}
		for _, bindings := range m.RetiredSessions {
			for _, id := range bindings {
				if id == session {
					return true
				}
			}
		}
	}
	return false
}

// migrateIDs changes only current graph identity. Past events, receipts, source
// provenance and native provider sidecars remain immutable original evidence.
func migrateIDs(s *Snapshot, r Request) error {
	if !supervisor(*s, r.ActorID, "", "") {
		return fmt.Errorf("ID migration requires global Supervisor authority")
	}
	if r.ExpectedRevision == nil || strings.TrimSpace(r.Reason) == "" || r.IDMigration == nil {
		return fmt.Errorf("ID migration requires expected_revision, reason and id_migration")
	}
	plan := r.IDMigration
	if len(plan.Projects) == 0 && len(plan.Tasks) == 0 {
		return fmt.Errorf("ID migration needs mappings")
	}
	for _, t := range s.Tasks {
		if t.Claim != nil || t.State == "ongoing" {
			return fmt.Errorf("ID migration requires a quiescent store; task %s is claimed", t.ID)
		}
	}
	projects := map[string]Project{}
	tasks := map[string]Task{}
	for old, target := range plan.Projects {
		if _, ok := s.Projects[old]; !ok {
			return fmt.Errorf("unknown migration project %s", old)
		}
		if old == target || !NativeProjectID(target) {
			return fmt.Errorf("invalid migration project target %s", target)
		}
		if s.IssuedProjectIDs[target] {
			return fmt.Errorf("migration project target was previously issued: %s", target)
		}
	}
	for old, target := range plan.Tasks {
		if _, ok := s.Tasks[old]; !ok {
			return fmt.Errorf("unknown migration task %s", old)
		}
		if old == target {
			return fmt.Errorf("redundant task migration %s", old)
		}
		if s.IssuedTaskIDs[target] {
			return fmt.Errorf("migration task target was previously issued: %s", target)
		}
	}
	audit := IDMigration{OperationID: r.OperationID, ActorID: r.ActorID, Reason: r.Reason, Revision: s.Revision + 1, Projects: plan.Projects, Tasks: plan.Tasks, RetiredSessions: map[string]map[string]string{}, RetiredLastSessions: map[string]string{}}
	for old, p := range s.Projects {
		if id, ok := plan.Projects[old]; ok {
			p.ID = id
			p.IDProfile = "native-v1"
		}
		if _, ok := projects[p.ID]; ok {
			return fmt.Errorf("duplicate migration project target %s", p.ID)
		}
		projects[p.ID] = p
	}
	for old, t := range s.Tasks {
		priorProject := t.ProjectID
		if id, ok := plan.Projects[t.ProjectID]; ok {
			t.ProjectID = id
		}
		if id, ok := plan.Tasks[old]; ok {
			t.ID = id
			t.IDProfile = "native-v1"
		}
		if t.ID != old || t.ProjectID != priorProject {
			if !NativeTaskID(t.ID, t.ProjectID) {
				return fmt.Errorf("task %s must map to canonical ID within project %s", old, t.ProjectID)
			}
			t.IDProfile = "native-v1"
			if t.SessionID != "" || len(t.Sessions) > 0 {
				if !plan.RetireContinuations {
					return fmt.Errorf("task %s retains sessions; explicit retire_continuations required", old)
				}
				retired := map[string]string{}
				for actor, id := range t.Sessions {
					retired[actor] = id
				}
				if t.SessionID != "" {
					audit.RetiredLastSessions[old] = t.SessionID
				}
				audit.RetiredSessions[old] = retired
				t.SessionID = ""
				t.Sessions = nil
			}
		}
		deps := append([]string(nil), t.Dependencies...)
		for i, id := range deps {
			if newID, ok := plan.Tasks[id]; ok {
				deps[i] = newID
			}
		}
		t.Dependencies = deps
		if _, ok := tasks[t.ID]; ok {
			return fmt.Errorf("duplicate migration task target %s", t.ID)
		}
		tasks[t.ID] = t
	}
	for id, st := range s.Stages {
		if target, ok := plan.Projects[st.ProjectID]; ok {
			st.ProjectID = target
		}
		st.ReviewedTasks = append([]string(nil), st.ReviewedTasks...)
		for i, task := range st.ReviewedTasks {
			if target, ok := plan.Tasks[task]; ok {
				st.ReviewedTasks[i] = target
			}
		}
		s.Stages[id] = st
	}
	for i, g := range s.Grants {
		if id, ok := plan.Projects[g.ProjectID]; ok {
			g.ProjectID = id
		}
		if id, ok := plan.Tasks[g.TaskID]; ok {
			g.TaskID = id
		}
		s.Grants[i] = g
	}
	s.Projects = projects
	s.Tasks = tasks
	s.IDMigrations = append(s.IDMigrations, audit)
	return nil
}

func validateIDLedger(s Snapshot) error {
	for id, issued := range s.IssuedTaskIDs {
		if !issued || !validID(id) {
			return fmt.Errorf("invalid issued task ID %q", id)
		}
	}
	for id, issued := range s.IssuedProjectIDs {
		if !issued || !validID(id) {
			return fmt.Errorf("invalid issued project ID %q", id)
		}
	}
	previousRevision := int64(0)
	operations := map[string]bool{}
	for _, m := range s.IDMigrations {
		if strings.TrimSpace(m.OperationID) == "" || operations[m.OperationID] || !validID(m.ActorID) || strings.TrimSpace(m.Reason) == "" || m.Revision <= previousRevision || m.Revision > s.Revision || len(m.Projects)+len(m.Tasks) == 0 {
			return fmt.Errorf("invalid ID migration audit")
		}
		previousRevision = m.Revision
		operations[m.OperationID] = true
		targets := map[string]bool{}
		for old, id := range m.Projects {
			if !validID(old) || old == id || !NativeProjectID(id) || targets[id] || !s.IssuedProjectIDs[old] || !s.IssuedProjectIDs[id] {
				return fmt.Errorf("invalid project alias in ID migration")
			}
			targets[id] = true
		}
		targets = map[string]bool{}
		for old, id := range m.Tasks {
			if !validID(old) || old == id || len(id) < 9 || !NativeTaskID(id, id[:4]) || targets[id] || !s.IssuedTaskIDs[old] || !s.IssuedTaskIDs[id] {
				return fmt.Errorf("invalid task alias in ID migration")
			}
			targets[id] = true
		}
		for old, bindings := range m.RetiredSessions {
			if !s.IssuedTaskIDs[old] {
				return fmt.Errorf("invalid retired task identity")
			}
			for actor, id := range bindings {
				if !validID(actor) || strings.TrimSpace(id) == "" {
					return fmt.Errorf("invalid retired session binding")
				}
			}
		}
		for old, ids := range m.RetiredRuntimeSessions {
			if !s.IssuedTaskIDs[old] {
				return fmt.Errorf("invalid retired runtime task")
			}
			for _, id := range ids {
				if strings.TrimSpace(id) == "" {
					return fmt.Errorf("invalid retired runtime session")
				}
			}
		}
		for old, id := range m.RetiredLastSessions {
			if !s.IssuedTaskIDs[old] || strings.TrimSpace(id) == "" {
				return fmt.Errorf("invalid retired last session")
			}
		}
	}
	return nil
}

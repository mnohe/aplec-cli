package core

import (
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"strings"
)

func ValidProductID(id string) bool {
	if len(id) == 0 || len(id) > 64 || id[0] < 'A' || id[0] > 'Z' {
		return false
	}
	for _, c := range id {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// NativeTaskID accepts product-wide identities with a minimum six-digit suffix.
func NativeTaskID(id, product string) bool {
	suffix, ok := strings.CutPrefix(id, product+"-")
	return ValidProductID(product) && ok && len(suffix) >= 6 && uppercaseHex(suffix)
}

func uppercaseHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9') && !(c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func (s Snapshot) taskPrefix(_ string) string     { return s.ProductID }
func (s Snapshot) nativeTaskID(id, _ string) bool { return NativeTaskID(id, s.ProductID) }

// TaskReference returns the stable product-qualified identity.
func (s Snapshot) TaskReference(t Task) string { return t.ID }

func (s Snapshot) ResolveTaskID(id string) string {
	if _, ok := s.Tasks[id]; ok {
		return id
	}
	if qualified := s.ProductID + "-" + id; s.ProductID != "" {
		if _, ok := s.Tasks[qualified]; ok {
			return qualified
		}
	}
	return id
}

func validIDProfile(p string) bool { return p == "" || p == "native-v1" || p == "imported-v1" }

func reserveIDs(s *Snapshot) {
	if s.IssuedTaskIDs == nil {
		s.IssuedTaskIDs = map[string]bool{}
	}
	for id, task := range s.Tasks {
		s.IssuedTaskIDs[id] = true
		for _, event := range task.History {
			if event.TaskID != "" {
				s.IssuedTaskIDs[event.TaskID] = true
			}
			for _, related := range event.RelatedTasks {
				if related != "" {
					s.IssuedTaskIDs[related] = true
				}
			}
		}
	}
	for _, event := range s.History {
		if event.TaskID != "" {
			s.IssuedTaskIDs[event.TaskID] = true
		}
		for _, related := range event.RelatedTasks {
			if related != "" {
				s.IssuedTaskIDs[related] = true
			}
		}
	}
	for _, migration := range s.IDMigrations {
		for old, id := range migration.Tasks {
			s.IssuedTaskIDs[old] = true
			s.IssuedTaskIDs[id] = true
		}
		for id := range migration.RetiredSessions {
			s.IssuedTaskIDs[id] = true
		}
		for id := range migration.RetiredRoleSessions {
			s.IssuedTaskIDs[id] = true
		}
		for id := range migration.RetiredLastSessions {
			s.IssuedTaskIDs[id] = true
		}
		for id := range migration.RetiredRuntimeSessions {
			s.IssuedTaskIDs[id] = true
		}
	}
	for _, plan := range s.RemediationPlans {
		for _, task := range plan.Tasks {
			if task.ID != "" {
				s.IssuedTaskIDs[task.ID] = true
			}
		}
	}
	for _, reconciliation := range s.Reconciliations {
		for _, work := range reconciliation.Packages {
			if work.TaskID != "" {
				s.IssuedTaskIDs[work.TaskID] = true
			}
		}
	}
}

// taskIDWidth expands before collisions make allocation expensive. Counts are
// permanent reservations at each width, independently of grouping or outcome.
func taskIDWidth(counts map[int]uint64) int {
	for digits := 6; ; digits++ {
		occupied := new(big.Int).SetUint64(counts[digits])
		occupied.Lsh(occupied, 2)
		capacity := new(big.Int).Lsh(big.NewInt(1), uint(4*digits))
		if occupied.Cmp(capacity) < 0 {
			return digits
		}
	}
}

func allocateTaskID(s Snapshot, random io.Reader) (string, error) {
	// Build a private reservation set so callers cannot accidentally allocate
	// a committed identity when their transient index has not been hydrated.
	issued := make(map[string]bool, len(s.IssuedTaskIDs))
	for id, value := range s.IssuedTaskIDs {
		issued[id] = value
	}
	s.IssuedTaskIDs = issued
	reserveIDs(&s)
	if !ValidProductID(s.ProductID) {
		return "", fmt.Errorf("task allocation requires a product identifier")
	}
	counts := map[int]uint64{}
	for id, issued := range s.IssuedTaskIDs {
		if issued && NativeTaskID(id, s.ProductID) {
			counts[len(id)-len(s.ProductID)-1]++
		}
	}
	digits := taskIDWidth(counts)
	raw := make([]byte, (digits+1)/2)
	for attempt := 0; attempt < 64; attempt++ {
		if _, err := io.ReadFull(random, raw); err != nil {
			return "", fmt.Errorf("task ID randomness: %w", err)
		}
		id := s.ProductID + "-" + strings.ToUpper(hex.EncodeToString(raw))[:digits]
		if !s.IssuedTaskIDs[id] {
			return id, nil
		}
	}
	return "", fmt.Errorf("task ID allocation exceeded bounded random collision retries")
}

func validMigrationTarget(s Snapshot, id string) bool { return NativeTaskID(id, s.ProductID) }

func retiredSession(s Snapshot, session string) bool {
	if session == "" {
		return false
	}
	for _, m := range s.IDMigrations {
		for _, roles := range m.RetiredRoleSessions {
			for _, actors := range roles {
				for _, id := range actors {
					if id == session {
						return true
					}
				}
			}
		}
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
		for _, actors := range m.RetiredSessions {
			for _, id := range actors {
				if id == session {
					return true
				}
			}
		}
	}
	return false
}

// migrateIDs changes current task graph identities. Historical receipts, events
// and provider records retain their original identities and remain auditable.
func migrateIDs(s *Snapshot, r Request) error {

	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || r.IDMigration == nil {
		return fmt.Errorf("ID migration requires original revision/commit, reason and mappings")
	}
	plan := r.IDMigration
	if len(plan.Tasks) == 0 {
		return fmt.Errorf("ID migration needs task mappings")
	}
	for _, task := range s.Tasks {
		if task.Claim != nil || task.State == "ongoing" {
			return fmt.Errorf("ID migration requires settled custody for %s", task.ID)
		}
	}
	targets := map[string]bool{}
	for old, id := range plan.Tasks {
		if _, ok := s.Tasks[old]; !ok {
			return fmt.Errorf("unknown migration task %s", old)
		}
		if old == id || !NativeTaskID(id, s.ProductID) || s.IssuedTaskIDs[id] || targets[id] {
			return fmt.Errorf("invalid or already issued migration target %s", id)
		}
		targets[id] = true
	}
	audit := IDMigration{OperationID: r.OperationID, ExecutionKey: r.ExecutionKey, Reason: r.Reason, Revision: s.Revision + 1, Tasks: plan.Tasks, RetiredSessions: map[string]map[string]string{}, RetiredLastSessions: map[string]string{}}
	rename := func(id string) string {
		if mapped, ok := plan.Tasks[id]; ok {
			return mapped
		}
		return id
	}
	tasks := map[string]Task{}
	for old, task := range s.Tasks {
		if id, ok := plan.Tasks[old]; ok {
			task.ID = id
			task.IDProfile = "native-v1"
			if task.SessionID != "" || len(task.Sessions) > 0 || len(task.RoleSessions) > 0 {
				if !plan.RetireContinuations {
					return fmt.Errorf("task %s retains sessions; explicit retirement is required", old)
				}
				audit.RetiredSessions[old] = task.Sessions
				if task.SessionID != "" {
					audit.RetiredLastSessions[old] = task.SessionID
				}
				if len(task.RoleSessions) > 0 {
					if audit.RetiredRoleSessions == nil {
						audit.RetiredRoleSessions = map[string]map[string]map[string]string{}
					}
					audit.RetiredRoleSessions[old] = task.RoleSessions
				}
				task.SessionID = ""
				task.Sessions = nil
				task.RoleSessions = nil
			}
		}
		task.Dependencies = append([]string(nil), task.Dependencies...)
		for i, id := range task.Dependencies {
			task.Dependencies[i] = rename(id)
		}
		task.DependencyMilestones = remapDependencyKeys(task.DependencyMilestones, rename)
		task.Decision = remapDecision(task.Decision, rename)
		task.VerificationDependencies = remapWaitIDs(task.VerificationDependencies, rename)
		task.DependencyInputs = remapDependencyKeys(task.DependencyInputs, rename)
		task.ReverificationInputs = remapDependencyKeys(task.ReverificationInputs, rename)
		if task.WaitGate != nil && task.WaitGate.Kind == "resource" {
			if id, ok := strings.CutPrefix(task.WaitGate.Value, "dependency:"); ok {
				gate := *task.WaitGate
				gate.Value = "dependency:" + rename(id)
				task.WaitGate = &gate
			}
		}
		tasks[task.ID] = task
	}
	for id, stage := range s.Stages {
		stage.ReviewedTasks = append([]string(nil), stage.ReviewedTasks...)
		for i, task := range stage.ReviewedTasks {
			stage.ReviewedTasks[i] = rename(task)
		}
		s.Stages[id] = stage
	}
	s.Tasks = tasks
	s.QueueFocus = migrateQueueFocus(s.QueueFocus, plan.Tasks)
	s.IDMigrations = append(s.IDMigrations, audit)
	return nil
}

func validateIDLedger(s Snapshot) error {
	for id, issued := range s.IssuedTaskIDs {
		if !issued || !validID(id) {
			return fmt.Errorf("invalid issued task ID %q", id)
		}
	}
	previous := int64(0)
	operations := map[string]bool{}
	for _, m := range s.IDMigrations {
		if m.OperationID == "" || operations[m.OperationID] || !validID(m.ExecutionKey) || strings.TrimSpace(m.Reason) == "" || m.Revision <= previous || m.Revision > s.Revision || len(m.Tasks) == 0 {
			return fmt.Errorf("invalid ID migration audit")
		}
		previous = m.Revision
		operations[m.OperationID] = true
		targets := map[string]bool{}
		for old, id := range m.Tasks {
			if !validID(old) || old == id || !NativeTaskID(id, s.ProductID) || targets[id] || !s.IssuedTaskIDs[old] || !s.IssuedTaskIDs[id] {
				return fmt.Errorf("invalid task alias")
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
		for old, roles := range m.RetiredRoleSessions {
			if !s.IssuedTaskIDs[old] {
				return fmt.Errorf("invalid retired task identity")
			}
			if err := validateRoleSessions(roles); err != nil {
				return err
			}
		}
	}
	return nil
}

package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"
)

// Checkout observation and publication share a local lock in the editable
// model. Otherwise another writer could mistake an unmaterialized parent file
// for a fresh authored edit. Git CAS still guards independent repositories.
//
// Readers hold the lock only while confirming their observation, so a wait is
// normally brief. A wait that passes lockWaitNotice is reported once to the
// reporter set with SetLockWaitReporter, so an operator sees why a command is
// pausing. A lock still held after the deadline belongs to a stuck or unusually
// slow Aplec process, which the error names so it can be found.
func lockEditableCheckout(root string) (*os.File, error) {
	const timeout = 30 * time.Second
	path := filepath.Join(root, ".git", "aplec-checkout.lock")
	start := time.Now()
	deadline := start.Add(timeout)
	reported := false
	for {
		lock, err := migrationLock(path)
		if err == nil {
			return lock, nil
		}
		if !publicationLockBusy(err) {
			return nil, fmt.Errorf("editable checkout lock: %w", err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("editable checkout lock %s is still held by another Aplec process after %s: %w", path, timeout, err)
		}
		if !reported && time.Since(start) >= lockWaitNotice {
			reported = true
			if report := lockWaitReporter.Load(); report != nil {
				(*report)(path, time.Since(start))
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// lockWaitNotice is how long a lock wait lasts before it is reported.
const lockWaitNotice = time.Second

var lockWaitReporter atomic.Pointer[func(path string, waited time.Duration)]

// SetLockWaitReporter sets where waits for the editable checkout lock are
// reported once they pass a second, or removes the reporter when report is nil.
// A command-line program points it at its error output. A program that owns the
// screen, such as the board, leaves it unset so a report cannot corrupt its
// display. The function may be called from any goroutine and must not block.
func SetLockWaitReporter(report func(path string, waited time.Duration)) {
	if report == nil {
		lockWaitReporter.Store(nil)
		return
	}
	lockWaitReporter.Store(&report)
}

// authoredEdits copies authoring and inspection fields only. Editing a cached
// state, claim, outcome or receipt cannot acquire execution authority.
func authoredEdits(base, edited Task) Task {
	base.Project = edited.Project
	base.Component = edited.Component
	base.AgentHarness = edited.AgentHarness
	base.Specifications = slices.Clone(edited.Specifications)
	base.Title, base.Scope = edited.Title, edited.Scope
	base.SpecificationState = edited.SpecificationState
	base.Steps = slices.Clone(edited.Steps)
	base.AcceptanceCriteria = slices.Clone(edited.AcceptanceCriteria)
	base.Dependencies = slices.Clone(edited.Dependencies)
	base.DependencyMilestones = maps.Clone(edited.DependencyMilestones)
	base.RequiredResources = slices.Clone(edited.RequiredResources)
	base.RoleResources = edited.RoleResources
	base.AdmissionResources = edited.AdmissionResources
	base.StepResources = edited.StepResources
	base.Unresolved = slices.Clone(edited.Unresolved)
	base.Tags = slices.Clone(edited.Tags)
	base.Policy = edited.Policy
	base.Decision = decisionDefinition(edited.Decision)
	base.Action = actionDefinition(edited.Action)
	base.Planning = edited.Planning
	base.Blockers = slices.Clone(edited.Blockers)
	base.Status, base.Notes = edited.Status, edited.Notes
	base.Branch, base.Worktree, base.Location = edited.Branch, edited.Worktree, edited.Location
	base.CheckedCriteria = maps.Clone(edited.CheckedCriteria)
	return base
}

// observeCheckout captures managed files before evaluation. Publication must not
// replace edits made after this observation, including edits made by a session.
func observeCheckout(root string, files map[string]canonicalFile, snapshot Snapshot) map[string][]byte {
	observed := map[string][]byte{}
	accepted := map[string]bool{}
	for id, t := range snapshot.Tasks {
		if len(snapshot.TaskProblems[id]) == 0 {
			accepted[taskRecordPath(t)] = true
		}
	}
	for name, original := range files {
		if data, err := readValidationFile(root, name); err == nil && (bytes.Equal(data, original.Data) || accepted[name]) {
			observed[name] = data
		}
	}
	return observed
}

// materializeObserved accepts the authored content used by this operation while
// preserving later changes, staged work and unrelated files. Authority is already
// committed; a checkout failure is a warning, never a second domain operation.
func materializeObserved(root, parent, commit string, old, next map[string]canonicalFile, observed map[string][]byte) string {
	warning := "committed authority " + commit + "; concurrent checkout edits were preserved"
	ref, _ := gitText(context.Background(), root, "symbolic-ref", "-q", "HEAD")
	current, err := gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef)
	if err != nil || current != commit || ref != AuthorityRef {
		return warning
	}
	if _, err := gitRun(context.Background(), root, gitOptions{}, "diff", "--cached", "--quiet", parent, "--"); err != nil {
		return warning
	}
	preserved := false
	for name, file := range next {
		prior, existed := old[name]
		if existed && bytes.Equal(prior.Data, file.Data) {
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		data, readErr := readValidationFile(root, name)
		if existed {
			before, ok := observed[name]
			if !ok || readErr != nil || !bytes.Equal(data, before) {
				preserved = true
				continue
			}
		} else if !os.IsNotExist(readErr) {
			if before, ok := observed[name]; ok && readErr == nil && bytes.Equal(data, before) && bytes.Equal(data, file.Data) {
				continue // Authored new specification bytes already match publication.
			}
			preserved = true
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			preserved = true
			continue
		}
		// Recheck immediately before replacement; never follow a managed symlink.
		if existed {
			latest, e := readValidationFile(root, name)
			if e != nil || !bytes.Equal(latest, data) {
				preserved = true
				continue
			}
		}
		if err := os.WriteFile(path, file.Data, 0644); err != nil {
			preserved = true
		}
	}
	for name := range old {
		if _, ok := next[name]; ok {
			continue
		}
		data, err := readValidationFile(root, name)
		before, ok := observed[name]
		if ok && before == nil && os.IsNotExist(err) {
			continue
		}
		if err != nil || !ok || !bytes.Equal(data, before) {
			preserved = true
			continue
		}
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(name))); err != nil {
			preserved = true
		}
	}
	current, err = gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef)
	if err != nil || current != commit {
		return warning
	}
	if _, err := gitRun(context.Background(), root, gitOptions{}, "read-tree", commit); err != nil {
		return warning
	}
	if preserved {
		return warning
	}
	return ""
}

// observeEditableTasks overlays current authoring on committed coordination.
// Malformed edits remain visible blockers without discarding live custody.
func observeEditableTasks(root string, s *Snapshot, files map[string]canonicalFile, receipts []receipt) error {

	if s.TaskProblems == nil {
		s.TaskProblems = map[string][]string{}
	}
	committed := maps.Clone(s.Tasks)
	for id, base := range s.Tasks {
		relative := taskRecordPath(base)
		data, err := readValidationFile(root, relative)
		if err != nil {
			s.TaskProblems[id] = append(s.TaskProblems[id], "editable task: "+err.Error())
			continue
		}
		if bytes.Equal(data, files[relative].Data) {
			continue
		}
		var edited Task
		if err := decodeDocument(data, "task", id, &edited); err != nil {
			s.TaskProblems[id] = append(s.TaskProblems[id], "editable task: "+err.Error())
			continue
		}
		if edited.Project != base.Project || edited.StageID != base.StageID || edited.IDProfile != base.IDProfile {
			s.TaskProblems[id] = append(s.TaskProblems[id], "edit cannot change task identity or project binding")
			continue
		}
		updated := authoredEdits(base, edited)
		if base.Claim != nil && !base.Claim.ResourcesBound && !slices.Equal(TaskResources(base), TaskResources(updated)) {
			s.TaskProblems[id] = append(s.TaskProblems[id], "settle legacy execution custody before changing its resource requirements")
			continue
		}
		if err := validateWorkflowTask(updated); err != nil {
			s.TaskProblems[id] = append(s.TaskProblems[id], err.Error())
			continue
		}
		if sameSemantic(decisionDefinition(base.Decision), decisionDefinition(edited.Decision)) {
			updated.Decision = base.Decision
		}
		if sameSemantic(actionDefinition(base.Action), actionDefinition(edited.Action)) {
			updated.Action = base.Action
		}
		if replacementChangesContract(base, updated) {
			if base.Outcome != "" {
				s.TaskProblems[id] = append(s.TaskProblems[id], "historical outcome has changed authored requirements; prior evidence needs reassessment")
			} else {
				claim := updated.Claim
				clearResults(&updated)
				updated.Claim = claim
			}
		}
		s.Tasks[id] = updated
	}
	prepareWorkflowTasks(s)
	// Validate the edited graph without publishing a change. Graph failures block
	// admission; the original committed records remain available for repair.
	if err := ValidateSnapshot(*s); err != nil {
		s.Tasks = committed
		for id := range s.Tasks {
			s.TaskProblems[id] = append(s.TaskProblems[id], fmt.Sprintf("edited store consistency: %v", err))
		}
	}
	find := submissionResults(receipts)
	for id, problems := range taskSubmissionProblems(*s, find) {
		s.TaskProblems[id] = append(s.TaskProblems[id], problems...)
	}
	finishWorkflowTasks(s)
	observeExecutionContact(root, s)
	return nil
}

// Runtime observations can describe a matching attempt but cannot grant a
// claim. Missing, stale or foreign sidecars never override coordination.
func observeExecutionContact(root string, s *Snapshot) {
	runtimeRoot := root + ".runtime"
	info, err := os.Lstat(runtimeRoot)
	if err != nil || !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return
	}
	for id, t := range s.Tasks {
		if t.Claim == nil || t.Claim.OperationID == "" {
			continue
		}
		path := filepath.Join(runtimeRoot, t.Claim.SessionID+".session.json")
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var observed struct {
			StoreID string `json:"store_id"`
			TaskID  string `json:"task_id"`
			ClaimID string `json:"claim_operation_id"`
			Status  string `json:"status"`
		}
		if json.Unmarshal(data, &observed) != nil || observed.StoreID != s.StoreID || observed.TaskID != id || observed.ClaimID != t.Claim.OperationID {
			continue
		}
		if observed.Status == "running" || observed.Status == "stalled" || observed.Status == "uncertain" || observed.Status == "starting" {
			t.ExecutionState = CalculateExecutionStatus(*s, t, observed.Status == "running")
			s.Tasks[id] = t
		}
	}
}

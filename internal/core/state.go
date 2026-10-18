package core

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

func overlay(base Policy, p *Policy) Policy {
	if p == nil {
		return base
	}
	if p.Verification != nil {
		base.Verification = p.Verification
	}
	if p.Environment != nil {
		base.Environment = p.Environment
	}
	if p.Review != nil {
		base.Review = p.Review
	}
	if p.PR != nil {
		base.PR = p.PR
	}
	if p.Merge != nil {
		base.Merge = p.Merge
	}
	return base
}

// EffectivePolicy resolves store, project, stage, then task overrides.
func EffectivePolicy(s Snapshot, t Task) Policy {
	p := overlay(Policy{Verification: Bool(true), Environment: Bool(false), Review: Bool(false), PR: Bool(false), Merge: Bool(false)}, &s.Policy)
	project := s.Projects[t.ProjectID]
	p = overlay(p, project.Policy)
	stage := s.Stages[t.StageID]
	p = overlay(p, stage.Policy)
	return overlay(p, t.Policy)
}
func enabled(v *bool) bool { return v != nil && *v }
func VerificationEnabled(s Snapshot, t Task) bool {
	names := map[string]bool{}
	for _, n := range s.AgentCLIs {
		if strings.TrimSpace(n) != "" {
			names[n] = true
		}
	}
	return enabled(EffectivePolicy(s, t).Verification) && len(names) >= 2
}
func contains(list []string, id string) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}
func appendUnique(list []string, id string) []string {
	if !contains(list, id) {
		return append(list, id)
	}
	return list
}
func validID(id string) bool {
	return strings.TrimSpace(id) != "" && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\\/\x00\r\n")
}

// IsSupervisor reports established human or explicitly granted Supervisor authority
// within the requested scope. It does not authenticate the caller.
func IsSupervisor(s Snapshot, actorID, projectID, taskID string) bool {
	return supervisor(s, actorID, projectID, taskID)
}

func supervisor(s Snapshot, id, project, task string) bool {
	a, ok := s.Actors[id]
	if !ok {
		return false
	}
	if a.Kind == "human" {
		return true
	}
	for _, g := range s.Grants {
		if g.Recipient != id || g.Role != "supervisor" {
			continue
		}
		if g.TaskID != "" {
			if task == g.TaskID {
				return true
			}
			continue
		}
		if g.ProjectID != "" {
			if project == g.ProjectID {
				return true
			}
			continue
		}
		return true
	}
	return false
}
func waived(s Snapshot, id string, t Task) bool {
	for _, g := range s.Grants {
		if g.Role == "same-task-verification" && g.Recipient == id && g.TaskID == t.ID {
			return true
		}
	}
	return false
}

// Eligibility reports why a task cannot be dispatched for implementation. A ready task
// with no reasons is eligible; stages never imply dependencies.
func Eligibility(s Snapshot, t Task) []string {
	var reasons []string
	if t.State != "ready" {
		reasons = append(reasons, "task is not ready")
	}
	if t.Claim != nil {
		reasons = append(reasons, "task is already claimed")
	}
	reasons = append(reasons, t.Unresolved...)
	if t.State == "ready" {
		if err := readyContent(t); err != nil {
			reasons = append(reasons, err.Error())
		}
	}
	for _, id := range t.Dependencies {
		dep, ok := s.Tasks[id]
		if !ok {
			reasons = append(reasons, "unknown dependency: "+id)
		} else if len(dep.Unresolved) > 0 {
			reasons = append(reasons, "dependency has unresolved issues: "+id)
		} else if dep.State != "done" {
			reasons = append(reasons, "dependency is not complete: "+id)
		}
	}
	return reasons
}
func readyContent(t Task) error {
	if strings.TrimSpace(t.Scope) == "" || len(t.Steps) == 0 || len(t.AcceptanceCriteria) == 0 {
		return fmt.Errorf("ready needs scope, explicit steps, and acceptance criteria")
	}
	for _, text := range append(append([]string{}, t.Steps...), t.AcceptanceCriteria...) {
		if strings.TrimSpace(text) == "" {
			return fmt.Errorf("steps and acceptance criteria cannot be blank")
		}
	}
	if len(t.Unresolved) > 0 {
		return fmt.Errorf("unresolved import or scope issues block readiness")
	}
	return nil
}
func clearResults(t *Task) {
	t.Submitted = false
	t.Verification = ""
	t.VerificationWaived = false
	t.Review = ""
	t.Environment = ""
	t.PR = ""
	t.Merge = ""
	t.WaitReason = ""
	t.RetryAt = ""
}
func annotate(t *Task, req Request) {
	for _, e := range req.Evidence {
		e.ActorID = req.ActorID
		e.At = time.Now().UTC().Format(time.RFC3339Nano)
		t.Evidence = append(t.Evidence, e)
	}
}

func transition(s *Snapshot, r Request) error {
	for _, e := range r.Evidence {
		if strings.TrimSpace(e.Summary) == "" {
			return fmt.Errorf("evidence requires a nonblank summary")
		}
	}
	if r.Action == "actor.register" {
		if r.Actor == nil || !validID(r.Actor.ID) || (r.Actor.Kind != "human" && r.Actor.Kind != "agent") {
			return fmt.Errorf("actor needs valid id and kind human or agent")
		}
		if _, ok := s.Actors[r.Actor.ID]; ok {
			return fmt.Errorf("actor already exists")
		}
		if len(s.Actors) == 0 {
			if r.Actor.Kind != "human" || (r.ActorID != "" && r.ActorID != r.Actor.ID) {
				return fmt.Errorf("first actor must explicitly register the human operator")
			}
		} else if !supervisor(*s, r.ActorID, "", "") {
			return fmt.Errorf("only an established Supervisor can register actors")
		}
		s.Actors[r.Actor.ID] = *r.Actor
		return nil
	}
	if _, ok := s.Actors[r.ActorID]; !ok {
		return fmt.Errorf("unknown actor; register human and agent identities explicitly")
	}
	switch r.Action {
	case "grant", "grant.create":
		if r.Grant == nil {
			return fmt.Errorf("grant is required")
		}
		g := *r.Grant
		if !validID(g.ID) || strings.TrimSpace(g.Reason) == "" {
			return fmt.Errorf("grant needs id and reason")
		}
		if _, ok := s.Actors[g.Recipient]; !ok {
			return fmt.Errorf("unknown grant recipient")
		}
		if g.Role != "supervisor" && g.Role != "same-task-verification" {
			return fmt.Errorf("grant role must be supervisor or same-task-verification")
		}
		project := g.ProjectID
		if g.TaskID != "" {
			t, ok := s.Tasks[g.TaskID]
			if !ok {
				return fmt.Errorf("unknown grant task")
			}
			if project != "" && project != t.ProjectID {
				return fmt.Errorf("grant scope disagrees with task project")
			}
			project = t.ProjectID
		}
		if project != "" {
			if _, ok := s.Projects[project]; !ok {
				return fmt.Errorf("unknown grant project")
			}
		}
		if g.Role == "same-task-verification" && g.TaskID == "" {
			return fmt.Errorf("verification waiver must name one task")
		}
		if !supervisor(*s, r.ActorID, project, g.TaskID) {
			return fmt.Errorf("Supervisor authority within the grant scope is required")
		}
		for _, old := range s.Grants {
			if old.ID == g.ID {
				return fmt.Errorf("grant id already exists")
			}
		}
		g.GrantedBy = r.ActorID
		s.Grants = append(s.Grants, g)
		return nil
	case "project.create", "project.update":
		if r.Project == nil {
			return fmt.Errorf("project is required")
		}
		p := *r.Project
		if !validID(p.ID) || strings.TrimSpace(p.Title) == "" {
			return fmt.Errorf("project needs id and title")
		}
		if r.Action == "project.create" {
			if !NativeProjectID(p.ID) {
				return fmt.Errorf("native project id must be four uppercase ASCII letters")
			}
			if s.IssuedProjectIDs[p.ID] {
				return fmt.Errorf("project id was previously issued")
			}
			p.IDProfile = "native-v1"
		} else {
			p.IDProfile = s.Projects[p.ID].IDProfile
		}
		_, exists := s.Projects[p.ID]
		if (r.Action == "project.create" && exists) || (r.Action == "project.update" && !exists) {
			return fmt.Errorf("project create/update existence mismatch")
		}
		if p.Policy != nil && !supervisor(*s, r.ActorID, p.ID, "") {
			return fmt.Errorf("project policy needs Supervisor authority")
		}
		if exists && s.Projects[p.ID].Policy != nil && p.Policy == nil && !supervisor(*s, r.ActorID, p.ID, "") {
			p.Policy = s.Projects[p.ID].Policy
		}
		s.Projects[p.ID] = p
		return nil
	case "stage.create", "stage.update":
		if r.Stage == nil {
			return fmt.Errorf("stage is required")
		}
		st := *r.Stage
		if !validID(st.ID) || strings.TrimSpace(st.Title) == "" {
			return fmt.Errorf("stage needs id and title")
		}
		if _, ok := s.Projects[st.ProjectID]; !ok {
			return fmt.Errorf("unknown stage project")
		}
		old, exists := s.Stages[st.ID]
		if (r.Action == "stage.create" && exists) || (r.Action == "stage.update" && !exists) {
			return fmt.Errorf("stage create/update existence mismatch")
		}
		if exists && old.ProjectID != st.ProjectID {
			return fmt.Errorf("stage project cannot change")
		}
		if st.Policy != nil && !supervisor(*s, r.ActorID, st.ProjectID, "") {
			return fmt.Errorf("stage policy needs Supervisor authority")
		}
		if exists && st.Policy == nil && !supervisor(*s, r.ActorID, st.ProjectID, "") {
			st.Policy = old.Policy
		}
		s.Stages[st.ID] = st
		return nil
	case "policy.set":
		if !supervisor(*s, r.ActorID, "", "") {
			return fmt.Errorf("store policy needs global Supervisor authority")
		}
		if r.Policy == nil {
			return fmt.Errorf("policy is required")
		}
		s.Policy = overlay(s.Policy, r.Policy)
		if r.AgentCLIs != nil {
			seen := map[string]bool{}
			for _, name := range r.AgentCLIs {
				if strings.TrimSpace(name) == "" || seen[name] {
					return fmt.Errorf("agent_clis must contain distinct nonempty names")
				}
				seen[name] = true
			}
			s.AgentCLIs = append([]string{}, r.AgentCLIs...)
		}
		return nil
	case "ids.migrate":
		return migrateIDs(s, r)
	case "import":
		if !supervisor(*s, r.ActorID, "", "") {
			return fmt.Errorf("import requires global Supervisor authority")
		}
		if r.Snapshot == nil {
			return fmt.Errorf("snapshot is required")
		}
		if len(s.Tasks) > 0 || len(s.Projects) > 0 || len(s.Stages) > 0 {
			return fmt.Errorf("import requires an empty project/task store")
		}
		imported := *r.Snapshot
		imported.Projects = make(map[string]Project, len(r.Snapshot.Projects))
		for id, p := range r.Snapshot.Projects {
			imported.Projects[id] = p
		}
		imported.Tasks = make(map[string]Task, len(r.Snapshot.Tasks))
		for id, t := range r.Snapshot.Tasks {
			imported.Tasks[id] = t
		}
		if imported.SchemaVersion != 1 && imported.SchemaVersion != SchemaVersion {
			return fmt.Errorf("unsupported imported schema")
		}
		for id, t := range imported.Tasks {
			if t.Claim != nil || t.SessionID != "" || len(t.Sessions) > 0 || t.State == "ongoing" {
				return fmt.Errorf("imported live claims/sessions must be converted to inert provenance")
			}
			if t.State == "ready" && len(t.Unresolved) > 0 {
				return fmt.Errorf("unresolved imported tasks must be paused or planning")
			}
			t.IDProfile = "imported-v1"
			imported.Tasks[id] = t
		}
		for id, p := range imported.Projects {
			p.IDProfile = "imported-v1"
			imported.Projects[id] = p
		}
		s.Projects = imported.Projects
		s.Stages = imported.Stages
		s.Tasks = imported.Tasks
		for id, issued := range imported.IssuedTaskIDs {
			if issued {
				s.IssuedTaskIDs[id] = true
			}
		}
		for id, issued := range imported.IssuedProjectIDs {
			if issued {
				s.IssuedProjectIDs[id] = true
			}
		}
		normalize(s)
		return nil
	case "stage.review", "stage.environment":
		stage, ok := s.Stages[r.StageID]
		if !ok {
			return fmt.Errorf("unknown stage")
		}
		if !supervisor(*s, r.ActorID, stage.ProjectID, "") {
			return fmt.Errorf("shared stage closure requires project Supervisor authority")
		}
		if len(r.Evidence) == 0 && strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("shared stage closure needs evidence or a reason")
		}
		if r.Action == "stage.review" && r.Outcome != "passed" && r.Outcome != "changes-requested" {
			return fmt.Errorf("review outcome must be passed or changes-requested")
		}
		members := []string{}
		for id, t := range s.Tasks {
			if t.StageID != stage.ID || t.State == "done" || t.State == "cancelled" {
				continue
			}
			if t.Claim != nil {
				return fmt.Errorf("stage member %s is claimed", id)
			}
			if r.Action == "stage.review" && !t.Submitted {
				return fmt.Errorf("stage member %s has not submitted", id)
			}
			members = append(members, id)
		}
		if len(members) == 0 {
			return fmt.Errorf("stage has no current member tasks")
		}
		sort.Strings(members)
		for _, id := range members {
			t := s.Tasks[id]
			if r.Action == "stage.environment" {
				t.Environment = "passed"
			} else if r.Outcome == "passed" {
				t.Review = "passed"
			} else {
				clearResults(&t)
				t.State = "paused"
				t.WaitReason = r.Reason
			}
			annotate(&t, r)
			t.History = append(t.History, Event{OperationID: r.OperationID, Action: r.Action, ActorID: r.ActorID, TaskID: id, StageID: stage.ID, At: time.Now().UTC().Format(time.RFC3339Nano), Reason: r.Reason, Evidence: r.Evidence, Revision: s.Revision + 1})
			s.Tasks[id] = t
		}
		if r.Action == "stage.environment" {
			stage.Environment = "passed"
		} else {
			stage.Review = r.Outcome
			stage.ReviewedTasks = members
		}
		stage.Evidence = append(stage.Evidence, r.Evidence...)
		s.Stages[stage.ID] = stage
		return nil
	case "task.create":
		if r.Task == nil {
			return fmt.Errorf("task is required")
		}
		t := *r.Task
		if !NativeTaskID(t.ID, t.ProjectID) {
			return fmt.Errorf("native task id must match PROJECT-XXXX or PROJECT-XXXXXX with uppercase hexadecimal suffix")
		}
		if s.IssuedTaskIDs[t.ID] {
			return fmt.Errorf("task id was previously issued")
		}
		t.IDProfile = "native-v1"
		if _, ok := s.Tasks[t.ID]; ok {
			return fmt.Errorf("task already exists")
		}
		if t.State != "" && t.State != "planning" {
			return fmt.Errorf("new tasks start in planning; save all content before making ready")
		}
		if t.Claim != nil || t.Submitted || len(t.Implementers) > 0 || len(t.History) > 0 || len(t.Evidence) > 0 || t.Verification != "" || t.SessionID != "" || len(t.Sessions) > 0 {
			return fmt.Errorf("task.create accepts authored content only; history belongs in import")
		}
		if t.Policy != nil && !supervisor(*s, r.ActorID, t.ProjectID, t.ID) {
			return fmt.Errorf("task policy requires Supervisor authority")
		}
		t.State = "planning"
		s.Tasks[t.ID] = t
		return nil
	case "task.update":
		if r.Task == nil {
			return fmt.Errorf("task is required")
		}
		old, ok := s.Tasks[r.Task.ID]
		if !ok {
			return fmt.Errorf("unknown task")
		}
		if old.State == "done" || old.State == "cancelled" {
			return fmt.Errorf("reopen terminal tasks before editing")
		}
		if old.Claim != nil && old.Claim.ActorID != r.ActorID && !supervisor(*s, r.ActorID, old.ProjectID, old.ID) {
			return fmt.Errorf("another actor holds the task claim")
		}
		t := *r.Task
		if t.ProjectID != old.ProjectID {
			return fmt.Errorf("task project cannot change")
		}
		old.Title = t.Title
		old.Scope = t.Scope
		old.StageID = t.StageID
		old.Steps = t.Steps
		old.AcceptanceCriteria = t.AcceptanceCriteria
		old.Dependencies = t.Dependencies
		if t.Policy != nil {
			if !supervisor(*s, r.ActorID, old.ProjectID, old.ID) {
				return fmt.Errorf("task policy requires Supervisor authority")
			}
			old.Policy = t.Policy
		}
		if len(old.Unresolved) > 0 && len(t.Unresolved) == 0 {
			if !supervisor(*s, r.ActorID, old.ProjectID, old.ID) || strings.TrimSpace(r.Reason) == "" {
				return fmt.Errorf("clearing import issues requires Supervisor authority and an explanation")
			}
		}
		old.Unresolved = t.Unresolved
		if old.Submitted {
			clearResults(&old)
			old.State = "paused"
			old.Claim = nil
			old.WaitReason = "scope changed after submission; recheck required"
		}
		if old.State == "ready" {
			if err := readyContent(old); err != nil {
				return err
			}
		}
		s.Tasks[old.ID] = old
		return nil
	}
	t, ok := s.Tasks[r.TaskID]
	if !ok {
		return fmt.Errorf("unknown task %q", r.TaskID)
	}
	if (t.State == "done" || t.State == "cancelled") && r.Action != "task.note" && r.Action != "task.reopen" {
		return fmt.Errorf("terminal task requires an explicit reopen before mutation")
	}
	isSupervisor := supervisor(*s, r.ActorID, t.ProjectID, t.ID)
	owns := t.Claim != nil && t.Claim.ActorID == r.ActorID
	switch r.Action {
	case "task.ready":
		if t.State != "planning" && t.State != "paused" {
			return fmt.Errorf("ready requires planning or paused state")
		}
		if t.Claim != nil || t.Submitted {
			return fmt.Errorf("cannot ready claimed or submitted work")
		}
		if err := readyContent(t); err != nil {
			return err
		}
		t.State = "ready"
		t.WaitReason = ""
		t.RetryAt = ""
	case "task.claim", "task.resume":
		if t.Claim != nil {
			return fmt.Errorf("task is already claimed")
		}
		role := r.Role
		if role == "" {
			role = "implementer"
		}
		if role != "implementer" && role != "verifier" {
			return fmt.Errorf("claim role must be implementer or verifier")
		}
		session := r.SessionID
		if session == "" && r.Action == "task.resume" {
			session = t.Sessions[r.ActorID]
		}
		if retiredSession(*s, session) {
			return fmt.Errorf("session was retired by an ID migration; use an explicitly new session")
		}
		if strings.TrimSpace(session) == "" {
			return fmt.Errorf("claim needs a session_id")
		}
		// Timed waits apply to implementation resumption and verification dispatch,
		// including explicit claims that would otherwise bypass a verifier's wait.
		if t.RetryAt != "" && (r.Action == "task.resume" || role == "verifier") {
			when, err := time.Parse(time.RFC3339Nano, t.RetryAt)
			if err != nil {
				return fmt.Errorf("retry_at must be RFC3339")
			}
			if time.Now().Before(when) {
				return fmt.Errorf("retry is not due")
			}
		}
		if role == "verifier" {
			if !t.Submitted || (t.State != "waiting" && t.State != "paused") || t.Verification != "pending" {
				return fmt.Errorf("task has no pending verification")
			}
			if !VerificationEnabled(*s, t) {
				return fmt.Errorf("verification is unavailable or disabled")
			}
			if contains(t.Implementers, r.ActorID) && !waived(*s, r.ActorID, t) {
				return fmt.Errorf("implementer cannot verify the same task without a Supervisor waiver")
			}
		} else {
			if r.Action == "task.resume" {
				if t.State != "paused" && t.State != "waiting" {
					return fmt.Errorf("resume requires paused or waiting task")
				}
				if t.Submitted {
					return fmt.Errorf("submitted task needs review changes before implementation resumes")
				}
				if !contains(t.Implementers, r.ActorID) && !isSupervisor {
					return fmt.Errorf("resume requires the recorded implementer or a Supervisor")
				}
				t.State = "ready"
			}
			if reasons := Eligibility(*s, t); len(reasons) > 0 {
				return fmt.Errorf("not eligible: %s", strings.Join(reasons, "; "))
			}
			if err := readyContent(t); err != nil {
				return err
			}
			clearResults(&t)
			t.Implementers = appendUnique(t.Implementers, r.ActorID)
		}
		t.Claim = &Claim{ActorID: r.ActorID, Role: role, SessionID: session}
		t.SessionID = session
		if t.Sessions == nil {
			t.Sessions = map[string]string{}
		}
		t.Sessions[r.ActorID] = session
		t.State = "ongoing"
		t.WaitReason = ""
		t.RetryAt = ""
	case "task.pause":
		if t.State != "ongoing" || (!owns && !isSupervisor) {
			return fmt.Errorf("pause requires the active claimant or Supervisor")
		}
		if strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("pause needs a reason")
		}
		t.State = "paused"
		t.WaitReason = r.Reason
		t.RetryAt = r.RetryAt
		t.Claim = nil
		if r.RetryAt != "" {
			if _, err := time.Parse(time.RFC3339Nano, r.RetryAt); err != nil {
				return fmt.Errorf("retry_at must be RFC3339")
			}
			t.State = "waiting"
		}
	case "task.submit":
		if !owns || t.Claim.Role != "implementer" || t.State != "ongoing" {
			return fmt.Errorf("submit requires the implementation claimant")
		}
		if len(r.Evidence) == 0 {
			return fmt.Errorf("submission needs evidence")
		}
		t.Submitted = true
		t.State = "waiting"
		t.Claim = nil
		if VerificationEnabled(*s, t) {
			t.Verification = "pending"
		} else if enabled(EffectivePolicy(*s, t).Verification) {
			t.Verification = "unavailable"
		} else {
			t.Verification = "skipped"
		}
	case "task.verify":
		if !owns || t.Claim.Role != "verifier" || !t.Submitted {
			return fmt.Errorf("verify requires the verification claimant")
		}
		if r.Outcome != "passed" && r.Outcome != "failed" {
			return fmt.Errorf("verification outcome must be passed or failed")
		}
		if len(r.Evidence) == 0 {
			return fmt.Errorf("verification needs evidence")
		}
		t.Verification = r.Outcome
		t.Claim = nil
		t.State = "waiting"
		if r.Outcome == "failed" {
			t.State = "paused"
			t.Submitted = false
			t.WaitReason = "verification findings require correction"
		}
	case "task.verification.skip":
		if !isSupervisor || strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("verification skip needs Supervisor authority and a reason")
		}
		if !t.Submitted {
			return fmt.Errorf("no submission to skip verification for")
		}
		if t.Claim != nil {
			return fmt.Errorf("release active claim before skipping verification")
		}
		t.Verification = "skipped"
		t.VerificationWaived = true
		t.State = "waiting"
	case "task.review", "task.environment", "task.pr", "task.merge":
		if !isSupervisor && !contains(t.Implementers, r.ActorID) {
			return fmt.Errorf("closure evidence requires an implementer or Supervisor")
		}
		if !t.Submitted || t.Claim != nil {
			return fmt.Errorf("closure step requires unclaimed submitted work")
		}
		if r.Action == "task.review" && !isSupervisor {
			return fmt.Errorf("review decision requires Supervisor authority")
		}
		if len(r.Evidence) == 0 && strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("closure step needs evidence or a reason")
		}
		switch r.Action {
		case "task.review":
			if r.Outcome == "changes-requested" {
				clearResults(&t)
				t.State = "paused"
				t.WaitReason = r.Reason
			} else if r.Outcome == "passed" {
				t.Review = "passed"
			} else {
				return fmt.Errorf("review outcome must be passed or changes-requested")
			}
		case "task.environment":
			t.Environment = "passed"
		case "task.pr":
			t.PR = "passed"
		case "task.merge":
			t.Merge = "passed"
		}
	case "task.complete":
		if !t.Submitted || t.Claim != nil || t.State != "waiting" {
			return fmt.Errorf("complete requires unclaimed submitted work")
		}
		if !contains(t.Implementers, r.ActorID) && !isSupervisor {
			return fmt.Errorf("completion requires an implementer or Supervisor")
		}
		p := EffectivePolicy(*s, t)
		if VerificationEnabled(*s, t) && t.Verification != "passed" && t.Verification != "skipped" {
			return fmt.Errorf("verification is pending or failed")
		}
		if enabled(p.Review) && t.Review != "passed" {
			return fmt.Errorf("review is pending")
		}
		if enabled(p.Environment) && t.Environment != "passed" {
			return fmt.Errorf("environment preparation is pending")
		}
		if enabled(p.PR) && t.PR != "passed" {
			return fmt.Errorf("PR is pending")
		}
		if enabled(p.Merge) && t.Merge != "passed" {
			return fmt.Errorf("merge is pending")
		}
		t.State = "done"
	case "task.cancel":
		if !isSupervisor {
			return fmt.Errorf("cancellation requires Supervisor authority")
		}
		if strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("cancellation needs a reason")
		}
		if t.State == "done" || t.State == "cancelled" {
			return fmt.Errorf("task is already terminal")
		}
		t.State = "cancelled"
		t.Claim = nil
		t.WaitReason = r.Reason
	case "task.reopen":
		if !isSupervisor || strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("reopen needs Supervisor authority and reason")
		}
		if t.State != "done" && t.State != "cancelled" {
			return fmt.Errorf("reopen requires a terminal task")
		}
		clearResults(&t)
		t.State = "planning"
		t.Claim = nil
	case "task.note":
		if strings.TrimSpace(r.Reason) == "" && len(r.Evidence) == 0 {
			return fmt.Errorf("note needs a reason or evidence")
		}
	default:
		return fmt.Errorf("unknown action %q", r.Action)
	}
	annotate(&t, r)
	s.Tasks[t.ID] = t
	return nil
}

// Reconcile derived verification availability after configuration changes without
// pretending that an unavailable verifier passed or dropping an explicit waiver.
func reconcileVerification(s *Snapshot) {
	for id, t := range s.Tasks {
		if !t.Submitted || t.State == "done" || t.State == "cancelled" || t.Claim != nil {
			continue
		}
		if t.Verification == "passed" || t.Verification == "failed" || t.VerificationWaived {
			continue
		}
		if VerificationEnabled(*s, t) {
			t.Verification = "pending"
		} else if enabled(EffectivePolicy(*s, t).Verification) {
			t.Verification = "unavailable"
		} else {
			t.Verification = "skipped"
		}
		s.Tasks[id] = t
	}
}
func normalize(s *Snapshot) {
	if s.Projects == nil {
		s.Projects = map[string]Project{}
	}
	if s.Stages == nil {
		s.Stages = map[string]Stage{}
	}
	if s.Tasks == nil {
		s.Tasks = map[string]Task{}
	}
	if s.Actors == nil {
		s.Actors = map[string]Actor{}
	}
}

// ValidateSnapshot checks persisted format and graph integrity. Explicitly unresolved imported
// records may retain missing/cyclic dependencies while quarantined; they cannot be dispatched.
func ValidateSnapshot(s Snapshot) error {
	if s.SchemaVersion != 1 && s.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported schema version %d", s.SchemaVersion)
	}
	if !validID(s.StoreID) || s.Revision < 0 {
		return fmt.Errorf("invalid store identity/revision")
	}
	for id, p := range s.Projects {
		if id != p.ID || !validID(id) || strings.TrimSpace(p.Title) == "" {
			return fmt.Errorf("invalid project %q", id)
		}
	}
	for id, p := range s.Projects {
		if !validIDProfile(p.IDProfile) || (p.IDProfile == "native-v1" && !NativeProjectID(id)) {
			return fmt.Errorf("invalid project ID profile %q", id)
		}
	}
	for id, st := range s.Stages {
		if id != st.ID || !validID(id) || strings.TrimSpace(st.Title) == "" {
			return fmt.Errorf("invalid stage %q", id)
		}
		if _, ok := s.Projects[st.ProjectID]; !ok {
			return fmt.Errorf("unknown stage project")
		}
	}
	for id, a := range s.Actors {
		if id != a.ID || !validID(id) || (a.Kind != "human" && a.Kind != "agent") {
			return fmt.Errorf("invalid actor %q", id)
		}
	}
	for id, t := range s.Tasks {
		if id != t.ID || !validID(id) || strings.TrimSpace(t.Title) == "" {
			return fmt.Errorf("invalid task %q", id)
		}
		if !validIDProfile(t.IDProfile) || (t.IDProfile == "native-v1" && !NativeTaskID(id, t.ProjectID)) {
			return fmt.Errorf("invalid task ID profile %q", id)
		}
		if _, ok := s.Projects[t.ProjectID]; !ok {
			return fmt.Errorf("unknown project for %s", id)
		}
		if t.StageID != "" {
			st, ok := s.Stages[t.StageID]
			if !ok || st.ProjectID != t.ProjectID {
				return fmt.Errorf("invalid stage for %s", id)
			}
		}
		if !contains([]string{"planning", "ready", "ongoing", "waiting", "paused", "done", "cancelled"}, t.State) {
			return fmt.Errorf("invalid task state for %s", id)
		}
		if len(t.Unresolved) > 0 && (t.State == "ready" || t.State == "ongoing") {
			return fmt.Errorf("unresolved task %s cannot run", id)
		}
		if t.Claim != nil {
			if t.State != "ongoing" || t.Claim.SessionID == "" || (t.Claim.Role != "implementer" && t.Claim.Role != "verifier") {
				return fmt.Errorf("invalid claim for %s", id)
			}
			if _, ok := s.Actors[t.Claim.ActorID]; !ok {
				return fmt.Errorf("unknown claim actor")
			}
		} else if t.State == "ongoing" {
			return fmt.Errorf("ongoing task %s needs a claim", id)
		}
		seen := map[string]bool{}
		for _, dep := range t.Dependencies {
			if seen[dep] {
				return fmt.Errorf("duplicate dependency in %s", id)
			}
			seen[dep] = true
			if _, ok := s.Tasks[dep]; !ok && len(t.Unresolved) == 0 {
				return fmt.Errorf("unknown dependency %s in %s", dep, id)
			}
		}
	}
	if err := validateIDLedger(s); err != nil {
		return err
	}
	marks := map[string]int{}
	var visit func(string, []string) error
	visit = func(id string, path []string) error {
		if marks[id] == 2 {
			return nil
		}
		if marks[id] == 1 {
			start := 0
			for i, p := range path {
				if p == id {
					start = i
					break
				}
			}
			for _, member := range path[start:] {
				if len(s.Tasks[member].Unresolved) == 0 {
					return fmt.Errorf("cyclic dependency involving %s", id)
				}
			}
			return nil
		}
		marks[id] = 1
		t, ok := s.Tasks[id]
		if !ok {
			marks[id] = 2
			return nil
		}
		for _, dep := range t.Dependencies {
			if err := visit(dep, append(path, id)); err != nil {
				return err
			}
		}
		marks[id] = 2
		return nil
	}
	ids := make([]string, 0, len(s.Tasks))
	for id := range s.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := visit(id, nil); err != nil {
			return err
		}
	}
	return nil
}

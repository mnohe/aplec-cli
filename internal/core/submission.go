package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// AuthoredTaskDigest identifies the task content covered by a submission. Workflow
// state, execution bindings, notes and evidence are deliberately excluded.
func AuthoredTaskDigest(t Task) string {
	data, _ := json.Marshal(struct {
		ID, Project, Stage, Title, Scope                string
		Steps, Criteria, Dependencies, Unresolved, Tags []string
		Policy                                          *Policy
	}{t.ID, t.ProjectID, t.StageID, t.Title, t.Scope, t.Steps, t.AcceptanceCriteria, t.Dependencies, t.Unresolved, t.Tags, t.Policy})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// A human Git commit may change authored content without changing workflow
// metadata. Forward decisions must still refer to the retained submission facts.
func submissionFreshness(snapshot Snapshot, receipts []receipt, req Request) error {
	check := false
	switch req.Action {
	case "task.claim", "task.resume":
		check = req.Role == "verifier"
	case "task.verify", "task.verification.skip", "task.environment", "task.pr", "task.merge", "task.complete":
		check = true
	case "task.review", "stage.review":
		check = req.Outcome == "passed"
	case "stage.environment":
		check = true
	}
	if !check {
		return nil
	}
	problems := submissionProblems(snapshot, receipts)
	checkTask := func(task Task) error {
		if reasons := problems[task.ID]; len(reasons) > 0 {
			return fmt.Errorf("%w: task %s %s", ErrInvalid, task.ID, reasons[0])
		}
		return nil
	}
	if req.Action == "stage.review" || req.Action == "stage.environment" {
		for _, task := range snapshot.Tasks {
			if task.StageID == req.StageID && task.State != "done" && task.State != "cancelled" {
				if err := checkTask(task); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if task, exists := snapshot.Tasks[req.TaskID]; exists {
		return checkTask(task)
	}
	return nil
}

// submissionProblems derives display/dispatch diagnostics from the same immutable
// observation. Historical terminal verdicts stay readable and are not relabeled.
func submissionProblems(snapshot Snapshot, receipts []receipt) map[string][]string {
	byID := make(map[string]receipt, len(receipts))
	for _, r := range receipts {
		byID[r.ID] = r
	}
	var problems map[string][]string
	for id, task := range snapshot.Tasks {
		if !task.Submitted || task.State == "done" || task.State == "cancelled" {
			continue
		}
		fresh := false
		for i := len(task.History) - 1; i >= 0; i-- {
			event := task.History[i]
			if event.Action != "task.submit" {
				continue
			}
			r, exists := byID[event.OperationID]
			var result Result
			fresh = exists && json.Unmarshal(r.Result, &result) == nil && result.Action == "task.submit" && result.Revision == event.Revision && result.Task != nil && AuthoredTaskDigest(*result.Task) == AuthoredTaskDigest(task)
			break
		}
		if !fresh {
			if problems == nil {
				problems = map[string][]string{}
			}
			problems[id] = []string{"content changed after submission or its submission baseline is missing; task.update against the current revision and commit, then resubmit and reverify"}
		}
	}
	return problems
}

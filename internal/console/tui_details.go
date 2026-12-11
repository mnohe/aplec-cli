package console

import (
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/tuingo"
)

// Details select Aplec facts; Tuingo owns their formatting and width-dependent layout.
func renderBoardDetails(r Row, snap core.Snapshot, task core.Task) []tuingo.Block {
	color := map[string]string{"ready": "#2e7d32", "ongoing": "#1e5aa8", "waiting": "#8d6e63", "done": "#6a6a6a", "cancelled": "#b23b3b"}[r.State]
	if color == "" {
		color = "#4a4a4a"
	}
	blocks := []tuingo.Block{tuingo.RecordHeader{Label: r.displayID(), Title: task.Title, Foreground: "#ffffff", Background: color}}
	field := func(label, value string) { blocks = append(blocks, tuingo.Fields{{Label: label, Value: value}}) }
	heading := func(label string) { blocks = append(blocks, tuingo.Heading(label+":")) }
	list := func(label string, values []string) {
		heading(label)
		blocks = append(blocks, tuingo.BulletList(values))
	}
	field("State", r.State)
	{
		field("Specification", r.SpecificationState)
		field("Execution", r.ExecutionState)
		field("Outcome", r.Outcome)
		for _, blocker := range r.Blockers {
			field("Blocker "+blocker.ID, blocker.Kind+": "+blocker.Reason)
		}
	}
	if task.Action != nil {
		field("Manual action performed", fmt.Sprint(task.Action.Performed))
		field("Named check", task.Action.Check)
		field("Check outcome", task.Action.CheckStatus)
	}
	if task.Decision != nil {
		heading("Decision")
		blocks = append(blocks, tuingo.Document(task.Decision.Question))
		field("Selected outcome", task.Decision.Selected)
		for _, outcome := range task.Decision.Outcomes {
			list("Outcome "+outcome.Name, outcome.Tasks)
		}
	}
	if r.QueuePosition > 0 {
		field("Queue position", fmt.Sprint(r.QueuePosition))
	} else if r.State != "done" && r.State != "cancelled" {
		field("Queue", "Not queued")
	}
	field("Project", task.Project)
	field("Agent harness", core.SelectedAgentHarness(snap, task))
	field("Execution channel", r.ExecutionKey)
	field("Claim role", r.Role)
	field("Session", r.SessionID)
	field("Verification", task.Verification)
	if task.Branch != "" {
		field("Branch", task.Branch)
	}
	if task.Worktree != "" {
		field("Worktree", task.Worktree)
	}
	if task.Location != "" {
		field("Location", task.Location)
	}
	if r.FinishedAt != "" {
		field("Finished", r.FinishedAt)
	}
	field("Wait reason", r.WaitReason)
	if task.WaitGate != nil {
		field("Wait gate ID", task.WaitGate.ID)
		field("Wait gate", task.WaitGate.Kind+"("+task.WaitGate.Value+")")
	}
	field("Current step", fmt.Sprint(task.CurrentStep))
	field("Retry at", task.RetryAt)
	list("Dependencies", task.Dependencies)
	list("Unresolved issues", task.Unresolved)
	if len(task.Specifications) > 0 {
		heading("Specifications")
		blocks = append(blocks, tuingo.Document(taskSpecificationText(snap, task)))
	}
	if len(task.Specifications) == 0 || task.Scope != "" {
		heading("Scope")
		blocks = append(blocks, tuingo.Document(task.Scope))
	}
	list("Steps", task.Steps)
	if task.Status != "" {
		heading("Status")
		blocks = append(blocks, tuingo.Document(task.Status))
	}
	if task.Notes != "" {
		heading("Notes")
		blocks = append(blocks, tuingo.Document(task.Notes))
	}
	if len(task.Specifications) == 0 || len(task.AcceptanceCriteria) > 0 {
		heading("Acceptance criteria")
	}
	for i, criterion := range task.AcceptanceCriteria {
		mark := " "
		if task.CheckedCriteria[strconv.Itoa(i)] {
			mark = "x"
		}
		blocks = append(blocks, tuingo.Document("- ["+mark+"] "+criterion))
	}
	heading("Evidence")
	for _, evidence := range task.Evidence {
		blocks = append(blocks, tuingo.Document(evidence.Summary))
		field("Reference", evidence.Reference)
		field("Execution channel", evidence.ExecutionKey)
	}
	for _, event := range task.History {
		for _, evidence := range event.Evidence {
			blocks = append(blocks, tuingo.Document(evidence.Summary))
			field("Reference", evidence.Reference)
		}
	}
	if stage, ok := snap.Stages[task.StageID]; ok {
		for _, evidence := range stage.Evidence {
			blocks = append(blocks, tuingo.Document(evidence.Summary))
			field("Reference", evidence.Reference)
		}
	}
	if len(task.History) > 0 {
		heading("History")
		table := tuingo.Table{}
		for _, event := range task.History {
			comment := event.ExecutionKey + ": " + event.Reason
			if event.WaitGate != nil {
				comment += " | " + event.WaitGate.Kind + "(" + event.WaitGate.Value + ") | gate " + event.WaitGate.ID
			}
			table.Rows = append(table.Rows, []string{uiText(event.At), uiText(event.Action), uiText(comment)})
		}
		blocks = append(blocks, table)
	}
	heading("Snapshot")
	path, err := filepath.Abs(r.StorePath)
	if err != nil {
		path = r.StorePath
	}
	field("Store path", filepath.Clean(path))
	field("Store ID", snap.StoreID)
	field("Store revision", fmt.Sprint(snap.Revision))
	field("Authority commit", snap.AuthorityCommit)
	field("Task", task.ID)
	field("Submitted", fmt.Sprint(task.Submitted))
	field("Verification waived", fmt.Sprint(task.VerificationWaived))
	field("Verification available", fmt.Sprint(core.VerificationEnabled(snap, task)))
	p := core.EffectivePolicy(snap, task)
	on := func(v *bool) bool { return v != nil && *v }
	field("Gates enabled", fmt.Sprintf("verification=%t review=%t environment=%t pr=%t merge=%t", on(p.Verification), on(p.Review), on(p.Environment), on(p.PR), on(p.Merge)))
	field("Review", task.Review)
	field("Environment", task.Environment)
	field("PR", task.PR)
	field("Merge", task.Merge)
	field("Stage", task.StageID)
	list("Required resources", task.RequiredResources)
	list("Implementation resources", task.RoleResources["implementer"])
	list("Verification resources", task.RoleResources["verifier"])
	list("Current-step resources", task.StepResources[fmt.Sprint(task.CurrentStep)])
	list("Dispatch reasons", r.DispatchReasons)
	return blocks
}

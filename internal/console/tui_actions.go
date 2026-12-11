package console

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mnohe/aplec/internal/runner"
	"github.com/mnohe/aplec/internal/tasktools"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/tuingo"
)

func (b *cardBoard) detailKeys(key string) []tuingo.Key {
	keys := []tuingo.Key{{Rune: 'o', Label: "Open worktree", Kind: tuingo.KeyStays}, {Rune: 'c', Label: "Open chat", Kind: tuingo.KeyStays},
		{Rune: 's', Label: "Change state", Kind: tuingo.KeyStays}, {Rune: 'n', Label: "Note", Kind: tuingo.KeyStays},
		{Rune: 'e', Label: "Edit details", Kind: tuingo.KeyStays}, {Rune: 't', Label: "Checklist", Kind: tuingo.KeyStays}}
	if len(b.tools.Tools) > 0 {
		keys = append(keys, tuingo.Key{Rune: 'u', Label: "Task tools", Kind: tuingo.KeyStays})
	}
	_, snap, task, err := b.frame.selectedTask(key)
	if err != nil {
		return keys
	}
	if task.Decision != nil && task.State != "done" && task.State != "cancelled" {
		keys = append(keys, tuingo.Key{Rune: 'b', Label: "Choose outcome", Kind: tuingo.KeyStays}, tuingo.Key{Rune: 'f', Label: "Finalize decision", Kind: tuingo.KeyCloses})
	}
	if task.Action != nil && task.State != "done" && task.State != "cancelled" {
		if !task.Action.Performed {
			label := "Continue (performed)"
			if task.Action.Check == "" {
				label = "Close (performed)"
			}
			keys = append(keys, tuingo.Key{Rune: 'y', Label: label, Kind: tuingo.KeyCloses})
		} else if task.Action.Check != "" && task.Action.CheckStatus != "passed" && task.Action.CheckStatus != "waived" {
			keys = append(keys, tuingo.Key{Rune: 'y', Label: "Check again", Kind: tuingo.KeyStays}, tuingo.Key{Rune: 'w', Label: "Waive check", Kind: tuingo.KeyStays})
		}
	}
	if task.WaitGate != nil && task.WaitGate.Kind == "question" {
		keys = append(keys, tuingo.Key{Rune: 'a', Label: "Answer", Kind: tuingo.KeyCloses})
	}
	if task.Submitted && task.Claim == nil {
		if task.Review != "passed" && (task.Action == nil || task.Action.Check == "" || task.Action.CheckStatus == "passed" || task.Action.CheckStatus == "waived") {
			keys = append(keys, tuingo.Key{Rune: 'y', Label: "Accept review", Kind: tuingo.KeyStays})
		}
		keys = append(keys, tuingo.Key{Rune: 'x', Label: "Request changes", Kind: tuingo.KeyStays})
		if task.Verification != "passed" && task.Verification != "skipped" && core.VerificationEnabled(snap, task) {
			keys = append(keys, tuingo.Key{Rune: 'w', Label: "Waive verification", Kind: tuingo.KeyStays})
		}
		if len(core.CompletionReasons(snap, task)) == 0 {
			keys = append(keys, tuingo.Key{Rune: 'd', Label: "Close task", Kind: tuingo.KeyCloses})
		}
	}
	return keys
}

// chooseOperator continues a local operator action without an identity selector.
func (b *cardBoard) chooseOperator(key string, snap core.Snapshot, next func(string)) {
	next("")
}

func (b *cardBoard) operatorAction(key rune) {
	identity := b.detailKey
	r, snap, task, err := b.frame.selectedTask(identity)
	if err != nil {
		return
	}
	b.chooseOperator(identity, snap, func(actor string) {
		req := core.Request{ExecutionKey: actor, TaskID: task.ID, ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit}
		if task.WaitGate != nil {
			req.GateID = task.WaitGate.ID
		}
		switch key {
		case 'a':
			b.showAnswer(identity, r, task, req)
			return
		case 'y':
			if task.Action != nil && !task.Action.Performed {
				req.Action = "task.perform"
			} else if task.Action != nil && task.Action.Check != "" && task.Action.CheckStatus != "passed" && task.Action.CheckStatus != "waived" {
				for _, spec := range b.tools.Tools {
					if spec.Name == task.Action.Check && spec.Kind == "check" {
						b.runTaskTool(identity, r, snap, task, actor, spec)
						return
					}
				}
				b.closeOverlay()
				b.showDetailsFor(identity)
				b.actionNotice = "Configure named task check: " + task.Action.Check
				b.updateStatus()
				return
			} else {
				req.Action, req.Outcome = "task.review", "passed"
			}
		case 'x':
			req.Action, req.Outcome = "task.review", "changes-requested"
		case 'w':
			if task.Action != nil {
				req.Action = "task.action.waive"
			} else {
				req.Action = "task.verification.skip"
			}
		case 'd':
			req.Action = "task.complete"
		case 'n':
			req.Action = "task.note"
		case 's':
			b.stateMenu(identity, r, snap, task, req)
			return
		case 'e':
			b.metadataMenu(identity, r, task, req)
			return
		case 't':
			b.criteriaMenu(identity, r, task, req)
			return
		case 'b', 'f':
			b.decisionMenu(identity, r, task, req, key == 'f')
			return
		case 'u':
			b.toolMenu(identity, r, snap, task, actor)
			return
		default:
			return
		}
		b.actionReason(identity, r, req)
	})
}

func (b *cardBoard) toolMenu(key string, row Row, snap core.Snapshot, task core.Task, actor string) {
	menu := tuingo.NewSelection(func(value string) {
		index, err := strconv.Atoi(value)
		if err != nil || index < 0 || index >= len(b.tools.Tools) {
			return
		}
		b.closeOverlay()
		b.showDetailsFor(key)
		b.runTaskTool(key, row, snap, task, actor, b.tools.Tools[index])
	}, func() { b.closeOverlay(); b.showDetailsFor(key) })
	var options []tuingo.Option
	for i, spec := range b.tools.Tools {
		options = append(options, tuingo.Option{Key: strconv.Itoa(i), Label: spec.Name + " | " + spec.Kind})
	}
	title := "Task tools"
	if len(options) == 0 {
		title = "No task tools configured | Esc returns"
	}
	menu.Show(title, options, "")
	b.mode, b.overlay = "tools", menu
	b.openOverlay(menu)
}

func (b *cardBoard) runTaskTool(key string, row Row, snap core.Snapshot, task core.Task, actor string, spec tasktools.Spec) {
	if b.actionBusy {
		return
	}
	b.actionBusy, b.actionNotice = true, "Running "+spec.Name
	b.updateStatus()
	go func() {
		launch, err := prepareBoardLaunch(b.actionContext, b.tools, BoardTool{Name: spec.Name, Executable: spec.Command.Executable}, "tool", row, snap, task, actor, "")
		if err != nil {
			b.reportTool(toolResult{notice: err.Error(), complete: true})
			return
		}
		spec, err = expandBoardTaskTool(spec, launch.Values)
		if err != nil {
			b.reportTool(toolResult{notice: err.Error(), complete: true})
			return
		}
		observed := tasktools.Observation{StoreID: row.StoreID, Commit: snap.AuthorityCommit, Revision: snap.Revision, Task: task, Directory: launch.Directory}
		result, err := tasktools.RunLiteral(b.actionContext, spec, observed, filepath.Clean(row.StorePath)+".runtime/tool-runs", runner.RunLocalCommand)
		if result.Receipt == "" {
			b.reportTool(toolResult{notice: fmt.Sprint(err), complete: true})
			return
		}
		var operation [16]byte
		if _, err := rand.Read(operation[:]); err != nil {
			b.reportTool(toolResult{notice: err.Error(), complete: true})
			return
		}
		request, mutationErr := tasktools.Mutation(result, actor, hex.EncodeToString(operation[:]))
		if mutationErr != nil {
			b.reportTool(toolResult{notice: mutationErr.Error(), complete: true})
			return
		}
		b.reportTool(toolResult{notice: spec.Name + ": " + result.Status, complete: true, request: &request, row: row, key: key})
	}()
}

func (b *cardBoard) decisionMenu(key string, r Row, task core.Task, req core.Request, final bool) {
	if task.Decision == nil {
		return
	}
	menu := tuingo.NewSelection(func(choice string) {
		req.Action, req.Outcome = "task.decide", choice
		if final {
			req.Action = "task.decide.close"
		}
		b.actionReason(key, r, req)
	}, func() { b.closeOverlay(); b.showDetailsFor(key) })
	var options []tuingo.Option
	for _, outcome := range task.Decision.Outcomes {
		options = append(options, tuingo.Option{Key: outcome.Name, Label: outcome.Name + " | " + strings.Join(outcome.Tasks, ", ")})
	}
	title := "Evaluate decision"
	if final {
		title = "Finalize decision and cancel ruled-out branches"
	}
	menu.Show(title, options, task.Decision.Selected)
	b.mode, b.overlay = "decision", menu
	b.openOverlay(menu)
}

func (b *cardBoard) metadataMenu(key string, r Row, task core.Task, req core.Request) {
	values := map[string]string{"Status": task.Status, "Notes": task.Notes, "Branch": task.Branch, "Worktree": task.Worktree, "Location": task.Location}
	menu := tuingo.NewSelection(func(field string) {
		input := tuingo.Prompt("Edit "+field, func(value string, ok bool) {
			b.closeOverlay()
			b.showDetailsFor(key)
			if !ok {
				return
			}
			metadata := &core.TaskMetadata{}
			switch field {
			case "Status":
				metadata.Status = &value
			case "Notes":
				metadata.Notes = &value
			case "Branch":
				metadata.Branch = &value
			case "Worktree":
				metadata.Worktree = &value
			case "Location":
				metadata.Location = &value
			}
			req.Action, req.Reason, req.Metadata = "task.note", "Updated "+field, metadata
			b.applyOperatorRequest(key, r, req)
		}).SetAllowEmpty(true).SetText(values[field])
		b.mode, b.overlay = "action-input", input
		b.openOverlay(input)
	}, func() { b.closeOverlay(); b.showDetailsFor(key) })
	var options []tuingo.Option
	for _, field := range []string{"Status", "Notes", "Branch", "Worktree", "Location"} {
		options = append(options, tuingo.Option{Key: field, Label: field})
	}
	menu.Show("Edit task details", options, "")
	b.mode, b.overlay = "metadata", menu
	b.openOverlay(menu)
}

func (b *cardBoard) criteriaMenu(key string, r Row, task core.Task, req core.Request) {
	menu := tuingo.NewChecklist(func(value string) {
		i, err := strconv.Atoi(value)
		if err != nil {
			return
		}
		req.Action, req.Reason = "task.note", "Updated acceptance checklist"
		req.Metadata = &core.TaskMetadata{Criterion: &core.CriterionMark{Index: i, Checked: !task.CheckedCriteria[value]}}
		b.closeOverlay()
		b.showDetailsFor(key)
		b.applyOperatorRequest(key, r, req)
	}, func() { b.closeOverlay(); b.showDetailsFor(key) })
	var rows []tuingo.Row
	for i, text := range task.AcceptanceCriteria {
		rows = append(rows, tuingo.Row{Key: strconv.Itoa(i), Label: text})
	}
	menu.Show("Acceptance criteria | Space toggles", rows, task.CheckedCriteria)
	b.mode, b.overlay = "criteria", menu
	b.openOverlay(menu)
}

func (b *cardBoard) actionReason(key string, r Row, req core.Request) {
	prompt := tuingo.Prompt(req.Action+" | answer or reason", func(reason string, ok bool) {
		b.closeOverlay()
		b.showDetailsFor(key)
		if !ok {
			return
		}
		req.Reason = reason
		req.Evidence = []core.Evidence{{Kind: "operator", Summary: reason}}
		confirmation := tuingo.Confirm(fmt.Sprintf("%s on %s?\n%s", req.Action, r.TaskID, reason), func(yes bool) {
			b.closeOverlay()
			b.showDetailsFor(key)
			if yes {
				b.applyOperatorRequest(key, r, req)
			}
		})
		b.mode, b.overlay = "confirm-action", confirmation
		b.openOverlay(confirmation)
	})
	b.mode, b.overlay = "action-input", prompt
	b.openOverlay(prompt)
}

func (b *cardBoard) stateMenu(key string, r Row, snap core.Snapshot, task core.Task, req core.Request) {
	var options []tuingo.Option
	{
		options = workflowStateOptions(snap, task)
		req.ExpectedTaskDigest = core.AuthoredTaskDigest(task)
	}

	menu := tuingo.NewSelection(func(action string) {
		req.Action, req.ResumeState, _ = strings.Cut(action, "|")
		if req.Action == "queue.move" {
			req.First, req.Last = req.ResumeState == "first", req.ResumeState == "last"
			req.ResumeState = ""
		}
		if req.Action == "task.answer" {
			b.closeOverlay()
			b.showDetailsFor(key)
			b.showAnswer(key, r, task, req)
			return
		}
		b.actionReason(key, r, req)
	}, func() { b.closeOverlay(); b.showDetailsFor(key) })
	menu.Show("Change state", options, "")
	b.mode, b.overlay = "state-actions", menu
	b.openOverlay(menu)
}

func workflowStateOptions(snap core.Snapshot, task core.Task) []tuingo.Option {
	var options []tuingo.Option
	add := func(action, label string) { options = append(options, tuingo.Option{Key: action, Label: label}) }
	if core.TaskOutcome(snap, task) != "" {
		if task.Claim == nil {
			add("task.reopen", "Reopen (leave unqueued)")
		}
		return options
	}
	if core.SpecificationStatus(snap, task) == "planning" {
		add("task.planned", "Mark specification planned")
	} else {
		add("task.defer", "Return to planning and withdraw")
		if core.QueuePosition(snap, task.ID) == 0 {
			add("queue.add", "Add to queue")
		}
	}
	if core.QueuePosition(snap, task.ID) > 0 {
		add("queue.remove", "Remove from queue and stop")
		add("queue.move|first", "Move to queue head")
		add("queue.move|last", "Move to queue tail")
	}
	add("task.cancel", "Cancel")
	if len(core.CompletionReasons(snap, task)) == 0 {
		add("task.complete", "Close task")
	}
	return options
}

// applyOperatorRequest publishes against the exact displayed authority. It never
// refreshes the observation and retries an action against unseen task contents.
func (b *cardBoard) applyOperatorRequest(key string, row Row, req core.Request) {
	if b.actionBusy {
		return
	}
	b.actionBusy = true
	b.actionNotice = "Applying " + req.Action
	b.updateStatus()
	go func() {
		var id [16]byte
		_, err := rand.Read(id[:])
		req.OperationID = hex.EncodeToString(id[:])
		if err == nil {
			var observed core.Snapshot
			observed, err = core.ReadSnapshot(row.StorePath)
			if err == nil && observed.StoreID != row.StoreID {
				err = fmt.Errorf("the displayed datastore has been replaced")
			}
		}
		if err == nil {
			var store *core.Store
			store, err = core.Open(row.StorePath)
			if err == nil {
				_, err = store.Apply(req)
				_ = store.Close()
			}
		}
		result := toolResult{complete: true, notice: req.Action + " recorded for " + row.TaskID}
		if err != nil {
			result.notice = "Action failed: " + err.Error()
		} else {
			if req.Action == "task.answer" {
				result.answerDraftKey = tuple(key, req.GateID)
			}
			if req.Action == "task.complete" || req.Action == "task.cancel" || req.Action == "task.answer" || req.Action == "task.decide.close" {
				result.closeKey = key
			}
			select {
			case b.refresh <- struct{}{}:
			default:
			}
		}
		b.reportTool(result)
	}()
}

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Sync pushes the observed revision without force. If another clone is ahead,
// adopt its validated snapshot only when local history is a direct ancestor.
func (s *Store) Sync(ctx context.Context) error {
	local, err := gitText(context.Background(), s.path, "rev-parse", "--verify", AuthorityRef)
	if err != nil {
		return err
	}
	remote, _ := gitText(context.Background(), s.path, "config", "--get", "branch.aplec.remote")
	if remote == "" {
		remote = "origin"
	}
	target, _ := gitText(context.Background(), s.path, "config", "--get", "branch.aplec.merge")
	if target == "" {
		target = AuthorityRef
	}
	if remote == "." || strings.HasPrefix(remote, "-") || !strings.HasPrefix(target, "refs/heads/") {
		return fmt.Errorf("invalid datastore upstream")
	}
	if _, err = gitText(context.Background(), s.path, "remote", "get-url", remote); err != nil {
		return fmt.Errorf("no configured datastore upstream")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	env := []string{"GIT_TERMINAL_PROMPT=0", "SSH_ASKPASS_REQUIRE=never", "GCM_INTERACTIVE=never"}
	localTag, tagErr := (authorityReader{}).reconciliationTag(ctx, s.path)
	if tagErr != nil {
		return tagErr
	}
	if err = pushSpecificationRefs(ctx, s.path, remote, target, local, localTag, env); err == nil {
		return nil
	}
	// Fetch into a unique ref so concurrent scans never read another scan's result.
	ref := "refs/aplec/sync/" + newID()
	upstreamTag, fetchErr := fetchSpecificationRefs(ctx, s.path, remote, target, ref, env)
	if fetchErr != nil {
		return err
	}
	defer gitRun(context.Background(), s.path, gitOptions{}, "update-ref", "-d", ref)
	defer gitRun(context.Background(), s.path, gitOptions{}, "update-ref", "-d", ref+"-reconciled")
	tip, readErr := gitText(context.Background(), s.path, "rev-parse", ref)
	if readErr != nil {
		return readErr
	}
	if tip == local && upstreamTag == localTag {
		return nil
	}
	// Isolated dispatch proposals can lose a race without losing work. Preserve
	// their commits before following the winner; worker handoffs remain durable.
	rejectedRef := ""
	if _, e := gitRun(context.Background(), s.path, gitOptions{}, "merge-base", "--is-ancestor", local, tip); e != nil {
		if _, ahead := gitRun(context.Background(), s.path, gitOptions{}, "merge-base", "--is-ancestor", tip, local); ahead == nil {
			return err
		}
		subject, _ := gitText(context.Background(), s.path, "log", "-1", "--format=%s", local)
		if _, e = gitRun(context.Background(), s.path, gitOptions{}, "merge-base", "--is-ancestor", local+"^", tip); e != nil {
			return fmt.Errorf("push pending at %s: %w", local, err)
		}
		switch storeCommitAction(subject) {
		case "task.claim", "task.resume":
			rejectedRef = "refs/aplec/rejected-claims/" + local
		case "task.wait":
			if exactDispatchWait(ctx, s.path, local) {
				rejectedRef = "refs/aplec/rejected-schedules/" + local
			}
		case "resource.observe":
			if exactProbeObservation(ctx, s.path, local) {
				rejectedRef = "refs/aplec/rejected-observations/" + local
			}
		}
		if rejectedRef == "" {
			return fmt.Errorf("push pending at %s: %w", local, err)
		}
	}
	files, readErr := readTree(context.Background(), s.path, tip)
	if readErr != nil {
		return readErr
	}
	snap, _, readErr := decodeFiles(files, func(candidate *Snapshot) error {
		return (authorityReader{}).hydrateSpecifications(ctx, s.path, tip, files, candidate)
	})
	if readErr != nil {
		return readErr
	}
	if snap.StoreID != s.storeID || snap.ProductID != s.productID {
		return fmt.Errorf("remote datastore identity changed")
	}
	{
		lock, lockErr := lockEditableCheckout(s.path)
		if lockErr != nil {
			return lockErr
		}
		defer lock.Close()
		// A remote fast-forward cannot silently turn untouched parts of a
		// dirty authored file into reversions of the remote specification.
		if _, e := gitRun(context.Background(), s.path, gitOptions{}, "diff", "--quiet", local, "--"); e != nil {
			return fmt.Errorf("remote update conflicts with editable checkout; preserve and reconcile authored changes before following upstream")
		}
	}
	if rejectedRef != "" {
		if _, e := gitRun(context.Background(), s.path, gitOptions{}, "update-ref", rejectedRef, local); e != nil {
			return e
		}
	}
	if err = publishSyncedRefs(s.path, tip, local, upstreamTag, localTag); err != nil {
		return err
	}
	materialize(s.path, local, tip)
	if rejectedRef != "" {
		if strings.HasPrefix(rejectedRef, "refs/aplec/rejected-observations/") {
			return fmt.Errorf("%w: resource probe proposal superseded by upstream; retained at %s", ErrStale, rejectedRef)
		}
		return fmt.Errorf("%w: dispatch superseded by upstream; retained at %s", ErrStale, rejectedRef)
	}
	return nil
}

// exactProbeObservation permits following a competing authority only for one
// renewable observation, with the original probe marker proven by its receipt.
// It must reproduce the complete Git tree, including opaque files and receipts.
func exactProbeObservation(ctx context.Context, root, commit string) bool {
	line, err := gitText(ctx, root, "rev-list", "--parents", "-n1", commit)
	parents := strings.Fields(line)
	if err != nil || len(parents) != 2 {
		return false
	}
	parent := parents[1]
	currentFiles, err := readTree(ctx, root, commit)
	if err != nil {
		return false
	}
	current, receipts, err := decodeFiles(currentFiles, func(s *Snapshot) error {
		return (authorityReader{}).hydrateSpecifications(ctx, root, commit, currentFiles, s)
	})
	if err != nil || len(current.History) == 0 {
		return false
	}
	event := current.History[len(current.History)-1]
	if event.Action != "resource.observe" || event.Revision != current.Revision {
		return false
	}
	parentFiles, err := readTree(ctx, root, parent)
	if err != nil {
		return false
	}
	before, priorReceipts, err := decodeFiles(parentFiles, func(s *Snapshot) error {
		return (authorityReader{}).hydrateSpecifications(ctx, root, parents[1], parentFiles, s)
	})
	if err != nil || len(receipts) != len(priorReceipts)+1 || len(current.Resources) != len(before.Resources) || !reflect.DeepEqual(current.Tasks, before.Tasks) {
		return false
	}
	var recorded Result
	for _, entry := range receipts {
		if entry.ID == event.OperationID {
			if json.Unmarshal(entry.Result, &recorded) != nil {
				return false
			}
			break
		}
	}
	if recorded.Resource == nil || recorded.Resource.Observation == nil || recorded.Action != event.Action || recorded.Revision != event.Revision {
		return false
	}
	resource := *recorded.Resource
	if old, ok := before.Resources[resource.Name]; !ok || reflect.DeepEqual(old, resource) || !reflect.DeepEqual(current.Resources[resource.Name], resource) {
		return false
	}
	observation := *resource.Observation
	observation.Evidence = slices.Clone(observation.Evidence)
	for i := range observation.Evidence {
		// The core stamps these fields on accepted resource evidence. Runner
		// probe requests leave them blank and the receipt proves that form.
		observation.Evidence[i].ExecutionKey = ""
		observation.Evidence[i].At = ""
	}
	resource.Observation = &observation
	req := Request{Probe: true, Action: event.Action, OperationID: event.OperationID, ExecutionKey: event.ExecutionKey,
		ExpectedRevision: &before.Revision, ExpectedCommit: parent, Reason: event.Reason, Resource: &resource}
	digest, err := requestDigest(req)
	if err != nil {
		return false
	}
	if _, found, err := replayReceipt(receipts, req.OperationID, digest); !found || err != nil {
		return false
	}
	result, err := evaluateAt(&before, req, nil, nil, event.At)
	if err != nil {
		return false
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return false
	}
	expectedReceipts := append(priorReceipts, receipt{ID: req.OperationID, Digest: digest, Result: raw})
	expected, err := renderFiles(before, expectedReceipts, parentFiles)
	return err == nil && reflect.DeepEqual(expected, currentFiles)
}

// exactDispatchWait reproduces the scheduler's request against its actual
// parent. Comparing the complete trees protects authored prose, opaque files,
// other receipts and worker handoffs even when a commit uses the same subject.
func exactDispatchWait(ctx context.Context, root, commit string) bool {
	return exactScheduledProposal(ctx, root, commit, "task.wait")
}

func exactScheduledProposal(ctx context.Context, root, commit, action string) bool {
	line, err := gitText(ctx, root, "rev-list", "--parents", "-n1", commit)
	parents := strings.Fields(line)
	if err != nil || len(parents) != 2 {
		return false
	}
	parent := parents[1]
	currentFiles, err := readTree(ctx, root, commit)
	if err != nil {
		return false
	}
	current, receipts, err := decodeFiles(currentFiles, func(s *Snapshot) error {
		return (authorityReader{}).hydrateSpecifications(ctx, root, commit, currentFiles, s)
	})
	if err != nil || len(current.History) == 0 {
		return false
	}
	event := current.History[len(current.History)-1]
	if event.Action != action || event.Revision != current.Revision {
		return false
	}
	parentFiles, err := readTree(ctx, root, parent)
	if err != nil {
		return false
	}
	before, priorReceipts, err := decodeFiles(parentFiles, func(s *Snapshot) error {
		return (authorityReader{}).hydrateSpecifications(ctx, root, parent, parentFiles, s)
	})
	if err != nil || len(receipts) != len(priorReceipts)+1 {
		return false
	}
	req := Request{Schedule: true, Action: action, OperationID: event.OperationID, ExecutionKey: event.ExecutionKey, ExpectedRevision: &before.Revision, ExpectedCommit: parent, Reason: event.Reason}
	roles := []string{""}
	switch action {
	case "task.wait":
		gate := event.WaitGate
		if gate == nil || gate.Kind != "resource" || gate.ID != event.OperationID {
			return false
		}
		task := before.Tasks[event.TaskID]
		isRole := gate.Value == "implementer" || gate.Value == "verifier"
		isWorkspace := strings.HasPrefix(gate.Value, "workspace:")
		dependency, isDependency := strings.CutPrefix(gate.Value, "dependency:")
		queueWait := gate.Value == QueueWaitResource && before.Queue != nil && QueuePosition(before, task.ID) == 0
		if !isRole && !isWorkspace && !queueWait && gate.Value != QueueFocusResource(before, task) && !(isDependency && (contains(task.Dependencies, dependency) || contains(VerificationAdmissionDependencies(before, task), dependency))) && !contains(TaskResourceChecks(task), gate.Value) {
			return false
		}
		req.TaskID, req.WaitGate = event.TaskID, &WaitGate{Kind: "resource", Value: gate.Value}
		roles = []string{"implementer", "verifier"}
	default:
		return false
	}
	// The receipt digest binds the exact role and the explicit scheduler marker.
	for _, role := range roles {
		req.Role = role
		digest, err := requestDigest(req)
		if err != nil {
			return false
		}
		if _, found, err := replayReceipt(receipts, req.OperationID, digest); !found || err != nil {
			continue
		}
		result, err := evaluateAt(&before, req, nil, nil, event.At)
		if err != nil {
			return false
		}
		raw, err := json.Marshal(result)
		if err != nil {
			return false
		}
		expectedReceipts := append(priorReceipts, receipt{ID: req.OperationID, Digest: digest, Result: raw})
		expected, err := renderFiles(before, expectedReceipts, parentFiles)
		return err == nil && reflect.DeepEqual(expected, currentFiles)
	}
	return false
}

// RequiresPublication reports whether dispatch must first confirm the datastore
// upstream. A local Git authority needs no remote; a configured remote must be
// confirmed before dispatch, including when credentials or connectivity fail.
func (s *Store) RequiresPublication() bool {
	names, err := gitText(context.Background(), s.path, "remote")
	return err != nil || names != ""
}

func (s *Store) publishResult(result Result, product string) (Result, error) {
	if !s.RequiresPublication() {
		return result, nil
	}
	if err := s.Sync(context.Background()); err != nil {
		if errors.Is(err, ErrStale) {
			return result, err
		}
		result.PushPending = true
		result.Warnings = append(result.Warnings, "committed locally, push pending: "+err.Error())
	}
	return result, nil
}

package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func closeResourceLocks(locks []*os.File) {
	for _, lock := range locks {
		_ = lock.Close()
	}
}

func resourceLockPath(c Config, st *storeRun, resource string) string {
	directory := c.ResourceDirectory
	if directory == "" {
		directory = filepath.Join(st.stateDir, "resources")
	}
	key := sha256.Sum256([]byte(resource))
	return filepath.Join(directory, hex.EncodeToString(key[:])+".lock")
}

// acquireTaskResources holds physical resource ownership through process-tree
// shutdown, including the interval after a worker publishes a wait handoff. Set
// ResourceDirectory to the same directory for cooperating stores and clones.
func acquireTaskResources(c Config, st *storeRun, task core.Task) ([]*os.File, string, error) {
	locks, _, unavailable, err := acquireTaskLeases(c, st, task)
	return locks, unavailable, err
}

func resourceSlotPath(c Config, st *storeRun, resource string, slot int) string {
	path := resourceLockPath(c, st, resource)
	if slot > 0 {
		path += fmt.Sprintf(".slot-%04d", slot)
	}
	return path
}

type resourceCapacityContract struct {
	Name     string `json:"name"`
	Capacity int    `json:"capacity"`
}

func readResourceCapacity(base, resource string) (int, bool, error) {
	raw, err := os.ReadFile(base + ".capacity.json")
	if os.IsNotExist(err) {
		return 1, false, nil // Legacy runners had only slot zero.
	}
	if err != nil {
		return 0, false, err
	}
	var contract resourceCapacityContract
	if err := json.Unmarshal(raw, &contract); err != nil || contract.Name != resource ||
		contract.Capacity < 1 || contract.Capacity > 1024 {
		return 0, false, fmt.Errorf("invalid physical resource capacity contract for %s", resource)
	}
	return contract.Capacity, true, nil
}

// acquireResourceSlot serializes pool reconfiguration in the shared lease
// directory. A capacity change cannot take effect while an old slot is owned,
// even if its worker has already released its logical task claim. Stores with
// conflicting declarations therefore wait for quiescence rather than silently
// oversubscribing the same physical resource.
func acquireResourceSlot(c Config, st *storeRun, resource string, capacity int) (*os.File, int, error) {
	base := resourceLockPath(c, st, resource)
	guard, err := acquireLock(base + ".capacity-lock")
	if err != nil {
		if lockContended(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	defer guard.Close()
	previous, found, err := readResourceCapacity(base, resource)
	if err != nil {
		return nil, 0, err
	}
	if capacity < 1 || capacity > 1024 {
		return nil, 0, fmt.Errorf("invalid resource capacity %d", capacity)
	}
	if !found || previous != capacity {
		var transition []*os.File
		defer func() { closeResourceLocks(transition) }()
		for slot := 0; slot < max(previous, capacity); slot++ {
			lock, err := acquireLock(resourceSlotPath(c, st, resource, slot))
			if err != nil {
				if lockContended(err) {
					return nil, 0, nil
				}
				return nil, 0, err
			}
			transition = append(transition, lock)
			ready, err := operationSlotReady(resourceSlotPath(c, st, resource, slot))
			if err != nil {
				return nil, 0, err
			}
			if !ready {
				return nil, 0, nil
			}
		}
		if err := atomicJSON(base+".capacity.json", resourceCapacityContract{Name: resource, Capacity: capacity}); err != nil {
			return nil, 0, err
		}
		closeResourceLocks(transition)
		transition = nil
	}
	for slot := 0; slot < capacity; slot++ {
		lock, err := acquireLock(resourceSlotPath(c, st, resource, slot))
		if err == nil {
			ready, inspectErr := operationSlotReady(resourceSlotPath(c, st, resource, slot))
			if inspectErr != nil {
				lock.Close()
				return nil, 0, inspectErr
			}
			if ready {
				return lock, slot, nil
			}
			lock.Close()
			continue
		}
		if !lockContended(err) {
			return nil, 0, err
		}
	}
	return nil, 0, nil
}

func acquireTaskLeases(c Config, st *storeRun, task core.Task) ([]*os.File, map[string]int, string, error) {
	var locks []*os.File
	slots := map[string]int{}
	var snapshot core.Snapshot
	if st.store != nil {
		var err error
		snapshot, err = st.store.Snapshot()
		if err != nil {
			return nil, nil, "", err
		}
	}
	if unavailable, err := checkAdmissionLeases(c, st, snapshot, task); err != nil || unavailable != "" {
		return nil, nil, unavailable, err
	}
	resources := core.TaskResources(task)
	sort.Strings(resources)
	for _, resource := range resources {
		if st.store != nil {
			if err := ensureResourceAuthority(c, st.path, snapshot, resource); err != nil {
				closeResourceLocks(locks)
				return nil, nil, "", err
			}
		}
		if core.ResourceAvailability(snapshot, resource, time.Now()) != "" {
			closeResourceLocks(locks)
			return nil, nil, resource, nil
		}
		path := resourceSlotPath(c, st, resource, 0)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			closeResourceLocks(locks)
			return nil, nil, "", err
		}
		lock, slot, err := acquireResourceSlot(c, st, resource, core.ResourceCapacity(snapshot, resource))
		if err != nil {
			closeResourceLocks(locks)
			return nil, nil, "", fmt.Errorf("acquire resource %s: %w", resource, err)
		}
		if lock == nil {
			closeResourceLocks(locks)
			return nil, nil, resource, nil
		}
		locks = append(locks, lock)
		slots[resource] = slot
	}
	return locks, slots, "", nil
}

// Admission declarations test current availability without holding the lease
// while the worker performs unrelated preparation. The actual command uses
// RunResourceOperation to acquire its own scoped lease, closing the use race.
func checkAdmissionLeases(c Config, st *storeRun, snapshot core.Snapshot, task core.Task) (string, error) {
	role := roleForTask(snapshot, task)
	if task.Claim != nil {
		role = task.Claim.Role
	}
	names := core.AdmissionResourcesForRole(task, role)
	if task.WaitGate != nil && task.WaitGate.Kind == "resource" && task.WaitGate.Operation {
		names = append(names, task.WaitGate.Value)
	}
	if len(names) == 0 {
		return "", nil
	}
	if c.ResourceDirectory == "" {
		return "", fmt.Errorf("admission resources require a shared resource_directory for operation leases")
	}
	sort.Strings(names)
	for _, name := range names {
		if st.store != nil {
			if err := ensureResourceAuthority(c, st.path, snapshot, name); err != nil {
				return "", err
			}
		}
		if core.ResourceAvailability(snapshot, name, time.Now()) != "" {
			return name, nil
		}
		if err := os.MkdirAll(filepath.Dir(resourceLockPath(c, st, name)), 0700); err != nil {
			return "", err
		}
		lock, _, err := acquireResourceSlot(c, st, name, core.ResourceCapacity(snapshot, name))
		if err != nil {
			return "", err
		}
		if lock == nil {
			return name, nil
		}
		lock.Close()
	}
	return "", nil
}

func waitForResource(st *storeRun, snap core.Snapshot, task core.Task, cmd Command, resource string) error {
	if task.State != "ready" || task.Claim != nil {
		return nil
	}
	_, err := st.store.Apply(core.Request{
		OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit,
		Action: "task.wait", ExecutionKey: cmd.ExecutionKey, TaskID: task.ID, Role: cmd.Role, Schedule: true,
		Reason:   "Scheduler cannot dispatch the next task step",
		WaitGate: &core.WaitGate{Kind: "resource", Value: resource},
	})
	if errors.Is(err, core.ErrStale) || errors.Is(err, core.ErrInvalid) {
		return nil
	}
	return err
}

func roleForTask(snap core.Snapshot, task core.Task) string {
	if task.Submitted && task.Verification == "pending" && core.VerificationEnabled(snap, task) {
		return "verifier"
	}
	return "implementer"
}

func commandForTask(c Config, st *storeRun, task core.Task, role string) *Command {
	for _, cmd := range retainedCommands(c.Commands, task) {
		if cmd.Store == st.path && cmd.MatchesComponent(task.Component) && (cmd.Project == "" || cmd.Project == task.Project) && cmd.Role == role {
			return &cmd
		}
	}
	return nil
}

// dispatchableWait checks only resource gates. Question and parked gates always
// require their explicit, guarded resolution operation; prose is never parsed.
func dispatchableWait(snap core.Snapshot, task core.Task, cmd Command) bool {
	if snap.Queue != nil && core.QueuePosition(snap, task.ID) == 0 {
		return false
	}
	if core.QueueFocusReason(snap, task) != "" {
		return false
	}
	gate := task.WaitGate
	if gate == nil || gate.Kind != "resource" {
		return false
	}
	if task.RetryAt != "" {
		due, err := time.Parse(time.RFC3339Nano, task.RetryAt)
		if err != nil || time.Now().Before(due) {
			return false
		}
	}
	role := cmd.Role
	if task.Submitted {
		role = "verifier"
	}
	if dependency, ok := strings.CutPrefix(gate.Value, "dependency:"); ok {
		if len(core.DependencyGateReasons(snap, task, dependency, role)) != 0 {
			return false
		}
	} else if len(core.DependencyReasonsForRole(snap, task, role)) != 0 {
		return false
	}
	if gate.Value == "implementer" || gate.Value == "verifier" {
		return gate.Value == cmd.Role
	}
	if strings.HasPrefix(gate.Value, "workspace:") {
		return strings.TrimPrefix(gate.Value, "workspace:") == cmd.Directory
	}
	return core.UnavailableResource(snap, task) == ""
}

func unresolvedDispatchResource(snap core.Snapshot, task core.Task) string {
	if resource := core.QueueFocusResource(snap, task); resource != "" {
		return resource
	}
	if snap.Queue != nil && core.QueuePosition(snap, task.ID) == 0 {
		return core.QueueWaitResource
	}
	role := "implementer"
	if task.Submitted {
		role = "verifier"
	}
	dependencies := append([]string(nil), task.Dependencies...)
	if role == "verifier" {
		dependencies = append(dependencies, core.VerificationAdmissionDependencies(snap, task)...)
	}
	for _, dependency := range dependencies {
		if core.DependencyReasonForRole(snap, task, dependency, role) != "" {
			return "dependency:" + dependency
		}
	}
	return core.UnavailableResource(snap, task)
}

func readyWaitReason(c Config, st *storeRun, snap core.Snapshot, task core.Task, occupied map[string]bool, count int) (Command, string, bool) {
	role := roleForTask(snap, task)
	cmd := commandForTask(c, st, task, role)
	if cmd == nil {
		resource := role
		if focus := core.QueueFocusResource(snap, task); focus != "" {
			resource = focus
		} else if snap.Queue != nil && core.QueuePosition(snap, task.ID) == 0 {
			resource = core.QueueWaitResource
		}
		// A project with only the opposite phase configured can still record why
		// it cannot continue. A synchronization-only registry has no actor under
		// whose authority it could safely mutate tasks.
		if c.CoordinatorKey != "" {
			return Command{Store: st.path, ExecutionKey: c.CoordinatorKey, Project: task.Project, Role: role}, resource, true
		}
		for _, candidate := range c.Commands {
			if candidate.Store == st.path {
				return candidate, resource, true
			}
		}
		return Command{}, "", false
	}
	if resource := unresolvedDispatchResource(snap, task); resource != "" {
		return *cmd, resource, true
	}
	if count >= c.MaxWorkers {
		return *cmd, role, true
	}
	if occupied[cmd.Directory] {
		return *cmd, "workspace:" + cmd.Directory, true
	}
	return *cmd, "", true
}

func schedulerDiagnostic(st *storeRun, task core.Task) error {
	return fmt.Errorf("%s / %s / %s: ready task has no configured scheduler actor or worker command; configure scheduler_actor with a registered actor before the daemon can complete a scan", st.path, task.Project, task.ID)
}

func executionRevoked(task core.Task, session *Session) bool {
	if task.State == "cancelled" || task.Outcome == "cancelled" || (task.WaitGate != nil && task.WaitGate.Kind == "parked") {
		return true
	}
	if task.Claim != nil {
		return task.Claim.Retired || !matching(task, session)
	}
	// An authored edit can clear an active verifier claim. A later plan edit
	// can also follow a self-issued result that is still publishing. Keep the
	// latter process alive to finish publishing and writing its outcome journal.
	externalEdit, cooperativeExit := false, false
	for i := len(task.History) - 1; i >= 0; i-- {
		event := task.History[i]
		external := event.ExecutionKey != "" && event.ExecutionKey != session.ExecutionKey
		if task.WaitGate != nil && event.OperationID == task.WaitGate.ID && external {
			return true
		}
		if event.Revision <= session.ClaimRevision {
			continue
		}
		switch event.Action {
		case "queue.remove", "task.cancel", "task.park", "task.reopen", "task.rework", "task.reverify", "task.claim", "task.resume":
			return true
		case "task.wait", "task.pause", "task.release":
			if external {
				return true
			}
			cooperativeExit = cooperativeExit || event.ExecutionKey == session.ExecutionKey
		case "task.submit", "task.verify":
			cooperativeExit = cooperativeExit || event.ExecutionKey == session.ExecutionKey
		case "task.step":
			cooperativeExit = cooperativeExit || (event.ExecutionKey == session.ExecutionKey && event.WaitGate != nil && event.WaitGate.ID == event.OperationID)
		case "task.update":
			externalEdit = externalEdit || external
		}
	}
	return externalEdit && !cooperativeExit
}

func readyQuestion(snap core.Snapshot, task core.Task) string {
	if snap.Queue != nil && core.QueuePosition(snap, task.ID) == 0 {
		return ""
	}
	if core.QueueFocusReason(snap, task) != "" {
		return ""
	}
	role := "implementer"
	if task.Submitted {
		role = "verifier"
	}
	if core.StaleDependencyVerification(snap, task) != "" || len(core.DependencyReasonsForRole(snap, task, role)) > 0 {
		return ""
	}
	if reasons := snap.TaskProblems[task.ID]; len(reasons) > 0 {
		return "Can the recorded task content be reconciled with its submission: " + strings.Join(reasons, "; ") + "?"
	}
	if task.Submitted {
		if task.Verification == "pending" && core.VerificationEnabled(snap, task) {
			return ""
		}
		if _, question := core.NextPolicyQuestion(snap, task); question != "" {
			return question
		}
		if reasons := core.CompletionReasons(snap, task); len(reasons) > 0 {
			return "Has the required completion evidence been recorded: " + strings.Join(reasons, "; ") + "?"
		}
		return ""
	}
	if len(task.Unresolved) > 0 {
		return "Can the recorded unresolved requirements be resolved: " + strings.Join(task.Unresolved, "; ") + "?"
	}
	if reasons := core.Eligibility(snap, task); len(reasons) > 0 && unresolvedDispatchResource(snap, task) == "" {
		return "Can the task handoff be corrected: " + strings.Join(reasons, "; ") + "?"
	}
	return ""
}

func waitForQuestion(st *storeRun, snap core.Snapshot, task core.Task, cmd Command, question string) error {
	_, err := st.store.Apply(core.Request{OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Action: "task.wait", ExecutionKey: cmd.ExecutionKey, TaskID: task.ID, Reason: "Scheduler needs a recorded human decision or result", WaitGate: &core.WaitGate{Kind: "question", Value: question}})
	if errors.Is(err, core.ErrStale) {
		return nil
	}
	return err
}

// Recovered live/uncertain workers continue to hold their resource envelope.
// These locks supplement the store's claims, which may already contain a wait
// requested by the worker before it has finished stopping.
func retainRecoveredResources(c Config, stores []*storeRun, running map[string]*worker, retained map[string]*os.File) error {
	type slotOwner struct {
		store     *storeRun
		sessionID string
		resource  string
		slot      int
	}
	occupied, owned := map[string]slotOwner{}, map[string]bool{}
	register := func(store *storeRun, session *Session, running bool) error {
		for _, resource := range session.Resources {
			slot, recorded := session.ResourceSlots[resource]
			if (session.ResourceSlots != nil && !recorded) || slot < 0 || slot >= 1024 {
				return fmt.Errorf("invalid retained resource slot for session %s", session.SessionID)
			}
			path := resourceSlotPath(c, store, resource, slot)
			if session.ResourceDirectory != "" && filepath.Clean(session.ResourceDirectory) != filepath.Dir(path) {
				return fmt.Errorf("live or uncertain session %s requires its original resource directory %s", session.SessionID, session.ResourceDirectory)
			}
			owner := slotOwner{store: store, sessionID: session.SessionID, resource: resource, slot: slot}
			if prior, exists := occupied[path]; exists && prior != owner {
				return fmt.Errorf("resource %s slot %d has ambiguous ownership across %s / %s and %s / %s",
					resource, slot, prior.store.path, prior.sessionID, store.path, session.SessionID)
			}
			occupied[path] = owner
			if running {
				owned[path] = true
			}
		}
		return nil
	}
	for _, worker := range running {
		if err := register(worker.store, worker.session, true); err != nil {
			return err
		}
	}
	for _, store := range stores {
		for _, session := range store.sessions {
			if session.Status != "uncertain" && !((session.Status == "running" || session.Status == "stalled") && sessionAlive(session)) {
				continue
			}
			if err := register(store, session, false); err != nil {
				return err
			}
		}
	}
	for path, lock := range retained {
		if _, active := occupied[path]; !active {
			lock.Close()
			delete(retained, path)
		}
	}
	for path, owner := range occupied {
		if owned[path] || retained[path] != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		lock, err := recoverResourceSlot(c, owner.store, owner.resource, owner.slot)
		if err != nil {
			return fmt.Errorf("cannot retain resource %s slot %d for session %s: %w", owner.resource, owner.slot, owner.sessionID, err)
		}
		retained[path] = lock
	}
	return nil
}

func recoverResourceSlot(c Config, store *storeRun, resource string, slot int) (*os.File, error) {
	base := resourceLockPath(c, store, resource)
	guard, err := acquireLock(base + ".capacity-lock")
	if err != nil {
		return nil, err
	}
	defer guard.Close()
	capacity, _, err := readResourceCapacity(base, resource)
	if err != nil {
		return nil, err
	}
	if slot < 0 || slot >= capacity {
		return nil, fmt.Errorf("retained slot is outside physical pool capacity %d", capacity)
	}
	return acquireLock(resourceSlotPath(c, store, resource, slot))
}

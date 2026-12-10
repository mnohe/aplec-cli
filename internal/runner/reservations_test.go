package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/processutil"
)

func reservationFixture(t *testing.T, capacity int) (Config, string) {
	t.Helper()
	store := filepath.Join(t.TempDir(), "store")
	s, err := core.OpenProduct(store, "RES")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	observation, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Apply(core.Request{OperationID: "resource-definition", Action: "resource.define", Resource: &core.Resource{Name: "fixture", Capacity: capacity}, ExpectedRevision: &observation.Revision, ExpectedCommit: observation.AuthorityCommit, Reason: "Register the isolated fixture"})
	if err != nil {
		t.Fatal(err)
	}
	return Config{ResourceDirectory: filepath.Join(t.TempDir(), "pool")}, store
}

func TestReservationSurvivesCLIExitAndFencesReplacement(t *testing.T) {
	c, store := reservationFixture(t, 1)
	request := ReservationRequest{OperationID: "acquire-one", Resource: "fixture", Reason: "Manual test reservation"}
	first, err := AcquireReservation(c, store, request)
	if err != nil {
		t.Fatal(err)
	}
	again, err := AcquireReservation(c, store, request)
	if err != nil || again.LockID != first.LockID {
		t.Fatal("identical acquisition did not replay", err)
	}
	request.Reason = "changed request"
	if _, err := AcquireReservation(c, store, request); err == nil {
		t.Fatal("conflicting retry accepted")
	}
	st := &storeRun{path: store, stateDir: store + ".runtime"}
	lock, _, err := acquireResourceSlot(c, st, "fixture", 1)
	if err != nil || lock != nil {
		if lock != nil {
			lock.Close()
		}
		t.Fatal("reservation allowed coordinator execution", err)
	}
	release := ReservationRequest{OperationID: "release-one", Resource: "fixture", LockID: first.LockID, Reason: "Fixture finished"}
	if _, err := ReleaseReservation(c, store, release); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireReservation(c, store, ReservationRequest{OperationID: "acquire-two", Resource: "fixture", Reason: "Replacement reservation"})
	if err != nil || second.LockID == first.LockID {
		t.Fatal("replacement lock identity", err)
	}
	if _, err := ReleaseReservation(c, store, release); err != nil {
		t.Fatal("release retry", err)
	}
	if _, err := ReleaseReservation(c, store, ReservationRequest{OperationID: "delayed-old-release", Resource: "fixture", LockID: first.LockID, Reason: "Delayed release"}); err == nil {
		t.Fatal("delayed release accepted old lock")
	}
	slots, err := ObserveResourceSlots(c, store, "fixture")
	if err != nil || len(slots) != 1 || slots[0].Reservation == nil || slots[0].Reservation.LockID != second.LockID {
		t.Fatal("old release freed replacement", err)
	}
}

func TestReservationConcurrentAdmissionUsesPhysicalAuthority(t *testing.T) {
	c, store := reservationFixture(t, 1)
	var wg sync.WaitGroup
	results := make(chan Reservation, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := AcquireReservation(c, store, ReservationRequest{OperationID: id(), Resource: "fixture", Reason: "Concurrent contender"})
			if err == nil {
				results <- r
			}
		}()
	}
	wg.Wait()
	close(results)
	count := 0
	for range results {
		count++
	}
	if count != 1 {
		t.Fatalf("admitted %d reservations to one physical slot", count)
	}
}

func TestReservationReleaseRetainsUnknownOperationCustody(t *testing.T) {
	c, store := reservationFixture(t, 1)
	r, err := AcquireReservation(c, store, ReservationRequest{OperationID: "reserve", Resource: "fixture", Reason: "Custody fixture"})
	if err != nil {
		t.Fatal(err)
	}
	st := &storeRun{path: store, stateDir: store + ".runtime"}
	path := resourceSlotPath(c, st, "fixture", r.Slot)
	if err := os.WriteFile(operationGuardPath(path), []byte("unresolved process evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReleaseReservation(c, store, ReservationRequest{OperationID: "unsafe-release", Resource: "fixture", LockID: r.LockID, Reason: "Attempt release"}); err == nil {
		t.Fatal("unknown operation custody released reservation")
	}
	if _, err := os.Stat(reservationPath(path)); err != nil {
		t.Fatal("custody marker lost", err)
	}
}

func TestReservationAuthorityCannotBeSubstituted(t *testing.T) {
	c, store := reservationFixture(t, 1)
	first, err := AcquireReservation(c, store, ReservationRequest{OperationID: "real-authority", Resource: "fixture", Reason: "Bind one physical pool"})
	if err != nil {
		t.Fatal(err)
	}
	alternate := Config{ResourceDirectory: filepath.Join(t.TempDir(), "another-pool")}
	if _, err := AcquireReservation(alternate, store, ReservationRequest{OperationID: "alternate-authority", Resource: "fixture", Reason: "Attempt a second pool"}); err == nil {
		t.Fatal("alternate YAML authority created capacity")
	}
	if _, err := ObserveResourceSlots(alternate, store, "fixture"); err == nil {
		t.Fatal("alternate authority status hid original custody")
	}
	if cleanup, err := GuardResourceDefinition(c, store, "fixture"); err == nil {
		cleanup()
		t.Fatal("live reservation permitted resource redefinition")
	}
	s, err := core.ReadSnapshot(store)
	if err != nil || s.Resources["fixture"].AuthorityDirectory == "" {
		t.Fatal("resource authority was not durable", err)
	}
	if _, err := ReleaseReservation(c, store, ReservationRequest{OperationID: "release-real", Resource: "fixture", LockID: first.LockID, Reason: "Finish fixture"}); err != nil {
		t.Fatal(err)
	}
}

func TestReservationCloneCannotReleaseOriginalCustody(t *testing.T) {
	c, store := reservationFixture(t, 1)
	owner, err := AcquireReservation(c, store, ReservationRequest{OperationID: "original-owner", Resource: "fixture", Reason: "Original physical store"})
	if err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	command := exec.Command("git", "clone", "-q", "--no-hardlinks", store, clone)
	processutil.HideWindow(command)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("clone fixture: %v %s", err, output)
	}
	if _, err := ReleaseReservation(c, clone, ReservationRequest{OperationID: "clone-release", Resource: "fixture", LockID: owner.LockID, Reason: "Stale clone cannot establish cleanup"}); err == nil {
		t.Fatal("clone released original runtime custody")
	}
	slots, err := ObserveResourceSlots(c, store, "fixture")
	if err != nil || slots[0].Reservation == nil || slots[0].Reservation.LockID != owner.LockID {
		t.Fatal("clone changed original ownership", err)
	}
}

func TestReservationAttemptCustodyAndCrashReceiptRecovery(t *testing.T) {
	c, store := reservationFixture(t, 1)
	st, err := core.Open(store)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	apply := func(r core.Request) core.Result {
		t.Helper()
		result, err := st.Apply(r)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	apply(core.Request{Action: "task.create", OperationID: "attempt-task", Task: &core.Task{ID: "RES-00ABCD", Title: "Bounded attempt", Scope: "Check reservation custody", AcceptanceCriteria: []string{"Custody is retained"}, State: "planning"}})
	apply(core.Request{Action: "task.planned", OperationID: "attempt-planned", TaskID: "RES-00ABCD"})
	apply(core.Request{Action: "queue.add", OperationID: "attempt-queued", TaskID: "RES-00ABCD"})
	claimed := apply(core.Request{Action: "task.claim", OperationID: "attempt-claim", TaskID: "RES-00ABCD", SessionID: "attempt-session", Role: "implementer"})
	request := ReservationRequest{OperationID: "attempt-acquisition", Resource: "fixture", TaskID: "RES-00ABCD", ClaimID: claimed.Task.Claim.OperationID, Reason: "Reserve for exact attempt"}
	wrong := request
	wrong.OperationID = "wrong-attempt"
	wrong.ClaimID = "stale-claim"
	before, _ := st.Snapshot()
	if _, err := AcquireReservation(c, store, wrong); err == nil {
		t.Fatal("stale attempt acquired capacity")
	}
	after, _ := st.Snapshot()
	if after.Revision != before.Revision {
		t.Fatal("invalid attempt changed managed authority")
	}
	owner, err := AcquireReservation(c, store, request)
	if err != nil {
		t.Fatal(err)
	}
	release := ReservationRequest{OperationID: "attempt-release", Resource: "fixture", LockID: owner.LockID, Reason: "Release after settlement"}
	if _, err := ReleaseReservation(c, store, release); err == nil {
		t.Fatal("active attempt released custody")
	}
	key := sha256.Sum256([]byte(request.OperationID))
	receipt := filepath.Join(c.ResourceDirectory, "reservation-receipt-"+hex.EncodeToString(key[:])+".json")
	if err := os.Remove(receipt); err != nil {
		t.Fatal(err)
	}
	apply(core.Request{Action: "task.retire", OperationID: "attempt-retire", TaskID: request.TaskID, ExpectedClaim: request.ClaimID, Reason: "Execution ended"})
	recovered, err := AcquireReservation(c, store, request)
	if err != nil || recovered.LockID != owner.LockID {
		t.Fatal("retired attempt prevented original receipt recovery", err)
	}
	apply(core.Request{Action: "task.settle", OperationID: "attempt-settle", TaskID: request.TaskID, ExpectedClaim: request.ClaimID, Reason: "No remaining execution"})
	if _, err := ReleaseReservation(c, store, release); err != nil {
		t.Fatal(err)
	}
}

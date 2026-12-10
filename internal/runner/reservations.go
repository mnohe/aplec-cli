package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/pathutil"
)

// Reservation is durable ownership of one slot in the coordinator's physical
// pool. It is not a process lock: closing the requesting CLI preserves it.
type Reservation struct {
	LockID        string `json:"lock_id"`
	OperationID   string `json:"operation_id"`
	RequestDigest string `json:"request_digest"`
	Resource      string `json:"resource"`
	Store         string `json:"store"`
	StoreID       string `json:"store_id"`
	TaskID        string `json:"task_id,omitempty"`
	ClaimID       string `json:"claim_id,omitempty"`
	Slot          int    `json:"slot"`
	Reason        string `json:"reason"`
	AcquiredAt    string `json:"acquired_at"`
}

// ReservationRequest identifies one exact operation independently of transport
// correlation IDs. Reason and optional claim are part of its replay identity.
type ReservationRequest struct {
	OperationID string `json:"operation_id"`
	Resource    string `json:"resource"`
	TaskID      string `json:"task_id,omitempty"`
	ClaimID     string `json:"claim_id,omitempty"`
	LockID      string `json:"lock_id,omitempty"`
	Reason      string `json:"reason"`
}

type reservationReceipt struct {
	Digest      string      `json:"digest"`
	Reservation Reservation `json:"reservation"`
	Released    bool        `json:"released"`
}

// ResourceSlot is a conservative observation. Unknown residency is occupied.
type ResourceSlot struct {
	Slot        int          `json:"slot"`
	State       string       `json:"state"`
	Reservation *Reservation `json:"reservation,omitempty"`
}

func reservationPath(slot string) string { return slot + ".reservation.json" }

func reservationSetup(c Config, store string, r ReservationRequest) (*storeRun, core.Snapshot, string, string, error) {
	var zero core.Snapshot
	if !filepath.IsAbs(c.ResourceDirectory) || strings.TrimSpace(r.OperationID) == "" || strings.TrimSpace(r.Resource) == "" || strings.TrimSpace(r.Reason) == "" {
		return nil, zero, "", "", fmt.Errorf("reservation requires an operation ID, resource, reason and the daemon's absolute resource_directory")
	}
	store, err := filepath.Abs(store)
	if err != nil {
		return nil, zero, "", "", err
	}
	store, err = pathutil.Resolve(store)
	if err != nil {
		return nil, zero, "", "", err
	}
	s, err := core.ReadSnapshot(store)
	if err != nil {
		return nil, zero, "", "", err
	}
	st := &storeRun{path: store, stateDir: store + ".runtime"}
	if err := os.MkdirAll(c.ResourceDirectory, 0700); err != nil {
		return nil, zero, "", "", err
	}
	if _, exists := s.Resources[r.Resource]; exists {
		if err := checkResourceAuthority(c, store, s, r.Resource); err != nil {
			return nil, zero, "", "", err
		}
	}
	raw, _ := json.Marshal(struct {
		StoreID   string
		StorePath string
		Request   ReservationRequest
	}{s.StoreID, store, r})
	digest := sha256.Sum256(raw)
	key := sha256.Sum256([]byte(r.OperationID))
	receipt := filepath.Join(c.ResourceDirectory, "reservation-receipt-"+hex.EncodeToString(key[:])+".json")
	return st, s, hex.EncodeToString(digest[:]), receipt, nil
}

func replayReservation(path, digest string) (Reservation, bool, error) {
	var receipt reservationReceipt
	err := readOperationJSON(path, &receipt)
	if os.IsNotExist(err) {
		return Reservation{}, false, nil
	}
	if err != nil {
		return Reservation{}, false, err
	}
	if receipt.Digest != digest {
		return Reservation{}, false, fmt.Errorf("operation ID already used with a different reservation request")
	}
	return receipt.Reservation, true, nil
}

// AcquireReservation uses the same slot allocator and residency guards as task
// execution. A marker is written while holding the slot; a crash before its
// receipt is published leaves retained ownership that the same request repairs.
func AcquireReservation(c Config, store string, r ReservationRequest) (Reservation, error) {
	st, s, digest, receipt, err := reservationSetup(c, store, r)
	if err != nil {
		return Reservation{}, err
	}
	guard, err := acquireLock(receipt + ".lock")
	if err != nil {
		return Reservation{}, err
	}
	defer guard.Close()
	if prior, found, err := replayReservation(receipt, digest); found || err != nil {
		return prior, err
	}
	if _, ok := s.Resources[r.Resource]; !ok {
		return Reservation{}, fmt.Errorf("unknown resource %q", r.Resource)
	}
	if r.LockID != "" {
		return Reservation{}, fmt.Errorf("acquire does not accept a lock ID")
	}
	if (r.TaskID == "") != (r.ClaimID == "") {
		return Reservation{}, fmt.Errorf("task acquisition requires the exact task and claim together")
	}
	capacity := core.ResourceCapacity(s, r.Resource)
	for slot := 0; slot < capacity; slot++ {
		var prior Reservation
		err := readOperationJSON(reservationPath(resourceSlotPath(c, st, r.Resource, slot)), &prior)
		if err != nil && !os.IsNotExist(err) {
			return Reservation{}, err
		}
		if err == nil && prior.OperationID == r.OperationID {
			if prior.RequestDigest != digest {
				return Reservation{}, fmt.Errorf("reservation operation conflicts with retained custody")
			}
			if !sameOperationPath(prior.Store, st.path) {
				return Reservation{}, fmt.Errorf("acquisition belongs to its original physical store %s", prior.Store)
			}
			return prior, atomicJSON(receipt, reservationReceipt{Digest: digest, Reservation: prior})
		}
	}
	if r.TaskID != "" {
		t, ok := s.Tasks[r.TaskID]
		if !ok || t.Claim == nil || t.Claim.OperationID != r.ClaimID || t.Claim.Retired || t.Claim.Yielded {
			return Reservation{}, fmt.Errorf("acquisition does not match an active exact task claim")
		}
	}
	if err := ensureResourceAuthority(c, st.path, s, r.Resource); err != nil {
		return Reservation{}, err
	}
	s, err = core.ReadSnapshot(st.path)
	if err != nil {
		return Reservation{}, err
	}
	if _, exists := s.Resources[r.Resource]; !exists {
		return Reservation{}, fmt.Errorf("resource definition was removed during acquisition")
	}
	capacity = core.ResourceCapacity(s, r.Resource)
	if reason := core.ResourceAvailability(s, r.Resource, time.Now()); reason != "" {
		return Reservation{}, fmt.Errorf("cannot acquire: %s", reason)
	}
	lock, slot, err := acquireResourceSlot(c, st, r.Resource, capacity)
	if err != nil {
		return Reservation{}, err
	}
	if lock == nil {
		return Reservation{}, fmt.Errorf("resource %q has no available physical slot", r.Resource)
	}
	defer lock.Close()
	// Recheck after slot admission. A changed claim cannot bind new custody.
	current, err := core.ReadSnapshot(st.path)
	if err != nil {
		return Reservation{}, err
	}
	if current.Resources[r.Resource].DefinitionID != s.Resources[r.Resource].DefinitionID {
		return Reservation{}, fmt.Errorf("resource definition changed during acquisition; observe it again")
	}
	if reason := core.ResourceAvailability(current, r.Resource, time.Now()); reason != "" {
		return Reservation{}, fmt.Errorf("cannot acquire: %s", reason)
	}
	if r.TaskID != "" {
		claim := current.Tasks[r.TaskID].Claim
		if claim == nil || claim.OperationID != r.ClaimID || claim.Retired || claim.Yielded {
			return Reservation{}, fmt.Errorf("task claim changed during acquisition")
		}
	}
	res := Reservation{LockID: id(), OperationID: r.OperationID, RequestDigest: digest, Resource: r.Resource, Store: st.path, StoreID: s.StoreID, TaskID: r.TaskID, ClaimID: r.ClaimID, Slot: slot, Reason: r.Reason, AcquiredAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := atomicJSON(reservationPath(resourceSlotPath(c, st, r.Resource, slot)), res); err != nil {
		return Reservation{}, err
	}
	if err := atomicJSON(receipt, reservationReceipt{Digest: digest, Reservation: res}); err != nil {
		return Reservation{}, fmt.Errorf("reservation %s retained; retry the identical operation to recover receipt: %w", res.LockID, err)
	}
	return res, nil
}

func reservationCustody(st *storeRun, s core.Snapshot, r Reservation) error {
	if !sameOperationPath(r.Store, st.path) {
		return fmt.Errorf("reservation must be released through its original physical datastore %s; a clone cannot establish original execution cleanup", r.Store)
	}
	if r.TaskID == "" {
		return nil
	}
	if claim := s.Tasks[r.TaskID].Claim; claim != nil && claim.OperationID == r.ClaimID {
		return fmt.Errorf("task attempt still owns execution custody; settle it before releasing %s", r.LockID)
	}
	paths, err := filepath.Glob(filepath.Join(st.stateDir, "*.session.json"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		var session Session
		if err := readOperationJSON(path, &session); err != nil {
			return fmt.Errorf("cannot establish execution cleanup: %w", err)
		}
		if session.TaskID != r.TaskID || session.ClaimOperationID != r.ClaimID {
			continue
		}
		if session.Status != "exited" && session.Status != "recovered" && session.Status != "unclaimed" {
			return fmt.Errorf("attempt session %s has unresolved custody (%s)", session.SessionID, session.Status)
		}
	}
	return nil
}

// ReleaseReservation fences by the exact acquisition ID. It retains a durable
// release intent before removing ownership, allowing identical crash retries.
func ReleaseReservation(c Config, store string, r ReservationRequest) (Reservation, error) {
	st, s, digest, receipt, err := reservationSetup(c, store, r)
	if err != nil {
		return Reservation{}, err
	}
	if r.LockID == "" || r.TaskID != "" || r.ClaimID != "" {
		return Reservation{}, fmt.Errorf("release requires only the exact lock ID and reason")
	}
	guard, err := acquireLock(receipt + ".lock")
	if err != nil {
		return Reservation{}, err
	}
	defer guard.Close()
	var pending reservationReceipt
	if err := readOperationJSON(receipt, &pending); err == nil {
		if pending.Digest != digest || !pending.Released {
			return Reservation{}, fmt.Errorf("operation ID already used with a different request")
		}
		path := reservationPath(resourceSlotPath(c, st, r.Resource, pending.Reservation.Slot))
		lock, err := acquireLock(strings.TrimSuffix(path, ".reservation.json"))
		if err != nil {
			return Reservation{}, fmt.Errorf("release remains pending: %w", err)
		}
		defer lock.Close()
		var owner Reservation
		if err := readOperationJSON(path, &owner); os.IsNotExist(err) {
			return pending.Reservation, nil
		} else if err != nil {
			return Reservation{}, err
		}
		if owner.LockID != r.LockID {
			return pending.Reservation, nil
		} // Never release a replacement.
		if err := reservationCustody(st, s, owner); err != nil {
			return Reservation{}, err
		}
		if _, err := os.Stat(operationGuardPath(strings.TrimSuffix(path, ".reservation.json"))); !os.IsNotExist(err) {
			return Reservation{}, fmt.Errorf("operation custody is unresolved; retain the reservation")
		}
		return owner, os.Remove(path)
	} else if !os.IsNotExist(err) {
		return Reservation{}, err
	}
	capacity, _, err := readResourceCapacity(resourceLockPath(c, st, r.Resource), r.Resource)
	if err != nil {
		return Reservation{}, err
	}
	for slot := 0; slot < capacity; slot++ {
		path := resourceSlotPath(c, st, r.Resource, slot)
		var owner Reservation
		if err := readOperationJSON(reservationPath(path), &owner); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return Reservation{}, err
		}
		if owner.LockID != r.LockID {
			continue
		}
		lock, err := acquireLock(path)
		if err != nil {
			return Reservation{}, fmt.Errorf("resource has active execution custody: %w", err)
		}
		defer lock.Close()
		if err := readOperationJSON(reservationPath(path), &owner); err != nil {
			return Reservation{}, fmt.Errorf("reservation changed during release: %w", err)
		}
		if owner.LockID != r.LockID {
			return Reservation{}, fmt.Errorf("reservation was replaced; use its current acquisition ID")
		}
		if owner.StoreID != s.StoreID {
			return Reservation{}, fmt.Errorf("lock belongs to another datastore")
		}
		if err := reservationCustody(st, s, owner); err != nil {
			return Reservation{}, err
		}
		if _, err := os.Stat(operationGuardPath(path)); !os.IsNotExist(err) {
			return Reservation{}, fmt.Errorf("operation custody is unresolved; retain the reservation")
		}
		if err := atomicJSON(receipt, reservationReceipt{Digest: digest, Reservation: owner, Released: true}); err != nil {
			return Reservation{}, err
		}
		return owner, os.Remove(reservationPath(path))
	}
	return Reservation{}, fmt.Errorf("lock %q is not an acquisition of resource %q; inspect status and use the exact lock", r.LockID, r.Resource)
}

// ObserveResourceSlots reports actual slot ownership without reserving it.
func ObserveResourceSlots(c Config, store, resource string) ([]ResourceSlot, error) {
	if !filepath.IsAbs(c.ResourceDirectory) {
		return nil, fmt.Errorf("status requires the daemon's absolute resource_directory")
	}
	s, err := core.ReadSnapshot(store)
	if err != nil {
		return nil, err
	}
	if _, ok := s.Resources[resource]; !ok {
		return nil, fmt.Errorf("unknown resource %q", resource)
	}
	if err := checkResourceAuthority(c, store, s, resource); err != nil {
		return nil, err
	}
	st := &storeRun{path: store, stateDir: store + ".runtime"}
	capacity := core.ResourceCapacity(s, resource)
	if n, found, err := readResourceCapacity(resourceLockPath(c, st, resource), resource); err != nil {
		return nil, err
	} else if found {
		capacity = max(capacity, n)
	}
	result := make([]ResourceSlot, 0, capacity)
	for slot := 0; slot < capacity; slot++ {
		path := resourceSlotPath(c, st, resource, slot)
		item := ResourceSlot{Slot: slot, State: "available"}
		var owner Reservation
		if err := readOperationJSON(reservationPath(path), &owner); err == nil {
			item.State, item.Reservation = "reserved", &owner
		} else if !os.IsNotExist(err) {
			item.State = "quarantined"
		}
		if item.State == "available" {
			if _, err := os.Stat(operationGuardPath(path)); !os.IsNotExist(err) {
				item.State = "quarantined"
			} else if _, err := os.Stat(path); err == nil {
				lock, err := acquireLock(path)
				if err != nil {
					item.State = "occupied"
				} else {
					lock.Close()
				}
			}
		}
		result = append(result, item)
	}
	return result, nil
}

// GuardResourceDefinition holds every old physical slot while a definition is
// replaced or deleted. Observation followed by an unguarded write is racy.
func GuardResourceDefinition(c Config, store, resource string) (func(), error) {
	if !filepath.IsAbs(c.ResourceDirectory) {
		return nil, fmt.Errorf("resource mutation requires the daemon's absolute resource_directory")
	}
	if err := os.MkdirAll(c.ResourceDirectory, 0700); err != nil {
		return nil, err
	}
	s, err := core.ReadSnapshot(store)
	if err != nil {
		return nil, err
	}
	if err := checkResourceAuthority(c, store, s, resource); err != nil {
		return nil, err
	}
	st := &storeRun{path: store, stateDir: store + ".runtime"}
	base := resourceLockPath(c, st, resource)
	guard, err := acquireLock(base + ".capacity-lock")
	if err != nil {
		return nil, fmt.Errorf("resource admission is in progress: %w", err)
	}
	locks := []*os.File{guard}
	cleanup := func() { closeResourceLocks(locks) }
	old, _, err := readResourceCapacity(base, resource)
	if err != nil {
		cleanup()
		return nil, err
	}
	for slot := 0; slot < max(old, core.ResourceCapacity(s, resource)); slot++ {
		path := resourceSlotPath(c, st, resource, slot)
		lock, err := acquireLock(path)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("resource slot %d retains execution custody: %w", slot, err)
		}
		locks = append(locks, lock)
		ready, err := operationSlotReady(path)
		if err != nil || !ready {
			cleanup()
			return nil, fmt.Errorf("resource slot %d retains reservation or unresolved operation custody", slot)
		}
	}
	return cleanup, nil
}

func canonicalResourceDirectory(c Config, store string) (string, error) {
	directory := c.ResourceDirectory
	if directory == "" {
		directory = filepath.Join(store+".runtime", "resources")
	}
	if !filepath.IsAbs(directory) {
		return "", fmt.Errorf("resource authority directory must be absolute")
	}
	return filepath.Clean(directory), nil
}

func checkResourceAuthority(c Config, store string, s core.Snapshot, name string) error {
	resource, ok := s.Resources[name]
	if !ok || resource.AuthorityDirectory == "" {
		return nil
	}
	directory, err := canonicalResourceDirectory(c, store)
	if err != nil {
		return err
	}
	if actual, err := pathutil.Resolve(directory); err == nil {
		directory = actual
	}
	if !sameOperationPath(directory, resource.AuthorityDirectory) {
		return fmt.Errorf("resource %q is bound to admission authority %s; use that configured pool", name, resource.AuthorityDirectory)
	}
	return nil
}

// ensureResourceAuthority publishes the one physical pool binding through the
// datastore CAS. A changed YAML path or a clone cannot invent another pool.
func ensureResourceAuthority(c Config, store string, s core.Snapshot, name string) error {
	if resource, ok := s.Resources[name]; !ok {
		return nil
	} else if resource.AuthorityDirectory != "" {
		return checkResourceAuthority(c, store, s, name)
	}
	current, readErr := core.ReadSnapshot(store)
	if readErr != nil {
		return readErr
	}
	s = current
	resource, ok := s.Resources[name]
	if !ok {
		return nil
	}
	if resource.AuthorityDirectory != "" {
		return checkResourceAuthority(c, store, s, name)
	}
	directory, err := canonicalResourceDirectory(c, store)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	directory, err = pathutil.Resolve(directory)
	if err != nil {
		return err
	}
	st, err := core.Open(store)
	if err != nil {
		return err
	}
	defer st.Close()
	_, err = st.Apply(core.Request{Action: "resource.bind", OperationID: id(), ExpectedRevision: &s.Revision, ExpectedCommit: s.AuthorityCommit, Resource: &core.Resource{Name: name, AuthorityDirectory: directory}, Reason: "Bind the resource to its single physical admission authority"})
	if err != nil {
		current, readErr := core.ReadSnapshot(store)
		if readErr != nil {
			return err
		}
		if current.Resources[name].AuthorityDirectory == "" {
			return err
		}
		return checkResourceAuthority(c, store, current, name)
	}
	return nil
}

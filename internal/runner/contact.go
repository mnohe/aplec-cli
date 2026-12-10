package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func checkRetainedContact(ctx context.Context, c Config, st *storeRun, s *Session, probes map[string]*worker) (bool, error) {
	snapshot, err := st.store.Snapshot()
	if err != nil {
		return false, err
	}
	task, exists := snapshot.Tasks[s.TaskID]
	stop := !exists || executionRevoked(task, s) || runningAttemptReplaced(task, s)
	key := st.path + "\x00" + s.SessionID
	w := probes[key]
	if !stop {
		cmd := commandForTask(c, st, task, s.Role)
		if cmd == nil || cmd.ContactProbe == nil {
			return false, nil
		}
		if w == nil {
			w = &worker{store: st, session: s, contactProbe: cmd.ContactProbe}
			probes[key] = w
		}
		if err := checkContact(ctx, c, w, time.Now().UTC()); err != nil {
			return false, err
		}
		stop = w.contactRecovery
	}
	if !stop {
		return false, nil
	}
	if exists && matching(task, s) && !runningAttemptReplaced(task, s) && !task.Claim.Retired {
		_, err = st.store.Apply(core.Request{Action: "task.retire", ExecutionKey: s.ExecutionKey, TaskID: task.ID, ExpectedClaim: task.Claim.OperationID, OperationID: id(), Reason: "Retained execution was revoked or exceeded its contact timeout"})
		if err != nil {
			return false, err
		}
	}
	if err := stopRetainedSession(s); err != nil {
		s.Status, s.Detail = "uncertain", err.Error()
		_ = save(st, s)
		return false, err
	}
	if w != nil && w.contactCancel != nil {
		w.contactCancel()
	}
	delete(probes, key)
	s.Status = "exited"
	s.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
	s.Detail = "Retained process stopped after revocation or contact timeout"
	if err := save(st, s); err != nil {
		return false, err
	}
	return true, reconcile(c, st, s, s.Detail, false)
}

// ContactProbe is a trusted, token-free adapter check. Exit zero confirms
// contact with the exact attempt supplied through the APLEC_* environment.
// Output is discarded and never extends the recovery deadline.
type ContactProbe struct {
	Executable      string   `json:"executable"`
	Args            []string `json:"args,omitempty"`
	TimeoutSeconds  float64  `json:"timeout_seconds,omitempty"`
	IntervalSeconds float64  `json:"interval_seconds,omitempty"`
}

// stopRetainedSession only targets a proven local process incarnation. Unknown
// launch/containment evidence remains occupied and requires reconciliation.
func stopRetainedSession(s *Session) error {
	if s.PID <= 0 || s.ProcessIdentity == "" || processIdentity(s.PID) != s.ProcessIdentity {
		return fmt.Errorf("cannot prove retained process identity for session %s", s.SessionID)
	}
	if runtime.GOOS == "windows" {
		if processAlive(s.MonitorPID) {
			return fmt.Errorf("previous daemon PID %d still owns containment", s.MonitorPID)
		}
		process, err := os.FindProcess(s.PID)
		if err != nil {
			return err
		}
		defer process.Release()
		if err := process.Kill(); err != nil {
			return err
		}
		deadline := time.Now().Add(5 * time.Second)
		for sessionAlive(s) {
			if time.Now().After(deadline) {
				return fmt.Errorf("retained process %d has not stopped", s.PID)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return cleanupRecovered(s)
}

func contactExpired(s *Session, now time.Time, timeout time.Duration) bool {
	last, err := time.Parse(time.RFC3339Nano, s.LastContactAt)
	if err != nil {
		last, _ = time.Parse(time.RFC3339Nano, s.StartedAt)
	}
	return !last.IsZero() && now.Sub(last) >= timeout
}

// checkContact never waits on an adapter. At most one bounded probe runs per
// worker; only the event loop changes session observations or retires authority.
func checkContact(ctx context.Context, c Config, w *worker, now time.Time) error {
	s := w.session
	confirmed, observed := false, false
	if w.contactProbe == nil {
		// Without an adapter, qualification is local process contact only.
		confirmed, observed = sessionAlive(s), true
	} else if w.contactResult != nil {
		select {
		case confirmed = <-w.contactResult:
			observed = true
			w.contactCancel()
			w.contactCancel = nil
			w.contactResult = nil
		default:
		}
	}
	if observed {
		if confirmed {
			s.LastContactAt = now.Format(time.RFC3339Nano)
			s.Status = "running"
		} else {
			s.Status = "stalled"
		}
		if err := save(w.store, s); err != nil {
			return err
		}
	}
	if (s.Status == "stalled" || w.contactResult != nil) && contactExpired(s, now, time.Duration(c.ContactTimeoutSeconds*float64(time.Second))) {
		s.Status = "stalled"
		w.contactRecovery = true
		s.Detail = "Contact timeout; retiring attempt before contained recovery"
		return save(w.store, s)
	}
	if p := w.contactProbe; p != nil && w.contactResult == nil && !now.Before(w.nextContact) {
		timeout := time.Duration(p.TimeoutSeconds * float64(time.Second))
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		interval := time.Duration(p.IntervalSeconds * float64(time.Second))
		if interval <= 0 {
			interval = 10 * time.Second
		}
		probeCtx, cancel := context.WithTimeout(ctx, timeout)
		w.contactCancel = cancel
		w.nextContact = now.Add(interval)
		result := make(chan bool, 1)
		w.contactResult = result
		command := exec.Command(p.Executable, p.Args...)
		command.Dir = s.Directory
		command.Env = environment(map[string]string{
			"APLEC_STORE": w.store.path, "APLEC_STORE_ID": s.StoreID, "APLEC_TASK_ID": s.TaskID,
			"APLEC_SESSION_ID": s.SessionID, "APLEC_CLAIM_ID": s.ClaimOperationID,
			"APLEC_CONTEXT_PATH": s.ContextPath, "APLEC_WORKER_PID": fmt.Sprint(s.PID),
		})
		go func() { result <- (RunLocalCommand(probeCtx, command) == nil) }()
	}
	return nil
}

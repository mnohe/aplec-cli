package agentcli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

// bindAssessments seals optional completion judgments into the same durable
// records used by explicit spec diff, without starting another provider session.
func bindAssessments(ctx context.Context, c Config, w runner.WorkerContext, s core.Snapshot, inv *invocation, dir string) error {
	if len(inv.Outcome.Assessments) == 0 {
		return nil
	}
	if inv.Outcome.Outcome == "waiting" {
		return fmt.Errorf("waiting outcomes cannot claim completed assessments")
	}
	tree, err := core.CurrentAssessmentSpecTree(w.Store)
	if err != nil {
		return err
	}
	component := w.Task.Component
	if component == "" {
		component = "product"
	}
	product, err := core.CaptureProduct(ctx, component, w.Directory, "")
	if err != nil {
		return err
	}
	program, err := os.ReadFile(c.Executable)
	if err != nil {
		return err
	}
	stdout, err := os.ReadFile(filepath.Join(dir, inv.ID+".stdout.jsonl"))
	if err != nil {
		return err
	}
	stderr, err := os.ReadFile(filepath.Join(dir, inv.ID+".stderr.log"))
	if err != nil {
		return err
	}
	provenance := digest(struct {
		Config  Config
		Program string
		Events  string
		Stderr  string
		Claim   string
		Inputs  map[string]core.DependencyInput
		Outcome *Outcome
	}{c, fmt.Sprintf("%x", sha256.Sum256(program)), string(stdout), string(stderr), inv.ClaimOperationID, inv.DependencyInputs, inv.Outcome})
	usage := map[string]any{}
	if raw, e := os.ReadFile(filepath.Join(w.Store+".runtime", "usage-details", inv.ID+".json")); e == nil {
		_ = json.Unmarshal(raw, &usage)
	}
	seen := map[string]bool{}
	for _, draft := range inv.Outcome.Assessments {
		if seen[draft.SpecID] {
			return fmt.Errorf("duplicate completion assessment specification")
		}
		seen[draft.SpecID] = true
		bound := false
		for _, binding := range w.Task.Specifications {
			bound = bound || binding.ID == draft.SpecID
		}
		if !bound {
			return fmt.Errorf("completion assessment %s is outside the task's exact specification bindings", draft.SpecID)
		}
		spec, ok := s.Specifications[draft.SpecID]
		if !ok {
			return fmt.Errorf("unknown completion assessment specification")
		}
		doc := spec.Revisions[spec.Current]
		a := core.AssessmentRecord{ID: "work-" + inv.ID + "-" + fmt.Sprintf("%x", sha256.Sum256([]byte(draft.SpecID)))[:12], TaskID: w.Task.ID, ClaimOperationID: inv.ClaimOperationID, ExecutionKey: w.ExecutionKey, StoreID: w.StoreID, SpecID: draft.SpecID, SpecTree: tree, SpecDigest: core.SpecDigest(doc), Products: []core.ProductInput{product}, Provider: c.Provider, Model: c.Model, ProviderExecutable: c.Executable, ProviderExecutableDigest: fmt.Sprintf("%x", sha256.Sum256(program)), SessionID: inv.NativeSessionID, StartedAt: inv.StartedAt, CompletedAt: time.Now().UTC().Format(time.RFC3339Nano), ExecutionDigest: provenance, Usage: usage, Findings: draft.Findings, Evidence: []core.AssessmentEvidence{}, Limitations: append(append([]string{}, draft.Limitations...), "Reported by the implementation provider in the retained task attempt; no independent provider reassessment was run. Exact retained dependency bindings are included in execution provenance.")}
		for _, reported := range draft.Evidence {
			if reported.Component != component || len(reported.Argv) == 0 || !filepath.IsAbs(reported.Argv[0]) {
				return fmt.Errorf("completion check requires the claimed component and absolute program argv")
			}
			executable, e := os.ReadFile(reported.Argv[0])
			if e != nil {
				return e
			}
			evi := core.AssessmentEvidence{ID: reported.ID, Component: component, Argv: reported.Argv, ExitCode: reported.ExitCode, Output: reported.Output, Directory: w.Directory, ExecutableDigest: fmt.Sprintf("%x", sha256.Sum256(executable)), EnvironmentDigest: digest(os.Environ()), StartedAt: inv.StartedAt, CompletedAt: a.CompletedAt, Artifacts: map[string]string{reported.Argv[0]: fmt.Sprintf("%x", sha256.Sum256(executable))}}
			core.SealAssessmentEvidence(&evi)
			a.Evidence = append(a.Evidence, evi)
		}
		a.ExecutionDirectory = dir
		a.AssessorConfigDigest = digest(c)
		if err := core.ValidateAssessment(s, a); err != nil {
			return err
		}
		inv.Assessments = append(inv.Assessments, a)
	}
	return nil
}

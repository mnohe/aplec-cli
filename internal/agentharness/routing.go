package agentharness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mnohe/aplec/internal/core"
)

// RoutingCandidate describes a caller-approved, resolved harness profile. The
// caller establishes eligibility and hashes the complete effective profile;
// descriptive metadata does not grant execution permissions.
type RoutingCandidate struct {
	Harness       string `json:"harness"`
	ProfileDigest string `json:"profile_digest"`
	Provider      string `json:"provider"`
	Model         string `json:"model,omitempty"`
	Reasoning     string `json:"reasoning,omitempty"`
}

// RoutingRequest is one bounded observation for advisory comparison. Candidates
// must already satisfy the attempt's eligibility and execution constraints.
// SelectedHarness is the existing selection, not an advisor-controlled output.
type RoutingRequest struct {
	StoreID         string             `json:"store_id"`
	TaskID          string             `json:"task_id"`
	TaskDigest      string             `json:"task_digest"`
	Role            string             `json:"role"`
	Summary         string             `json:"summary"`
	SelectedHarness string             `json:"selected_harness"`
	Candidates      []RoutingCandidate `json:"candidates"`
}

// RoutingRecommendation names a supplied candidate, or abstains with an empty
// Harness. Reason is required in both cases and is limited to 4096 bytes.
type RoutingRecommendation struct {
	Harness string `json:"harness,omitempty"`
	Reason  string `json:"reason"`
}

// RoutingAdvisor recommends a harness without selecting or launching one. An
// implementation must honour context cancellation and its supplied deadline.
// Ordinary dispatch does not invoke this interface.
type RoutingAdvisor interface {
	Recommend(context.Context, RoutingRequest) (RoutingRecommendation, error)
}

// RoutingAdvice binds a recommendation to the exact input observation. Callers
// retain that observation for comparison; advice is not a session binding.
type RoutingAdvice struct {
	RequestDigest   string                `json:"request_digest"`
	SelectedHarness string                `json:"selected_harness"`
	Recommendation  RoutingRecommendation `json:"recommendation"`
}

// AdviseRouting validates an observation and invokes an explicitly supplied
// advisor synchronously with a copy. It performs no configuration lookup, file
// I/O, process launch, locking or dispatch. The caller must provide a deadline;
// cancellation is cooperative and no detached goroutine is created. On failure
// it returns zero advice, leaving the caller's selection unchanged.
func AdviseRouting(ctx context.Context, advisor RoutingAdvisor, request RoutingRequest) (RoutingAdvice, error) {
	if advisor == nil {
		return RoutingAdvice{}, fmt.Errorf("routing advisor is required")
	}
	if err := ctx.Err(); err != nil {
		return RoutingAdvice{}, fmt.Errorf("routing advice: %w", err)
	}
	if _, ok := ctx.Deadline(); !ok {
		return RoutingAdvice{}, fmt.Errorf("routing advisor requires a context deadline")
	}
	if err := validateRoutingRequest(request); err != nil {
		return RoutingAdvice{}, err
	}
	// Retain the validation boundary before passing a separate slice to the
	// adapter, which may edit its copy while computing a recommendation.
	raw, err := json.Marshal(request)
	if err != nil {
		return RoutingAdvice{}, fmt.Errorf("encode routing observation: %w", err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	input := request
	input.Candidates = append([]RoutingCandidate(nil), request.Candidates...)
	recommendation, err := advisor.Recommend(ctx, input)
	if contextErr := ctx.Err(); contextErr != nil {
		return RoutingAdvice{}, fmt.Errorf("routing advice: %w", contextErr)
	}
	if err != nil {
		return RoutingAdvice{}, fmt.Errorf("routing advisor: %w", err)
	}
	if !routingText(recommendation.Reason, 4096) {
		return RoutingAdvice{}, fmt.Errorf("routing recommendation requires a reason of 1 to 4096 bytes")
	}
	if recommendation.Harness != "" && !routingCandidateExists(request.Candidates, recommendation.Harness) {
		return RoutingAdvice{}, fmt.Errorf("routing recommendation names a harness outside the supplied candidates")
	}
	return RoutingAdvice{RequestDigest: digest, SelectedHarness: request.SelectedHarness, Recommendation: recommendation}, nil
}

func validateRoutingRequest(r RoutingRequest) error {
	if !routingText(r.StoreID, 256) || !routingText(r.TaskID, 256) || !routingDigest(r.TaskDigest) {
		return fmt.Errorf("routing observation requires bounded store/task identities and a SHA-256 task digest")
	}
	if r.Role != "implementer" && r.Role != "verifier" {
		return fmt.Errorf("routing observation requires an implementer or verifier role")
	}
	if !routingText(r.Summary, 16384) {
		return fmt.Errorf("routing observation requires a summary of 1 to 16384 bytes")
	}
	if len(r.Candidates) == 0 || len(r.Candidates) > 64 {
		return fmt.Errorf("routing observation requires 1 to 64 permitted candidates")
	}
	seen := make(map[string]bool, len(r.Candidates))
	for _, candidate := range r.Candidates {
		if candidate.Harness == "" || !core.ValidAgentHarnessName(candidate.Harness) || seen[candidate.Harness] {
			return fmt.Errorf("routing candidates require distinct valid harness names")
		}
		if !routingDigest(candidate.ProfileDigest) || !routingText(candidate.Provider, 80) || len(candidate.Model) > 256 || !utf8.ValidString(candidate.Model) || len(candidate.Reasoning) > 80 || !utf8.ValidString(candidate.Reasoning) {
			return fmt.Errorf("routing candidate %s requires a SHA-256 profile digest and bounded provider/model/reasoning metadata", candidate.Harness)
		}
		seen[candidate.Harness] = true
	}
	if !seen[r.SelectedHarness] {
		return fmt.Errorf("routing observation selected harness must be a supplied candidate")
	}
	return nil
}

func routingCandidateExists(candidates []RoutingCandidate, name string) bool {
	for _, candidate := range candidates {
		if candidate.Harness == name {
			return true
		}
	}
	return false
}

func routingDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func routingText(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= limit && utf8.ValidString(value)
}

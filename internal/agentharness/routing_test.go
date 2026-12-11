package agentharness

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type routingAdvisorFunc func(context.Context, RoutingRequest) (RoutingRecommendation, error)

func (f routingAdvisorFunc) Recommend(ctx context.Context, r RoutingRequest) (RoutingRecommendation, error) {
	return f(ctx, r)
}

func routingFixture() RoutingRequest {
	return RoutingRequest{
		StoreID: "test-store", TaskID: "APLEC-ABCDEF", TaskDigest: strings.Repeat("a", 64),
		Role: "implementer", Summary: "Update an operator guide", SelectedHarness: "explicit",
		Candidates: []RoutingCandidate{
			{Harness: "explicit", ProfileDigest: strings.Repeat("b", 64), Provider: "codex", Model: "configured-model"},
			{Harness: "alternative", ProfileDigest: strings.Repeat("c", 64), Provider: "claude", Reasoning: "configured-effort"},
		},
	}
}

func TestRoutingAdvicePreservesSelectionAndBindsObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	request := routingFixture()
	advisor := routingAdvisorFunc(func(_ context.Context, r RoutingRequest) (RoutingRecommendation, error) {
		if !reflect.DeepEqual(r, request) {
			t.Fatal("advisor received a different observation")
		}
		return RoutingRecommendation{Harness: "alternative", Reason: "Candidate suits the supplied task"}, nil
	})
	advice, err := AdviseRouting(ctx, advisor, request)
	if err != nil || advice.SelectedHarness != "explicit" || advice.Recommendation.Harness != "alternative" || request.SelectedHarness != "explicit" {
		t.Fatalf("selection changed or recommendation lost: %+v %v", advice, err)
	}
	again, err := AdviseRouting(ctx, advisor, request)
	if err != nil || advice.RequestDigest != again.RequestDigest || !routingDigest(advice.RequestDigest) {
		t.Fatalf("observation digest is not stable: %+v %v", again, err)
	}
	// Each execution-relevant observation must invalidate the comparison key.
	for name, change := range map[string]func(*RoutingRequest){
		"store":     func(r *RoutingRequest) { r.StoreID = "other-store" },
		"task":      func(r *RoutingRequest) { r.TaskID = "APLEC-123456" },
		"content":   func(r *RoutingRequest) { r.TaskDigest = strings.Repeat("d", 64) },
		"role":      func(r *RoutingRequest) { r.Role = "verifier" },
		"summary":   func(r *RoutingRequest) { r.Summary = "Implement a behavioural fix" },
		"selection": func(r *RoutingRequest) { r.SelectedHarness = "alternative" },
		"profile":   func(r *RoutingRequest) { r.Candidates[0].ProfileDigest = strings.Repeat("e", 64) },
		"model":     func(r *RoutingRequest) { r.Candidates[0].Model = "different-model" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := routingFixture()
			change(&changed)
			got, err := AdviseRouting(ctx, routingAdvisorFunc(func(context.Context, RoutingRequest) (RoutingRecommendation, error) {
				return RoutingRecommendation{Reason: "Abstain pending pilot evidence"}, nil
			}), changed)
			if err != nil || got.RequestDigest == advice.RequestDigest || got.Recommendation.Harness != "" {
				t.Fatalf("changed observation or abstention lost: %+v %v", got, err)
			}
		})
	}
}

func TestRoutingAdvisorCannotMutateCallerOrCandidateBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	request := routingFixture()
	before, _ := json.Marshal(request)
	advisor := routingAdvisorFunc(func(_ context.Context, r RoutingRequest) (RoutingRecommendation, error) {
		r.SelectedHarness = "injected"
		r.Candidates[0].Harness = "injected"
		r.Candidates[0].ProfileDigest = strings.Repeat("f", 64)
		return RoutingRecommendation{Harness: "injected", Reason: "Try an unsupplied profile"}, nil
	})
	advice, err := AdviseRouting(ctx, advisor, request)
	after, _ := json.Marshal(request)
	if err == nil || advice != (RoutingAdvice{}) || string(before) != string(after) {
		t.Fatalf("advisor crossed the candidate boundary: %+v %v", advice, err)
	}
}

func TestRoutingRejectsInvalidObservationBeforeInvokingAdvisor(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for name, change := range map[string]func(*RoutingRequest){
		"missing-store":   func(r *RoutingRequest) { r.StoreID = "" },
		"missing-task":    func(r *RoutingRequest) { r.TaskID = "" },
		"task-bound":      func(r *RoutingRequest) { r.TaskID = strings.Repeat("x", 257) },
		"task-digest":     func(r *RoutingRequest) { r.TaskDigest = "not-a-sha256" },
		"digest-hex":      func(r *RoutingRequest) { r.TaskDigest = strings.Repeat("z", 64) },
		"role":            func(r *RoutingRequest) { r.Role = "owner" },
		"missing-summary": func(r *RoutingRequest) { r.Summary = " \n" },
		"summary-bound":   func(r *RoutingRequest) { r.Summary = strings.Repeat("x", 16385) },
		"summary-utf8":    func(r *RoutingRequest) { r.Summary = "\xff" },
		"no-candidates":   func(r *RoutingRequest) { r.Candidates = nil },
		"candidate-bound": func(r *RoutingRequest) { r.Candidates = make([]RoutingCandidate, 65) },
		"duplicate":       func(r *RoutingRequest) { r.Candidates[1] = r.Candidates[0] },
		"candidate-name":  func(r *RoutingRequest) { r.Candidates[0].Harness = "../escape" },
		"profile-digest":  func(r *RoutingRequest) { r.Candidates[0].ProfileDigest = "" },
		"provider":        func(r *RoutingRequest) { r.Candidates[0].Provider = "" },
		"model-bound":     func(r *RoutingRequest) { r.Candidates[0].Model = strings.Repeat("x", 257) },
		"reasoning-bound": func(r *RoutingRequest) { r.Candidates[0].Reasoning = strings.Repeat("x", 81) },
		"selection":       func(r *RoutingRequest) { r.SelectedHarness = "unsupplied" },
	} {
		t.Run(name, func(t *testing.T) {
			request := routingFixture()
			change(&request)
			called := false
			advice, err := AdviseRouting(ctx, routingAdvisorFunc(func(context.Context, RoutingRequest) (RoutingRecommendation, error) {
				called = true
				return RoutingRecommendation{Reason: "Abstain"}, nil
			}), request)
			if err == nil || called || advice != (RoutingAdvice{}) {
				t.Fatalf("invalid observation reached advisor: %+v %v", advice, err)
			}
		})
	}
}

func TestRoutingAdvisorErrorsAndCancellationReturnNoAdvice(t *testing.T) {
	providerErr := errors.New("advisor unavailable")
	for _, tc := range []struct {
		name           string
		recommendation RoutingRecommendation
		err            error
	}{
		{"provider-error", RoutingRecommendation{Harness: "alternative", Reason: "Discard me"}, providerErr},
		{"unknown-harness", RoutingRecommendation{Harness: "unknown", Reason: "Invalid candidate"}, nil},
		{"no-reason", RoutingRecommendation{Harness: "alternative"}, nil},
		{"empty-abstention", RoutingRecommendation{Reason: "  "}, nil},
		{"reason-bound", RoutingRecommendation{Reason: strings.Repeat("x", 4097)}, nil},
		{"reason-utf8", RoutingRecommendation{Reason: "\xff"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			advice, err := AdviseRouting(ctx, routingAdvisorFunc(func(context.Context, RoutingRequest) (RoutingRecommendation, error) {
				return tc.recommendation, tc.err
			}), routingFixture())
			if err == nil || advice != (RoutingAdvice{}) || tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("failure returned advice or lost error: %+v %v", advice, err)
			}
		})
	}
	for _, during := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if !during {
			cancel()
		}
		called := false
		advice, err := AdviseRouting(ctx, routingAdvisorFunc(func(context.Context, RoutingRequest) (RoutingRecommendation, error) {
			called = true
			cancel()
			return RoutingRecommendation{Harness: "alternative", Reason: "Too late"}, nil
		}), routingFixture())
		cancel()
		if !errors.Is(err, context.Canceled) || advice != (RoutingAdvice{}) || called != during {
			t.Fatalf("cancellation lost: during=%v called=%v advice=%+v err=%v", during, called, advice, err)
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	advice, err := AdviseRouting(ctx, routingAdvisorFunc(func(context.Context, RoutingRequest) (RoutingRecommendation, error) {
		t.Fatal("expired request reached advisor")
		return RoutingRecommendation{}, nil
	}), routingFixture())
	if !errors.Is(err, context.DeadlineExceeded) || advice != (RoutingAdvice{}) {
		t.Fatalf("expired deadline lost: %+v %v", advice, err)
	}
	if _, err := AdviseRouting(context.Background(), routingAdvisorFunc(nil), routingFixture()); err == nil {
		t.Fatal("unbounded advisor invocation accepted")
	}
	if _, err := AdviseRouting(context.Background(), nil, routingFixture()); err == nil {
		t.Fatal("missing advisor accepted")
	}
}

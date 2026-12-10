package runner

import (
	"fmt"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestProbeObservationFreshnessUsesExactDeclaredInterval(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	expires := at.Add(40 * time.Second)
	if freshProbeObservation(nil, at) {
		t.Fatal("absent observation was considered fresh")
	}
	for _, available := range []bool{false, true} {
		for _, tc := range []struct {
			name       string
			at, expiry string
			now        time.Time
			want       bool
		}{
			{"before-observation", at.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano), at.Add(-time.Nanosecond), false},
			{"at-observation", at.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano), at, true},
			{"before-expiry", at.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano), expires.Add(-time.Nanosecond), true},
			{"at-expiry", at.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano), expires, false},
			{"after-expiry", at.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano), expires.Add(time.Nanosecond), false},
			{"malformed-observation", "not-a-time", expires.Format(time.RFC3339Nano), at, false},
			{"malformed-expiry", at.Format(time.RFC3339Nano), "not-a-time", at, false},
			{"absent-observation-time", "", expires.Format(time.RFC3339Nano), at, false},
			{"absent-expiry", at.Format(time.RFC3339Nano), "", at, false},
		} {
			t.Run(fmt.Sprintf("available=%t/%s", available, tc.name), func(t *testing.T) {
				observation := &core.ResourceObservation{Available: available, At: tc.at, ExpiresAt: tc.expiry}
				if got := freshProbeObservation(observation, tc.now); got != tc.want {
					t.Fatalf("fresh=%t, want %t at %s", got, tc.want, tc.now)
				}
			})
		}
	}
}

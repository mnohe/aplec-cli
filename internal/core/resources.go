package core

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Resource defines a named admission constraint. Observations are bounded facts,
// never commands: imported probe code cannot become an executable native probe.
type Resource struct {
	AuthorityDirectory  string                 `json:"authority_directory,omitempty"`
	DefinitionID        string                 `json:"definition_id,omitempty"`
	DefinedAt           string                 `json:"defined_at,omitempty"`
	Name                string                 `json:"name"`
	Capacity            int                    `json:"capacity"`
	RequiresObservation bool                   `json:"requires_observation,omitempty"`
	ActivityProof       *ResourceActivityProof `json:"activity_proof,omitempty"`
	Observation         *ResourceObservation   `json:"observation,omitempty"`
}

// ResourceActivityProof applies to a resource whose authoritative positive
// availability observation establishes that the remote system was idle.
type ResourceActivityProof struct {
	IdleWhenProbeAvailable bool `json:"idle_when_probe_available"`
	GraceSeconds           int  `json:"grace_seconds"`
}

// ResourceObservation records a trusted scheduler's availability check and its
// expiry. Claims retain their leases when an observation expires; a fresh check
// is required before admitting another worker.
type ResourceObservation struct {
	Reason         string     `json:"reason,omitempty"`
	NeedsAttention bool       `json:"needs_attention,omitempty"`
	Available      bool       `json:"available"`
	At             string     `json:"at"`
	ExpiresAt      string     `json:"expires_at"`
	Evidence       []Evidence `json:"evidence"`
}

// ResourceCapacity returns a declared capacity, or the legacy exclusive lease.
func ResourceCapacity(s Snapshot, name string) int {
	if definition, ok := s.Resources[name]; ok {
		return definition.Capacity
	}
	return 1
}

// ResourceAvailability returns an admission diagnostic, or an empty string.
// Undefined resources retain the legacy local exclusive-lease behavior.
func ResourceAvailability(s Snapshot, name string, at time.Time) string {
	resource, defined := s.Resources[name]
	if !defined {
		if canonical := differingResourceSpelling(s.Resources, name); canonical != "" {
			return fmt.Sprintf("resource %q requires catalog spelling %q", name, canonical)
		}
		return ""
	}
	if resource.Observation == nil {
		if !resource.RequiresObservation {
			return ""
		}
		return "resource availability has not been observed: " + name
	}
	observed, e1 := time.Parse(time.RFC3339Nano, resource.Observation.At)
	expires, e2 := time.Parse(time.RFC3339Nano, resource.Observation.ExpiresAt)
	if e1 != nil || e2 != nil || observed.After(at) || !expires.After(at) {
		if !resource.RequiresObservation {
			return ""
		}
		return "resource availability observation is not current: " + name
	}
	if !resource.Observation.Available {
		if resource.Observation.Reason != "" {
			return resource.Observation.Reason
		}
		return "resource is unavailable: " + name
	}
	return ""
}

func evaluationTime(s Snapshot) time.Time {
	if !s.evaluationAt.IsZero() {
		return s.evaluationAt
	}
	return time.Now()
}

func resourceCapacityFull(s Snapshot, task Task, name string) bool {
	count := 0
	for _, other := range s.Tasks {
		if other.ID != task.ID && other.Claim != nil && contains(ClaimResources(other), name) {
			count++
		}
	}
	return count >= ResourceCapacity(s, name)
}

func validateResource(resource Resource) error {
	if resource.AuthorityDirectory != "" && !filepath.IsAbs(resource.AuthorityDirectory) {
		return fmt.Errorf("resource authority_directory must be absolute")
	}
	if (resource.DefinitionID == "") != (resource.DefinedAt == "") {
		return fmt.Errorf("resource definition identity and timestamp must be supplied together")
	}
	if resource.DefinedAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, resource.DefinedAt); err != nil {
			return fmt.Errorf("invalid resource definition time: %w", err)
		}
	}
	if err := validateTaskResources(Task{RequiredResources: []string{resource.Name}}); err != nil {
		return err
	}
	if resource.Capacity < 1 || resource.Capacity > 1024 {
		return fmt.Errorf("resource capacity must be between 1 and 1024")
	}
	if p := resource.ActivityProof; p != nil {
		if !p.IdleWhenProbeAvailable || !resource.RequiresObservation || p.GraceSeconds < 0 || uint64(p.GraceSeconds) > uint64((1<<63-1)/time.Second) {
			return fmt.Errorf("resource activity proof requires an idle-when-available observation and a representable nonnegative grace in seconds")
		}
	}
	if resource.Observation == nil {
		return nil
	}
	observed, e1 := time.Parse(time.RFC3339Nano, resource.Observation.At)
	expires, e2 := time.Parse(time.RFC3339Nano, resource.Observation.ExpiresAt)
	if e1 != nil || e2 != nil || !expires.After(observed) || expires.Sub(observed) > 24*time.Hour {
		return fmt.Errorf("resource observation needs offset timestamps and a positive expiry within 24 hours")
	}
	if resource.DefinedAt != "" {
		defined, _ := time.Parse(time.RFC3339Nano, resource.DefinedAt)
		if observed.Before(defined) {
			return fmt.Errorf("resource observation predates its current definition")
		}
	}
	if len(resource.Observation.Evidence) == 0 {
		return fmt.Errorf("resource observation requires evidence")
	}
	for _, evidence := range resource.Observation.Evidence {
		if strings.TrimSpace(evidence.Summary) == "" {
			return fmt.Errorf("resource observation evidence requires a summary")
		}
	}
	return nil
}

func differingResourceSpelling(catalog map[string]Resource, name string) string {
	for canonical := range catalog {
		if canonical != name && strings.EqualFold(canonical, name) {
			return canonical
		}
	}
	return ""
}

func validateResourceCatalog(catalog map[string]Resource) error {
	for name, resource := range catalog {
		if name != resource.Name {
			return fmt.Errorf("resource key differs from its name")
		}
		if other := differingResourceSpelling(catalog, name); other != "" {
			return fmt.Errorf("resource names %q and %q differ only in case", name, other)
		}
		if err := validateResource(resource); err != nil {
			return fmt.Errorf("resource %s: %w", name, err)
		}
	}
	return nil
}

func validateResourceSpelling(t Task, catalog map[string]Resource) error {
	if t.State == "ready" || t.State == "ongoing" || t.State == "waiting" {
		for _, names := range t.AdmissionResources {
			for _, name := range names {
				if _, ok := catalog[name]; !ok {
					return fmt.Errorf("admission resource %q requires a catalog definition", name)
				}
			}
		}
	}
	// Planning and historical records remain editable. Admission checks every
	// role and step before the task can enter the native execution queue.
	if len(catalog) == 0 || (t.State != "ready" && t.State != "ongoing" && t.State != "waiting") {
		return nil
	}
	uses := [][]string{t.RequiredResources, t.RequestedResources}
	for _, scoped := range t.RoleResources {
		uses = append(uses, scoped)
	}
	for _, scoped := range t.AdmissionResources {
		uses = append(uses, scoped)
	}
	for _, scoped := range t.StepResources {
		uses = append(uses, scoped)
	}
	for _, names := range uses {
		for _, name := range names {
			if _, defined := catalog[name]; !defined {
				if canonical := differingResourceSpelling(catalog, name); canonical != "" {
					return fmt.Errorf("resource %q requires catalog spelling %q", name, canonical)
				}
			}
		}
	}
	return nil
}

func editResource(s *Snapshot, r Request) error {
	if r.Resource == nil || r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("resource changes require Supervisor authority, original observation tokens, a resource and a reason")
	}
	resource := *r.Resource
	if r.Action == "resource.define" {
		if resource.Observation != nil {
			return fmt.Errorf("resource.define cannot assert availability; use resource.observe")
		}
		if prior, ok := s.Resources[resource.Name]; ok && prior.AuthorityDirectory != "" {
			if resource.AuthorityDirectory != "" && resource.AuthorityDirectory != prior.AuthorityDirectory {
				return fmt.Errorf("resource replacement cannot change its admission authority; settle and delete the resource before redefinition")
			}
			resource.AuthorityDirectory = prior.AuthorityDirectory
		}
		for _, task := range s.Tasks {
			if resource.Capacity != ResourceCapacity(*s, resource.Name) && task.Claim != nil && contains(ClaimResources(task), resource.Name) {
				return fmt.Errorf("release resource claims before changing their definition")
			}
		}
		resource.DefinitionID = r.OperationID
		resource.DefinedAt = evaluationTime(*s).UTC().Format(time.RFC3339Nano)
	} else {
		definition, ok := s.Resources[resource.Name]
		if !ok || resource.Observation == nil {
			return fmt.Errorf("observe requires a defined resource and an explicit observation")
		}
		observation := *resource.Observation
		observation.Evidence = slices.Clone(observation.Evidence)
		for i := range observation.Evidence {
			observation.Evidence[i].ExecutionKey = r.ExecutionKey
			observation.Evidence[i].At = observation.At
		}
		resource = definition
		resource.Observation = &observation
		at, e1 := time.Parse(time.RFC3339Nano, observation.At)
		expires, e2 := time.Parse(time.RFC3339Nano, observation.ExpiresAt)
		if e1 != nil || e2 != nil || at.After(evaluationTime(*s)) || !expires.After(evaluationTime(*s)) {
			return fmt.Errorf("resource observation must be current at the guarded operation")
		}
		if resource.DefinedAt != "" {
			defined, _ := time.Parse(time.RFC3339Nano, resource.DefinedAt)
			if at.Before(defined) {
				return fmt.Errorf("resource observation predates its current definition")
			}
		}
		if prior := definition.Observation; prior != nil {
			priorAt, err := time.Parse(time.RFC3339Nano, prior.At)
			if err != nil || !at.After(priorAt) {
				return fmt.Errorf("resource observation must be newer than the retained observation")
			}
		}
	}
	if err := validateResource(resource); err != nil {
		return err
	}
	if s.Resources == nil {
		s.Resources = map[string]Resource{}
	}
	s.Resources[resource.Name] = resource
	return nil
}

func bindResourceAuthority(s *Snapshot, r Request) error {
	if r.Resource == nil || r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || !filepath.IsAbs(r.Resource.AuthorityDirectory) {
		return fmt.Errorf("resource binding requires its exact resource, absolute authority, original observations and reason")
	}
	resource, ok := s.Resources[r.Resource.Name]
	if !ok {
		return fmt.Errorf("unknown resource")
	}
	if resource.AuthorityDirectory != "" && resource.AuthorityDirectory != r.Resource.AuthorityDirectory {
		return fmt.Errorf("resource is already bound to another admission authority: %s", resource.AuthorityDirectory)
	}
	resource.AuthorityDirectory = r.Resource.AuthorityDirectory
	s.Resources[resource.Name] = resource
	return nil
}

func deleteResource(s *Snapshot, r Request) error {
	if r.Resource == nil || r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("resource deletion requires its exact name, original observations and a reason")
	}
	name := r.Resource.Name
	if _, ok := s.Resources[name]; !ok {
		return fmt.Errorf("unknown resource %q", name)
	}
	for _, task := range s.Tasks {
		uses := contains(TaskResourceChecks(task), name) || contains(ClaimResources(task), name)
		for _, names := range task.RoleResources {
			uses = uses || contains(names, name)
		}
		for _, names := range task.StepResources {
			uses = uses || contains(names, name)
		}
		for _, names := range task.AdmissionResources {
			uses = uses || contains(names, name)
		}
		if uses {
			return fmt.Errorf("resource %q is still referenced by task %s", name, task.ID)
		}
	}
	delete(s.Resources, name)
	return nil
}

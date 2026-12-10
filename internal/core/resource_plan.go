package core

import (
	"encoding/json"
	"fmt"

	"github.com/mnohe/aplec/internal/userdocument"
)

// ResourcePlan edits reservations and admission checks independently. Omission
// retains a map; an explicit empty map clears it.
type ResourcePlan struct {
	RoleResources      map[string][]string `json:"role_resources,omitempty"`
	AdmissionResources map[string][]string `json:"admission_resources,omitempty"`
}

// DecodeResourcePlan also accepts the original direct role-to-resource map.
func DecodeResourcePlan(raw []byte) (ResourcePlan, error) {
	normalised, err := userdocument.JSON(raw)
	if err != nil {
		return ResourcePlan{}, err
	}
	decode := func(dest any) error {
		return json.Unmarshal(normalised, dest)
	}
	var fields map[string]json.RawMessage
	if err := decode(&fields); err != nil {
		return ResourcePlan{}, err
	}
	if fields == nil {
		return ResourcePlan{}, fmt.Errorf("resource plan must be an explicit object")
	}
	var plan ResourcePlan
	_, role := fields["role_resources"]
	_, admission := fields["admission_resources"]
	if role || admission {
		for key := range fields {
			if key != "role_resources" && key != "admission_resources" {
				return plan, fmt.Errorf("unknown resource plan field %q", key)
			}
		}
		if err := decode(&plan); err != nil {
			return plan, err
		}
		if plan.RoleResources == nil && plan.AdmissionResources == nil {
			return plan, fmt.Errorf("resource plan needs an explicit map")
		}
	} else {
		if err := decode(&plan.RoleResources); err != nil {
			return plan, err
		}
	}
	if err := validateTaskResources(Task{RoleResources: plan.RoleResources, AdmissionResources: plan.AdmissionResources}); err != nil {
		return plan, err
	}
	return plan, nil
}

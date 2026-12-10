package core

// AdmissionResourcesForRole lists availability declarations checked before a
// phase starts. Unlike TaskResources these declarations never reserve a slot.
// The operation that actually uses a resource must acquire its own scoped lease.
func AdmissionResourcesForRole(t Task, role string) []string {
	return append([]string(nil), t.AdmissionResources[role]...)
}

// TaskResourceChecks combines admission declarations and reserved resources for
// the current phase. Callers must still use TaskResources when acquiring leases.
func TaskResourceChecks(t Task) []string {
	role := "implementer"
	if t.Submitted {
		role = "verifier"
	}
	if t.Claim != nil {
		role = t.Claim.Role
	}
	names := TaskResources(t)
	for _, name := range AdmissionResourcesForRole(t, role) {
		names = appendUnique(names, name)
	}
	if t.WaitGate != nil && t.WaitGate.Kind == "resource" && t.WaitGate.Operation {
		names = appendUnique(names, t.WaitGate.Value)
	}
	return names
}

func isAdmissionResource(t Task, name string) bool {
	role := "implementer"
	if t.Submitted {
		role = "verifier"
	}
	if t.Claim != nil {
		role = t.Claim.Role
	}
	return contains(t.AdmissionResources[role], name)
}

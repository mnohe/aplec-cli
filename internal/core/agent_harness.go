package core

// ValidAgentHarnessName validates a portable reference without resolving any
// machine executable. Empty means inherit the enclosing configuration.
func ValidAgentHarnessName(name string) bool {
	if len(name) > 80 || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// SelectedAgentHarness resolves portable task and product references. Operation
// overrides and machine defaults are resolved by the trusted launcher registry.
func SelectedAgentHarness(s Snapshot, t Task) string {
	if t.AgentHarness != "" {
		return t.AgentHarness
	}
	return s.AgentHarness
}

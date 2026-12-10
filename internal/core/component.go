package core

// ValidComponent checks a logical execution target, not a path or authority.
// The wildcard belongs only to trusted command configuration.
func ValidComponent(name string) bool {
	return name == "" || name != "*" && len(name) <= 256 && validID(name) && validGrouping(name)
}

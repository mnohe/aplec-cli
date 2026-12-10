package runner

// MatchesComponent requires an explicit component or a deliberately configured
// wildcard. An unscoped command cannot silently route another component's work.
func (c Command) MatchesComponent(component string) bool {
	return c.Component == "*" || c.Component == component
}

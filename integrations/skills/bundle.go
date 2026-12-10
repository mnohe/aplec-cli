// Package skills embeds database-local agent guidance in the installed binary.
package skills

import _ "embed"

// Tracking is self-contained so a restored database needs no source checkout.
//
//go:embed aplec-tracking/SKILL.md
var Tracking string

const Version = "1"

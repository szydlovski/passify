// Package passify holds what belongs to the whole repository and has to be
// embedded from its root.
package passify

import _ "embed"

// Changelog is CHANGELOG.md: what every version up to this build changed.
//
//go:embed CHANGELOG.md
var Changelog string

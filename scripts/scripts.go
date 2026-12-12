// Package scripts embeds install.sh, so a running Passify can hand it out
// (GET /install.sh): agents install from their main server, even when the
// release repository is private.
package scripts

import _ "embed"

//go:embed install.sh
var Install []byte

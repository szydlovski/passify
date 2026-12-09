//go:build !embedpanel

package web

import "io/fs"

// Panel is nil without -tags embedpanel; passifyd then serves web/dist or
// PASSIFY_PANEL from disk.
func Panel() fs.FS { return nil }

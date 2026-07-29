// Package values embeds the audited, secret-free default Helm values.
package values

import "embed"

// Files contains all component default values.
//
//go:embed *.yaml
var Files embed.FS

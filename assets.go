// Package assets holds files embedded from the repository root.
package assets

import _ "embed"

// DefaultConfig is the committed template used when no build-time config.json
// was embedded.
//
//go:embed config-default.json
var DefaultConfig []byte

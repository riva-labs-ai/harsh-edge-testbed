// Package profiles embeds the built-in environment profiles.
package profiles

import "embed"

// FS holds the built-in profile YAML files.
//
//go:embed *.yaml
var FS embed.FS

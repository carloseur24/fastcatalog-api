// Package migrations embeds the SQL migrations so the binary can apply them
// without shipping the source tree.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS

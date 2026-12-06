// Package migrations embeds the forward-only SQL migrations applied by `paymesh migrate`.
package migrations

import "embed"

// FS holds NNNN_name.sql files, applied in lexical order.
//
//go:embed *.sql
var FS embed.FS

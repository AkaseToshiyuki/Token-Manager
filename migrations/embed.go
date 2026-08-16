// Package migrations exposes the database migrations embedded in the
// TokenManager binary.
package migrations

import "embed"

// FS contains every versioned SQL migration in this directory.
//
//go:embed *.sql
var FS embed.FS

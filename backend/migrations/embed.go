// Package migrations embeds the SQL migration files into the backend binary so
// the same image can both serve the API and apply the schema.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS

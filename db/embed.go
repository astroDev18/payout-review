// Package dbfiles embeds the migrations, so every binary carries the schema it was built for.
package dbfiles

import "embed"

//go:embed migrations/*.sql
var Migrations embed.FS

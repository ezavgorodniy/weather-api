// Package lookuplog records every weather lookup response in MySQL. The table is defined by
// the golang-migrate migrations in migrations/, and sqlc generates the queries in sqlcdb
// from those migrations and queries/.
package lookuplog

//go:generate go tool sqlc generate

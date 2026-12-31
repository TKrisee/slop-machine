//go:build !sqlite_fts5

package store

// The search needs SQLite's full-text search, which its Go package has only with this tag.
var _ = build_with_tags_sqlite_fts5

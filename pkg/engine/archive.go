package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// ArchiveReviews creates an independent, compact SQLite snapshot. The source
// can still be used by older clients that only understand inline metadata.
func ArchiveReviews(ctx context.Context, source, destination string) (int, error) {
	if source == "" || source == ":memory:" {
		return 0, fmt.Errorf("a source database file is required")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		return 0, fmt.Errorf("destination must be a new file: %s", destination)
	}
	path, err := filepath.Abs(source)
	if err != nil {
		return 0, err
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	src, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return 0, err
	}
	defer src.Close()
	var count int
	if err := src.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('tasks','events','namespaces')").Scan(&count); err != nil {
		return 0, err
	}
	if count != 3 {
		return 0, fmt.Errorf("not an AgentFlow database")
	}
	dir, err := os.MkdirTemp(filepath.Dir(destination), ".agentflow-archive-*")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	snapshot := filepath.Join(dir, "snapshot.db")
	if _, err = src.ExecContext(ctx, "VACUUM INTO ?", snapshot); err != nil {
		return 0, err
	}
	db, err := openSQLite(snapshot)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	archived := 0
	for _, table := range []string{"tasks", "events"} {
		n, err := archiveRows(ctx, db, table)
		if err != nil {
			return 0, err
		}
		archived += n
	}
	if _, err = db.ExecContext(ctx, "VACUUM"); err != nil {
		return 0, err
	}
	var check string
	if err = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil {
		return 0, err
	}
	if check != "ok" {
		return 0, fmt.Errorf("archive integrity: %s", check)
	}
	if err = db.Close(); err != nil {
		return 0, err
	}
	// Publish the completed file atomically without replacing another export.
	if err = os.Link(snapshot, destination); err != nil {
		return 0, err
	}
	return archived, nil
}

// Page by rowid on the private snapshot. Close each cursor before the next
// write and never hold a slice of large legacy rows in memory.
func archiveRows(ctx context.Context, db *sql.DB, table string) (int, error) {
	query := "SELECT rowid,namespace_id,metadata FROM " + table + " WHERE rowid>? AND review_blob='' AND octet_length(metadata)>? ORDER BY rowid LIMIT 1"
	update := "UPDATE " + table + " SET metadata=?,review_blob=? WHERE rowid=?"
	var last int64
	count := 0
	for {
		var ns, raw string
		err := db.QueryRowContext(ctx, query, last, MaxInlineDiffBytes).Scan(&last, &ns, &raw)
		if err == sql.ErrNoRows {
			return count, nil
		}
		if err != nil {
			return 0, err
		}
		var meta map[string]string
		if err = json.Unmarshal([]byte(raw), &meta); err != nil {
			return 0, fmt.Errorf("%s row %d: %w", table, last, err)
		}
		if len(meta["review.diff"]) <= MaxInlineDiffBytes {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return 0, err
		}
		small, ref, err := storeMetadata(tx, ns, meta, false)
		if err == nil {
			_, err = tx.ExecContext(ctx, update, small, ref, last)
		}
		if err != nil {
			tx.Rollback()
			return 0, err
		}
		if err = tx.Commit(); err != nil {
			return 0, err
		}
		count++
	}
}

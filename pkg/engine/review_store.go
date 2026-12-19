package engine

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"strings"
)

// MaxInlineDiffBytes bounds inline review text without discarding the full diff.
const MaxInlineDiffBytes = 100 * 1024

const maxCachedMetadataBytes = 8 * 1024

// Serialize the schema check with the ALTERs across simultaneously starting clients.
func addReviewColumns(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"tasks", "events"} {
		var count int
		if err := tx.QueryRow("SELECT count(*) FROM pragma_table_info(?) WHERE name='review_blob'", table).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := tx.Exec("ALTER TABLE " + table + " ADD COLUMN review_blob TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func storeMetadata(tx *sql.Tx, ns string, meta map[string]string, inline bool) (string, string, error) {
	diff := meta["review.diff"]
	if inline || len(diff) <= MaxInlineDiffBytes {
		return mustMarshalJSON(meta), "", nil
	}
	ref := fmt.Sprintf("%x", sha256.Sum256([]byte(diff)))
	var exists bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM review_blobs WHERE namespace_id=? AND digest=?)", ns, ref).Scan(&exists); err != nil {
		return "", "", err
	}
	if !exists {
		var buf bytes.Buffer
		writer, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		if err != nil {
			return "", "", err
		}
		if _, err = io.Copy(writer, strings.NewReader(diff)); err != nil {
			return "", "", err
		}
		if err = writer.Close(); err != nil {
			return "", "", err
		}
		if _, err = tx.Exec("INSERT INTO review_blobs(namespace_id,digest,body) VALUES(?,?,?)", ns, ref, buf.Bytes()); err != nil {
			return "", "", err
		}
	}
	small := cloneStringMap(meta)
	delete(small, "review.diff")
	return mustMarshalJSON(small), ref, nil
}

func restoreMetadata(raw, ref string, body []byte) (map[string]string, error) {
	meta := mustUnmarshalStringMap(raw)
	if ref == "" {
		return meta, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("read archived review %s: %w", ref, err)
	}
	defer reader.Close()
	var diff strings.Builder
	hash := sha256.New()
	if _, err = io.Copy(io.MultiWriter(&diff, hash), reader); err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != ref {
		return nil, fmt.Errorf("archived review %s checksum mismatch", ref)
	}
	meta = ensureMap(meta)
	meta["review.diff"] = diff.String()
	return meta, nil
}

// Never put hydrated data back into the long-lived task cache.
func (e *Engine) taskCopy(ctx context.Context, t *Task, omitDiff bool) (*Task, error) {
	item := cloneTask(t)
	if item.metadataDeferred {
		var raw, ref string
		var body []byte
		err := e.db.QueryRowContext(ctx, `SELECT
			CASE WHEN ?1 AND t.review_blob='' AND json_valid(t.metadata)
				THEN json_remove(t.metadata, '$."review.diff"') ELSE t.metadata END,
			t.review_blob,b.body FROM tasks t
			LEFT JOIN review_blobs b ON b.namespace_id=t.namespace_id AND b.digest=t.review_blob AND NOT ?1
			WHERE t.namespace_id=? AND t.id=?`, omitDiff, t.NamespaceID, t.ID).Scan(&raw, &ref, &body)
		if err != nil {
			return nil, err
		}
		if omitDiff {
			ref = ""
		}
		item.Metadata, err = restoreMetadata(raw, ref, body)
		if err != nil {
			return nil, err
		}
		item.metadataDeferred = false
	}
	if omitDiff {
		delete(item.Metadata, "review.diff")
	}
	return item, nil
}

func metadataTooLarge(meta map[string]string) bool {
	size := 0
	for key, value := range meta {
		size += len(key) + len(value)
		if size > maxCachedMetadataBytes {
			return true
		}
	}
	return false
}

func (e *Engine) persistTask(ctx context.Context, t *Task, ev *Event, create bool) error {
	var events []Event
	if ev != nil {
		events = []Event{*ev}
	}
	return e.persistTasks(ctx, []*Task{t}, events, create)
}

// Commit the task, its diff and its event together before publishing the changes.
func (e *Engine) persistTasks(ctx context.Context, tasks []*Task, events []Event, create bool) error {
	if e.db != nil {
		tx, err := e.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		writeTask := updateTask
		if create {
			writeTask = insertTask
		}
		for i, t := range tasks {
			if err := writeTask(tx, t, e.inlineReviews); err != nil {
				return fmt.Errorf("persist task %s: %w", t.ID, err)
			}
			if events != nil {
				if err := insertEvent(tx, t.NamespaceID, t.ID, events[i], e.inlineReviews); err != nil {
					return fmt.Errorf("persist event for %s: %w", t.ID, err)
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	for i, t := range tasks {
		if e.tasks[t.NamespaceID] == nil {
			e.tasks[t.NamespaceID] = make(map[string]*Task)
		}
		cached := cloneTask(t)
		if e.db != nil && metadataTooLarge(t.Metadata) {
			cached.Metadata = nil
			cached.metadataDeferred = true
		}
		e.tasks[t.NamespaceID][t.ID] = cached
		if e.db == nil && events != nil {
			e.appendEventLocked(t.NamespaceID, t.ID, events[i])
		}
	}
	return nil
}

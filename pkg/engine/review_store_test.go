package engine

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func reviewEngine(t *testing.T, path string) *Engine {
	t.Helper()
	e, err := NewEngine(NewEngineConfig{DBPath: path})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Close()) })
	return e
}

func TestReviewStorageAndHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	e := reviewEngine(t, path)
	_, err := e.CreateNamespace(ctx, CreateNamespaceRequest{ID: "ns", Name: "reviews"})
	require.NoError(t, err)
	diff := strings.Repeat("差异\n", 20000)
	meta := map[string]string{"review.diff": diff, "review.commit": "abc"}
	_, err = e.CreateTask(ctx, CreateTaskRequest{NamespaceID: "ns", ID: "task", Metadata: meta})
	require.NoError(t, err)
	_, err = e.TransitionTask(ctx, "ns", "task", TransStart, meta)
	require.NoError(t, err)
	_, err = e.UpdateTask(ctx, "ns", "task", UpdateTaskRequest{Metadata: map[string]string{"label": "test"}})
	require.NoError(t, err)
	require.Empty(t, e.tasks["ns"]["task"].Metadata)
	require.Empty(t, e.history["ns"])
	var blobs, size int
	require.NoError(t, e.db.QueryRow("SELECT count(*),sum(length(body)) FROM review_blobs").Scan(&blobs, &size))
	require.Equal(t, 1, blobs)
	require.Less(t, size, len(diff))
	require.NoError(t, e.Close())

	e = reviewEngine(t, path)
	task, err := e.GetTask(ctx, "ns", "task")
	require.NoError(t, err)
	require.Equal(t, diff, task.Metadata["review.diff"])
	require.Equal(t, "test", task.Metadata["label"])
	events, err := e.GetHistory(ctx, "ns", "task")
	require.NoError(t, err)
	require.Len(t, events, 2)
	require.Equal(t, TaskAssigned, events[0].ToState)
	require.Equal(t, TaskExecuting, events[1].ToState)
	require.Equal(t, meta, events[0].Metadata)
	require.Equal(t, meta, events[1].Metadata)
	require.Empty(t, e.tasks["ns"]["task"].Metadata)
	require.Empty(t, e.history["ns"])

	_, err = e.db.Exec("UPDATE review_blobs SET body=x'00'")
	require.NoError(t, err)
	tasks, err := e.QueryTasks(ctx, TaskQuery{NamespaceID: "ns", OmitReviewDiff: true})
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.NotContains(t, tasks[0].Metadata, "review.diff")
	require.Equal(t, "abc", tasks[0].Metadata["review.commit"])
	_, err = e.GetTask(ctx, "ns", "task")
	require.Error(t, err)
	_, err = e.GetHistory(ctx, "ns", "task")
	require.Error(t, err)
	require.NoError(t, e.DeleteNamespace(ctx, "ns", true))
	require.NoError(t, e.db.QueryRow("SELECT count(*) FROM review_blobs").Scan(&blobs))
	require.Zero(t, blobs)
}

func TestReviewTransactionRollsBack(t *testing.T) {
	ctx := context.Background()
	e := reviewEngine(t, ":memory:")
	_, err := e.CreateNamespace(ctx, CreateNamespaceRequest{ID: "ns", Name: "reviews"})
	require.NoError(t, err)
	_, err = e.CreateTask(ctx, CreateTaskRequest{NamespaceID: "ns", ID: "task"})
	require.NoError(t, err)
	_, err = e.db.Exec("CREATE TRIGGER fail BEFORE INSERT ON events WHEN NEW.task_id!='a' BEGIN SELECT RAISE(ABORT,'blocked'); END")
	require.NoError(t, err)
	meta := map[string]string{"review.diff": strings.Repeat("a", MaxInlineDiffBytes+1)}
	_, err = e.TransitionTask(ctx, "ns", "task", TransStart, meta)
	require.ErrorContains(t, err, "blocked")
	_, err = e.CreateTaskBatch(ctx, CreateTaskBatchRequest{NamespaceID: "ns", Tasks: []BatchTaskItem{{ID: "a", Metadata: meta}, {ID: "b"}}})
	require.ErrorContains(t, err, "blocked")
	require.Len(t, e.tasks["ns"], 1)
	require.Equal(t, TaskAssigned, e.tasks["ns"]["task"].State)
	var tasks, events, blobs int
	require.NoError(t, e.db.QueryRow("SELECT (SELECT count(*) FROM tasks),(SELECT count(*) FROM events),(SELECT count(*) FROM review_blobs)").Scan(&tasks, &events, &blobs))
	require.Equal(t, 1, tasks)
	require.Equal(t, 1, events)
	require.Zero(t, blobs)
}

func TestArchiveLegacyReviews(t *testing.T) {
	ctx := context.Background()
	folder := t.TempDir()
	src := filepath.Join(folder, "旧 state #1.db")
	dst := filepath.Join(folder, "snapshot.db")
	e := reviewEngine(t, src)
	_, err := e.CreateNamespace(ctx, CreateNamespaceRequest{ID: "ns", Name: "legacy"})
	require.NoError(t, err)
	_, err = e.CreateTask(ctx, CreateTaskRequest{NamespaceID: "ns", ID: "task"})
	require.NoError(t, err)
	meta := map[string]string{"review.diff": strings.Repeat("大", MaxInlineDiffBytes), "other": "preserved"}
	for _, table := range []string{"tasks", "events"} {
		_, err = e.db.Exec("ALTER TABLE " + table + " DROP COLUMN review_blob")
		require.NoError(t, err)
		_, err = e.db.Exec("UPDATE "+table+" SET metadata=?", mustMarshalJSON(meta))
		require.NoError(t, err)
	}
	require.NoError(t, e.Close())
	count, err := ArchiveReviews(ctx, src, dst)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	_, err = ArchiveReviews(ctx, src, dst)
	require.Error(t, err)
	for _, path := range []string{src, dst} {
		db := reviewEngine(t, path)
		var inline bool
		require.NoError(t, db.db.QueryRow("SELECT review_blob='' FROM tasks").Scan(&inline))
		require.Equal(t, path == src, inline)
		require.True(t, db.tasks["ns"]["task"].metadataDeferred)
		tasks, err := db.ListTasks(ctx, "ns", StateFilter{OmitReviewDiff: true})
		require.NoError(t, err)
		require.Len(t, tasks, 1)
		require.Equal(t, map[string]string{"other": "preserved"}, tasks[0].Metadata)
		task, err := db.GetTask(ctx, "ns", "task")
		require.NoError(t, err)
		require.Equal(t, meta, task.Metadata)
		history, err := db.GetHistory(ctx, "ns", "task")
		require.NoError(t, err)
		require.Len(t, history, 1)
		require.Equal(t, meta, history[0].Metadata)
	}
}

func TestSharedDatabaseKeepsNewReviewsInline(t *testing.T) {
	ctx := context.Background()
	e, err := NewEngine(NewEngineConfig{DBPath: ":memory:", InlineReviews: true})
	require.NoError(t, err)
	defer e.Close()
	_, err = e.CreateNamespace(ctx, CreateNamespaceRequest{ID: "ns", Name: "shared"})
	require.NoError(t, err)
	meta := map[string]string{"review.diff": strings.Repeat("z", MaxInlineDiffBytes+1)}
	_, err = e.CreateTask(ctx, CreateTaskRequest{NamespaceID: "ns", ID: "task", Metadata: meta})
	require.NoError(t, err)
	require.True(t, e.tasks["ns"]["task"].metadataDeferred)
	for _, table := range []string{"tasks", "events"} {
		var raw string
		require.NoError(t, e.db.QueryRow("SELECT metadata FROM "+table).Scan(&raw))
		require.Equal(t, meta, mustUnmarshalStringMap(raw))
	}
}

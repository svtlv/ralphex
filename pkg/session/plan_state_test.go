package session

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testPlanState() PlanState {
	return PlanState{
		Version:  PlanStateVersion,
		TaskHash: "9f86d081884c7d65",
		Started:  time.Date(2026, 12, 7, 10, 30, 0, 123, time.UTC),
		Question: "Which cache?",
		Options:  []string{"redis", "memory"},
	}
}

func newTestPlanStateStore(t *testing.T) *PlanStateStore {
	t.Helper()
	return NewPlanStateStore(filepath.Join(t.TempDir(), "progress-plan-cache.txt"))
}

func TestPlanStatePath(t *testing.T) {
	tests := []struct{ progress, want string }{
		{progress: "progress-cache.txt", want: "plan-state-cache.json"},
		{progress: "progress.txt", want: "plan-state.json"},
	}
	for _, tc := range tests {
		t.Run(tc.progress, func(t *testing.T) {
			dir := t.TempDir()
			progress := filepath.Join(dir, tc.progress)
			assert.Equal(t, filepath.Join(dir, tc.want), PlanStatePath(progress))
			assert.Equal(t, filepath.Join(dir, tc.want), NewPlanStateStore(progress).Path())
		})
	}
}

func TestPlanStateStore_RoundTrip(t *testing.T) {
	base := PlanState{TaskHash: "abc", Started: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}
	withDraft, withPlan := base, base
	withDraft.Draft = "# Plan\n\n### Task 1: add <cache> & \"tests\"\n"
	withPlan.PlanFile = "20261207-add-cache.md"
	withRevision := testPlanState() // a revision can wait beside a question
	withRevision.Revision = &PlanRevision{Draft: "# Design\n", Feedback: "shorter", Problems: []string{"no goal"}, SendBacks: 2}

	tests := []struct {
		name  string
		state PlanState
	}{
		{name: "question", state: testPlanState()},
		{name: "draft", state: withDraft},
		{name: "plan file", state: withPlan},
		{name: "no open item", state: base},
		{name: "question and revision", state: withRevision},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPlanStateStore(t)
			require.NoError(t, store.Write(tc.state))

			got, ok, err := store.Read()
			require.NoError(t, err)
			assert.True(t, ok)
			want := tc.state
			want.Version = PlanStateVersion
			assert.Equal(t, want, got)
			assert.Equal(t, []string{"plan-state-plan-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
		})
	}
}

func TestPlanStateStore_FileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows has no unix file modes")
	}
	store := newTestPlanStateStore(t)
	require.NoError(t, store.Write(testPlanState()))

	info, err := os.Stat(store.Path())
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
}

func TestPlanStateStore_LeftoverTempFile(t *testing.T) {
	leave := func(t *testing.T, store *PlanStateStore) {
		t.Helper()
		require.NoError(t, os.WriteFile(store.tempPath(), []byte("partial"), 0o600))
	}

	t.Run("write replaces the leftover", func(t *testing.T) {
		store := newTestPlanStateStore(t)
		leave(t, store)
		require.NoError(t, store.Write(testPlanState()))
		assert.Equal(t, []string{"plan-state-plan-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("clear removes the state and the leftover", func(t *testing.T) {
		store := newTestPlanStateStore(t)
		require.NoError(t, store.Write(testPlanState()))
		leave(t, store)
		require.NoError(t, store.Clear())
		assert.Empty(t, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("clear without files", func(t *testing.T) {
		require.NoError(t, newTestPlanStateStore(t).Clear())
	})
}

func TestPlanStateStore_Write(t *testing.T) {
	tests := []struct {
		name   string
		change func(st *PlanState)
		want   string
	}{
		{name: "empty task hash", change: func(st *PlanState) { st.TaskHash = "" }, want: "empty task hash"},
		{name: "zero start time", change: func(st *PlanState) { st.Started = time.Time{} }, want: "zero start time"},
		{name: "two open items", change: func(st *PlanState) { st.Draft = "d" }, want: "more than one open item"},
		{name: "question without options", change: func(st *PlanState) { st.Options = nil }, want: "question without options"},
		{name: "revision without a draft", change: func(st *PlanState) { st.Revision = &PlanRevision{Feedback: "f"} },
			want: "revision without a draft"},
		{name: "revision and draft", change: func(st *PlanState) {
			st.Question, st.Draft, st.Revision = "", "d", &PlanRevision{Draft: "d"}
		}, want: "revision beside a draft or a plan file"},
		{name: "revision and plan file", change: func(st *PlanState) {
			st.Question, st.PlanFile, st.Revision = "", "x.md", &PlanRevision{Draft: "d"}
		}, want: "revision beside a draft or a plan file"},
		{name: "plan path", change: func(st *PlanState) { st.Question, st.PlanFile = "", "../x.md" }, want: "not a base name"},
		{name: "plan name outside UTF-8", change: func(st *PlanState) { st.Question, st.PlanFile = "", "a\xff.md" },
			want: "not a base name"},
	}

	for _, tc := range tests {
		t.Run("refusal keeps the old file: "+tc.name, func(t *testing.T) {
			store := newTestPlanStateStore(t)
			require.NoError(t, store.Write(testPlanState()))

			st := testPlanState()
			tc.change(&st)
			require.ErrorContains(t, store.Write(st), tc.want)

			got, ok, err := store.Read()
			require.NoError(t, err)
			assert.True(t, ok)
			assert.Equal(t, testPlanState(), got)
		})
	}

	t.Run("publish failure", func(t *testing.T) {
		store := newTestPlanStateStore(t)
		errRename := errors.New("rename refused")
		stubRenameFile(t, func(string, string) error { return errRename })

		err := store.Write(testPlanState())
		require.ErrorIs(t, err, errRename)
		require.ErrorContains(t, err, "publish plan state record")
		assert.Empty(t, dirNames(t, filepath.Dir(store.Path())))
	})
}

func TestPlanStateStore_Read(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		got, ok, err := newTestPlanStateStore(t).Read()
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Equal(t, PlanState{}, got)
	})

	const head = `{"version":1,"task_hash":"abc","started":"2026-12-07T10:00:00Z"`
	invalid := []struct {
		name    string
		content string
		cause   string
	}{
		{name: "empty file", content: "", cause: "invalid content"},
		{name: "bad JSON", content: `{"version":1,`, cause: "invalid content"},
		{name: "bad start time", content: `{"version":1,"task_hash":"abc","started":"secret"}`, cause: "invalid content"},
		{name: "unknown version", content: `{"version":2,"task_hash":"abc"}`, cause: "unknown plan state record version 2"},
		{name: "unknown key", content: head + `,"session_id":"x"}`, cause: "invalid content"},
		{name: "repeated key", content: head + `,"draft":"a","Draft":"b"}`, cause: "invalid content"},
		{name: "empty task hash", content: `{"version":1,"started":"2026-12-07T10:00:00Z"}`, cause: "empty task hash"},
		{name: "zero start time", content: `{"version":1,"task_hash":"abc"}`, cause: "zero start time"},
		{name: "question and draft", content: head + `,"question":"q","options":["a"],"draft":"d"}`,
			cause: "more than one open item"},
		{name: "draft and plan file", content: head + `,"draft":"d","plan_file":"a.md"}`, cause: "more than one open item"},
		{name: "question without options", content: head + `,"question":"q"}`, cause: "question without options"},
		{name: "revision without a draft", content: head + `,"revision":{"feedback":"f"}}`, cause: "revision without a draft"},
		{name: "revision and draft", content: head + `,"draft":"d","revision":{"draft":"d"}}`,
			cause: "revision beside a draft or a plan file"},
		{name: "unknown revision key", content: head + `,"revision":{"draft":"d","session_id":"x"}}`, cause: "invalid content"},
		{name: "repeated revision key", content: head + `,"revision":{"draft":"a","Draft":"b"}}`, cause: "invalid content"},
		{name: "plan file with a directory", content: head + `,"plan_file":"sub/a.md"}`, cause: "not a base name"},
		{name: "absolute plan file", content: head + `,"plan_file":"/etc/passwd"}`, cause: "not a base name"},
		{name: "plan file parent", content: head + `,"plan_file":".."}`, cause: "not a base name"},
		{name: "plan file root", content: head + `,"plan_file":"/"}`, cause: "not a base name"},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPlanStateStore(t)
			require.NoError(t, os.WriteFile(store.Path(), []byte(tc.content), 0o600))

			got, ok, err := store.Read()
			require.ErrorIs(t, err, ErrDiscarded)
			require.ErrorContains(t, err, tc.cause)
			assert.NotContains(t, err.Error(), "secret")
			assert.False(t, ok)
			assert.Equal(t, PlanState{}, got)
			assert.NoFileExists(t, store.Path())
		})
	}

	t.Run("discard failure does not report a discard", func(t *testing.T) {
		store := newTestPlanStateStore(t)
		require.NoError(t, os.WriteFile(store.Path(), []byte("bad"), 0o600))
		errRemove := errors.New("remove refused")
		stubRemoveFile(t, func(string) error { return errRemove })

		_, ok, err := store.Read()
		require.ErrorIs(t, err, errRemove)
		require.NotErrorIs(t, err, ErrDiscarded)
		assert.False(t, ok)
	})

	t.Run("read error keeps the file", func(t *testing.T) {
		store := newTestPlanStateStore(t)
		blockPath(t, store.Path())

		_, ok, err := store.Read()
		require.ErrorContains(t, err, "read plan state record")
		assert.False(t, ok)
		assert.DirExists(t, store.Path())
	})
}

// the progress file name is legal, but the longer plan state name is not
func TestPlanStateStore_ClearNameTooLong(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows reports another error for a long name")
	}
	progress := filepath.Join(t.TempDir(), "progress-"+strings.Repeat("a", 242)+".txt")

	require.NoError(t, NewPlanStateStore(progress).Clear())
}

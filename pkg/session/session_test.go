package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/status"
)

const testID = "6f1c2c1e-6a5b-4b77-9d0e-2f0c1d1b8a11"

func testRecord() Record {
	return Record{
		Version:    Version,
		Phase:      status.PhaseTask,
		Step:       "task-3",
		Executor:   "claude",
		Command:    "agrouter",
		SessionID:  testID,
		Started:    time.Date(2026, 12, 3, 14, 2, 11, 0, time.UTC),
		PlanFile:   "docs/plans/20261203-cache.md",
		PlanHash:   "sha256:9b1d",
		Branch:     "cache",
		BaseRef:    "main",
		BaseCommit: "5e0a77b1",
		Head:       "c6e65df0",
		TimedOut:   true,
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(filepath.Join(t.TempDir(), "progress-cache.txt"))
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// blockPath puts a non-empty directory at path, so a rename over it, a read and a remove all fail.
func blockPath(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.Mkdir(path, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(path, "keep"), []byte("x"), 0o600))
}

func stubRemoveFile(t *testing.T, fn func(string) error) {
	t.Helper()
	orig := removeFile
	removeFile = fn
	t.Cleanup(func() { removeFile = orig })
}

func stubRenameFile(t *testing.T, fn func(string, string) error) {
	t.Helper()
	orig := renameFile
	renameFile = fn
	t.Cleanup(func() { renameFile = orig })
}

func TestRecord_Mismatch(t *testing.T) {
	tests := []struct {
		name   string
		change func(r *Record, s *State)
		want   string
	}{
		{name: "full match", change: func(*Record, *State) {}, want: ""},
		{name: "version", change: func(r *Record, _ *State) { r.Version = 2 }, want: "unknown version"},
		{name: "malformed id", change: func(r *Record, _ *State) { r.SessionID = "--help" }, want: "malformed session id"},
		{name: "empty id", change: func(r *Record, _ *State) { r.SessionID = "" }, want: "malformed session id"},
		{name: "phase", change: func(_ *Record, s *State) { s.Phase = status.PhaseReview }, want: "phase changed"},
		{name: "step", change: func(_ *Record, s *State) { s.Step = "task-4" }, want: "step changed"},
		{name: "executor", change: func(_ *Record, s *State) { s.Executor = "codex" }, want: "executor changed"},
		{name: "command", change: func(_ *Record, s *State) { s.Command = "claude" }, want: "command changed"},
		{name: "plan hash", change: func(_ *Record, s *State) { s.PlanHash = "sha256:0000" }, want: "plan changed"},
		{name: "plan hash appears", change: func(r *Record, _ *State) { r.PlanHash = "" }, want: "plan changed"},
		{name: "branch", change: func(_ *Record, s *State) { s.Branch = "other" }, want: "branch changed"},
		{name: "branch detached", change: func(_ *Record, s *State) { s.Branch = "" }, want: "branch changed"},
		{name: "base ref", change: func(_ *Record, s *State) { s.BaseRef = "develop" }, want: "base ref changed"},
		{name: "base ref appears", change: func(r *Record, _ *State) { r.BaseRef = "" }, want: "base ref changed"},
		{name: "base commit", change: func(_ *Record, s *State) { s.BaseCommit = "9f2c0d44" }, want: "base commit changed"},
		{name: "base commit appears", change: func(r *Record, _ *State) { r.BaseCommit = "" }, want: "base commit changed"},
		{name: "empty base commit on both sides under a base ref", change: func(r *Record, s *State) { r.BaseCommit, s.BaseCommit = "", "" }, want: "base commit unknown"},
		{name: "empty base commit and base ref on both sides", change: func(r *Record, s *State) {
			r.BaseCommit, s.BaseCommit, r.BaseRef, s.BaseRef = "", "", "", ""
		}, want: ""},
		{name: "empty base ref on both sides", change: func(r *Record, s *State) { r.BaseRef, s.BaseRef = "", "" }, want: ""},
		{name: "head", change: func(_ *Record, s *State) { s.Head = "810c0ff0" }, want: "HEAD changed"},
		{name: "empty plan hash on both sides", change: func(r *Record, s *State) { r.PlanHash, s.PlanHash = "", "" }, want: ""},
		{name: "empty branch on both sides", change: func(r *Record, s *State) { r.Branch, s.Branch = "", "" }, want: ""},
		{name: "empty head in the record", change: func(r *Record, _ *State) { r.Head = "" }, want: "HEAD unknown"},
		{name: "empty head in the state", change: func(_ *Record, s *State) { s.Head = "" }, want: "HEAD unknown"},
		{name: "empty head on both sides", change: func(r *Record, s *State) { r.Head, s.Head = "", "" }, want: "HEAD unknown"},
		{name: "first reason wins", change: func(_ *Record, s *State) { s.Step, s.Head = "task-4", "" }, want: "step changed"},
		{name: "fields that are not matched", change: func(r *Record, _ *State) {
			r.PlanFile, r.Started, r.TimedOut = "other.md", time.Time{}, false
		}, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := testRecord()
			state := State{Phase: rec.Phase, Step: rec.Step, Executor: rec.Executor, Command: rec.Command,
				PlanHash: rec.PlanHash, Branch: rec.Branch, BaseRef: rec.BaseRef, BaseCommit: rec.BaseCommit, Head: rec.Head}
			tc.change(&rec, &state)
			assert.Equal(t, tc.want, rec.Mismatch(state))
		})
	}
}

func TestRecord_MismatchAfterRoundTrip(t *testing.T) {
	// git and the file system accept names with bytes outside UTF-8; the record file cannot hold them
	tests := []struct {
		name   string
		branch string
		cmd    string
	}{
		{name: "valid utf-8", branch: "feature/ü", cmd: "claude"},
		{name: "invalid byte in branch", branch: "feat\xffure", cmd: "claude"},
		{name: "invalid bytes in branch", branch: "\xc3\x28-\xe2\x82", cmd: "claude"},
		{name: "invalid byte in command", branch: "cache", cmd: "agrouter\xfe"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestStore(t)
			rec := testRecord()
			rec.Branch, rec.Command = tc.branch, tc.cmd
			require.NoError(t, store.Write(rec))
			got, ok, err := store.Read()
			require.NoError(t, err)
			require.True(t, ok)

			state := State{Phase: rec.Phase, Step: rec.Step, Executor: rec.Executor, Command: tc.cmd,
				PlanHash: rec.PlanHash, Branch: tc.branch, BaseRef: rec.BaseRef, BaseCommit: rec.BaseCommit, Head: rec.Head}
			assert.Empty(t, got.Mismatch(state))

			assert.Equal(t, tc.branch, got.Branch)
			assert.Equal(t, tc.cmd, got.Command)

			state.Branch += "x"
			assert.Equal(t, "branch changed", got.Mismatch(state))
		})
	}
}

func TestRecord_MismatchDistinctInvalidNames(t *testing.T) {
	// git accepts both names, and both can point at the same commit
	store := newTestStore(t)
	rec := testRecord()
	rec.Branch = "topic-\xfe"
	require.NoError(t, store.Write(rec))
	got, ok, err := store.Read()
	require.NoError(t, err)
	require.True(t, ok)

	state := State{Phase: rec.Phase, Step: rec.Step, Executor: rec.Executor, Command: rec.Command,
		PlanHash: rec.PlanHash, Branch: "topic-\xfe", BaseRef: rec.BaseRef, BaseCommit: rec.BaseCommit, Head: rec.Head}
	assert.Empty(t, got.Mismatch(state))
	state.Branch = "topic-\xff"
	assert.Equal(t, "branch changed", got.Mismatch(state))
	state.Branch = "topic-\ufffd"
	assert.Equal(t, "branch changed", got.Mismatch(state))
}

func TestCommandName(t *testing.T) {
	tests := []struct {
		name     string
		command  string
		executor string
		want     string
	}{
		{name: "empty command", command: "", executor: "codex", want: "codex"},
		{name: "full path", command: "/usr/local/bin/claude", executor: "claude", want: "claude"},
		{name: "windows path", command: `C:\Tools\Claude.EXE`, executor: "claude", want: "claude"},
		{name: "cmd shim", command: "codex.cmd", executor: "codex", want: "codex"},
		{name: "wrapper script", command: "/opt/scripts/codex-as-claude.sh", executor: "claude", want: "codex-as-claude.sh"},
		{name: "agrouter", command: "agrouter", executor: "claude", want: "agrouter"},
		{name: "invalid byte kept", command: "/opt/wrapper-\xfe", executor: "claude", want: "wrapper-\xfe"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, CommandName(tc.command, tc.executor))
		})
	}
}

func TestCommandName_InvalidBytesStayDistinct(t *testing.T) {
	a, b := CommandName("wrapper-\xfe", "claude"), CommandName("wrapper-\xff", "claude")
	assert.NotEqual(t, a, b)

	// the identity keeps its bytes through the record file, so a resume with the same wrapper matches
	store := NewStore(filepath.Join(t.TempDir(), "progress-x.txt"))
	require.NoError(t, store.Write(Record{SessionID: "123e4567-e89b-12d3-a456-426614174000", Command: a, Head: "h"}))
	rec, ok, err := store.Read()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Empty(t, rec.Mismatch(State{Command: a, Head: "h"}))
	assert.Equal(t, "command changed", rec.Mismatch(State{Command: b, Head: "h"}))
}

func TestPath(t *testing.T) {
	dir := filepath.Join(".ralphex", "progress")
	tests := []struct {
		name     string
		progress string
		want     string
	}{
		{name: "plan stem", progress: "progress-cache.txt", want: "session-cache.json"},
		{name: "review suffix", progress: "progress-cache-review.txt", want: "session-cache-review.json"},
		{name: "external suffix", progress: "progress-cache-codex.txt", want: "session-cache-codex.json"},
		{name: "plan mode suffix", progress: "progress-plan-add-caching.txt", want: "session-plan-add-caching.json"},
		{name: "mode only", progress: "progress-review.txt", want: "session-review.json"},
		{name: "no stem", progress: "progress.txt", want: "session.json"},
		{name: "stem contains progress", progress: "progress-show-progress-bar.txt", want: "session-show-progress-bar.json"},
		{name: "stem starts with progress", progress: "progress-progress-bar.txt", want: "session-progress-bar.json"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, filepath.Join(dir, tc.want), Path(filepath.Join(dir, tc.progress)))
		})
	}
}

func TestNewStore(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(filepath.Join(dir, "progress-cache.txt"))
	assert.Equal(t, filepath.Join(dir, "session-cache.json"), store.Path())
}

func TestStore_WriteRead(t *testing.T) {
	t.Run("all fields", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testRecord(), got)

		data, err := os.ReadFile(store.Path())
		require.NoError(t, err)
		assert.JSONEq(t, `{"version":1,"phase":"task","step":"task-3","executor":"claude","command":"agrouter",
			"session_id":"6f1c2c1e-6a5b-4b77-9d0e-2f0c1d1b8a11","started":"2026-12-03T14:02:11Z",
			"plan_file":"docs/plans/20261203-cache.md","plan_hash":"sha256:9b1d","branch":"cache","base_ref":"main","base_commit":"5e0a77b1",
			"head":"c6e65df0","timed_out":true}`, string(data))
	})

	t.Run("sets the version", func(t *testing.T) {
		store := newTestStore(t)
		rec := testRecord()
		rec.Version = 0
		require.NoError(t, store.Write(rec))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, Version, got.Version)
	})

	t.Run("upper case id", func(t *testing.T) {
		store := newTestStore(t)
		rec := testRecord()
		rec.SessionID = "6F1C2C1E-6A5B-4B77-9D0E-2F0C1D1B8A11"
		require.NoError(t, store.Write(rec))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, rec.SessionID, got.SessionID)
	})

	t.Run("file mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("windows has no unix file modes")
		}
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))

		info, err := os.Stat(store.Path())
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("overwrite narrows a wider file mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("windows has no unix file modes")
		}
		store := newTestStore(t)
		require.NoError(t, os.WriteFile(store.Path(), []byte("{}"), 0o600))
		require.NoError(t, os.Chmod(store.Path(), 0o644)) //nolint:gosec // the wide mode is the test input
		require.NoError(t, store.Write(testRecord()))

		info, err := os.Stat(store.Path())
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("overwrite leaves no temp file", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))
		rec := testRecord()
		rec.Step = "task-4"
		require.NoError(t, store.Write(rec))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "task-4", got.Step)
		assert.Equal(t, []string{"session-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})
}

func TestStore_WriteFailures(t *testing.T) {
	t.Run("malformed id keeps the old record", func(t *testing.T) {
		ids := []string{"", "--help", testID + " ", " " + testID, "-" + testID, testID + "\n",
			"6f1c2c1e6a5b4b779d0e2f0c1d1b8a11", "gf1c2c1e-6a5b-4b77-9d0e-2f0c1d1b8a11"}
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))

		for _, id := range ids {
			rec := testRecord()
			rec.SessionID = id
			rec.Step = "other"
			require.Error(t, store.Write(rec), "id %q", id)
		}

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testRecord(), got)
	})

	t.Run("invalid utf-8 without a raw form keeps the old record", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))

		changes := map[string]func(r *Record){
			"head":      func(r *Record) { r.Head = "abc\xff" },
			"plan hash": func(r *Record) { r.PlanHash = "\xfe" },
			"phase":     func(r *Record) { r.Phase = status.Phase("task\xc0") },
		}
		for name, change := range changes {
			rec := testRecord()
			rec.Step = "other"
			change(&rec)
			err := store.Write(rec)
			require.ErrorContains(t, err, "invalid UTF-8", name)
			assert.NotContains(t, err.Error(), testID, name)
		}

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testRecord(), got)
		assert.Equal(t, []string{"session-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("valid replacement character in head is kept", func(t *testing.T) {
		store := newTestStore(t)
		rec := testRecord()
		rec.Head = "abc\uFFFD"
		require.NoError(t, store.Write(rec))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, rec.Head, got.Head)
	})

	t.Run("longest progress file name", func(t *testing.T) {
		// 255 bytes is the usual file name limit; the record name is as long as the progress name
		stem := strings.Repeat("a", 255-len("progress-.txt"))
		store := NewStore(filepath.Join(t.TempDir(), "progress-"+stem+".txt"))
		require.NoError(t, store.Write(testRecord()))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testRecord(), got)
		assert.Equal(t, []string{"session-" + stem + ".json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("missing directory", func(t *testing.T) {
		store := NewStore(filepath.Join(t.TempDir(), "missing", "progress-cache.txt"))
		err := store.Write(testRecord())
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("publish failure keeps the old record", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))
		errRename := errors.New("rename refused")
		stubRenameFile(t, func(string, string) error { return errRename })

		rec := testRecord()
		rec.Step = "task-4"
		require.ErrorIs(t, store.Write(rec), errRename)

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testRecord(), got)
		assert.Equal(t, []string{"session-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("rename failure leaves no temp file", func(t *testing.T) {
		store := newTestStore(t)
		blockPath(t, store.Path())

		err := store.Write(testRecord())
		require.ErrorContains(t, err, "publish session record")
		assert.Equal(t, []string{"session-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})
}

func TestFoldKey(t *testing.T) {
	// foldKey must agree with strings.EqualFold, which encoding/json uses to match keys
	keys := []string{"", "raw", "RAW", "Raw", "branch", "Branch", "k", "K", "\u212a", "s", "S", "\u017f",
		"ǅ", "ǆ", "Ǆ", "σ", "ς", "Σ", "\xff", "a\xffb"}
	for _, a := range keys {
		for _, b := range keys {
			assert.Equal(t, strings.EqualFold(a, b), foldKey(a) == foldKey(b), "%q vs %q", a, b)
		}
	}
}

func TestHasDuplicateKey_ManyKeys(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("{")
	for i := range 200000 {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `"k%d":1`, i)
	}
	sb.WriteString("}")
	data := []byte(sb.String())

	start := time.Now()
	assert.False(t, hasDuplicateKey(data))
	// a quadratic search of this size needs minutes. the linear one needs seconds under the race
	// detector on a loaded machine, so the limit is far from both.
	assert.Less(t, time.Since(start), time.Minute)
	assert.True(t, hasDuplicateKey(append(data[:len(data)-1], []byte(`,"K7":2}`)...)))
}

func TestStore_Read(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		got, ok, err := newTestStore(t).Read()
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Equal(t, Record{}, got)
	})

	invalid := []struct {
		name    string
		content string
		cause   string
	}{
		{name: "corrupt json", content: `{"version":1,`, cause: "decode session record"},
		{name: "empty file", content: "", cause: "decode session record"},
		{name: "null", content: "null", cause: "unknown session record version 0"},
		{name: "unknown version", content: `{"version":2,"session_id":"` + testID + `"}`, cause: "unknown session record version 2"},
		{name: "flag as id", content: `{"version":1,"session_id":"--help"}`, cause: "malformed session id"},
		{name: "id with a suffix", content: `{"version":1,"session_id":"` + testID + ` --help"}`, cause: "malformed session id"},
		{name: "raw invalid utf-8 in a branch", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-` + "\xff" + `"}`, cause: "decode session record"},
		{name: "unpaired surrogate escape in a branch", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ud800"}`, cause: "decode session record"},
		{name: "surrogate pair escape in a branch", content: `{"version":1,"session_id":"` + testID + `","branch":"\ud83d\ude00"}`, cause: "decode session record"},
		{name: "renamed raw key", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd","raw":{"brancH":"dG9waWMt/g=="}}`, cause: "decode session record"},
		{name: "renamed raw top-level key", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd","raww":{"branch":"dG9waWMt/g=="}}`, cause: "decode session record"},
		{name: "branch with a replacement escape and no raw", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd"}`, cause: "decode session record"},
		{name: "branch with an upper case replacement escape and no raw", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\uFFFD"}`, cause: "decode session record"},
		{name: "replacement escape backed by raw for another field", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd","command":"c-\ufffd","raw":{"command":"Yy3/"}}`, cause: "decode session record"},
		{name: "replacement escape in a field that has no raw form", content: `{"version":1,"session_id":"` + testID + `","head":"a\ufffd"}`, cause: "decode session record"},
		{name: "duplicate branch with a replacement escape first", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd","branch":null}`, cause: "decode session record"},
		{name: "duplicate branch with a replacement escape last", content: `{"version":1,"session_id":"` + testID + `","branch":null,"branch":"topic-\ufffd"}`, cause: "decode session record"},
		{name: "duplicate branch in another case", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd","Branch":null}`, cause: "decode session record"},
		{name: "duplicate plain key", content: `{"version":1,"version":1,"session_id":"` + testID + `"}`, cause: "decode session record"},
		{name: "duplicate branch inside raw", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd","raw":{"branch":"dG9waWMt/g==","branch":"b3RoZXIt/g=="}}`, cause: "decode session record"},
		{name: "duplicate branch inside raw, matching entry first", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd","raw":{"branch":"b3RoZXIt/g==","branch":"dG9waWMt/g=="}}`, cause: "decode session record"},
		{name: "duplicate branch inside raw in another case", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-\ufffd","raw":{"branch":"dG9waWMt/g==","Branch":"b3RoZXIt/g=="}}`, cause: "decode session record"},
		{name: "duplicate raw key", content: `{"version":1,"session_id":"` + testID + `","raw":{},"RAW":{}}`, cause: "decode session record"},
		{name: "unknown top-level key", content: `{"version":1,"session_id":"` + testID + `","extra":1}`, cause: "decode session record"},
		{name: "raw bytes that do not match the field", content: `{"version":1,"session_id":"` + testID + `","branch":"other-\ufffd","raw":{"branch":"dG9waWMt/g=="}}`, cause: "decode session record"},
		{name: "raw bytes that are valid utf-8", content: `{"version":1,"session_id":"` + testID + `","branch":"topic-x","raw":{"branch":"dG9waWMteA=="}}`, cause: "decode session record"},
		{name: "id in the start time", content: `{"version":1,"started":"` + testID + `"}`, cause: "decode session record"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestStore(t)
			require.NoError(t, os.WriteFile(store.Path(), []byte(tc.content), 0o600))

			got, ok, err := store.Read()
			require.ErrorIs(t, err, ErrDiscarded)
			assert.Contains(t, err.Error(), tc.cause)
			assert.NotContains(t, err.Error(), testID)
			assert.NotContains(t, err.Error(), "--help")
			assert.False(t, ok)
			assert.Equal(t, Record{}, got)
			assert.NoFileExists(t, store.Path())
		})
	}

	t.Run("read error keeps the file", func(t *testing.T) {
		store := newTestStore(t)
		blockPath(t, store.Path())
		stubRemoveFile(t, func(string) error {
			t.Error("a read error must not delete the record")
			return nil
		})

		_, ok, err := store.Read()
		require.ErrorContains(t, err, "read session record")
		require.NotErrorIs(t, err, ErrDiscarded)
		assert.False(t, ok)
		assert.DirExists(t, store.Path())
	})

	t.Run("delete failure of an invalid record", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, os.WriteFile(store.Path(), []byte(`{"version":2}`), 0o600))
		errDelete := errors.New("delete refused")
		stubRemoveFile(t, func(string) error { return errDelete })

		got, ok, err := store.Read()
		require.ErrorIs(t, err, errDelete)
		require.NotErrorIs(t, err, ErrDiscarded)
		assert.Contains(t, err.Error(), "unknown session record version 2")
		assert.False(t, ok)
		assert.Equal(t, Record{}, got)
		assert.FileExists(t, store.Path())
	})

	t.Run("temp delete failure of an invalid record", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, os.WriteFile(store.Path(), []byte(`{"version":2}`), 0o600))
		blockPath(t, store.tempPath())

		got, ok, err := store.Read()
		require.ErrorContains(t, err, "delete session record temp file")
		require.NotErrorIs(t, err, ErrDiscarded)
		assert.Contains(t, err.Error(), "unknown session record version 2")
		assert.False(t, ok)
		assert.Equal(t, Record{}, got)
		assert.NoFileExists(t, store.Path())
	})

	t.Run("invalid record already gone counts as discarded", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, os.WriteFile(store.Path(), []byte("null"), 0o600))
		stubRemoveFile(t, func(name string) error {
			require.NoError(t, os.Remove(name))
			return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrNotExist}
		})

		_, ok, err := store.Read()
		require.ErrorIs(t, err, ErrDiscarded)
		assert.False(t, ok)
	})
}

// a forced stop between the temp file creation and the rename runs no cleanup,
// so a copy of the record stays at the temp path.
func TestStore_LeftoverTempFile(t *testing.T) {
	leave := func(t *testing.T, store *Store) {
		t.Helper()
		require.NoError(t, os.WriteFile(store.tempPath(), []byte(`{"session_id":"`+testID+`"}`), 0o600))
	}

	t.Run("write publishes through the fixed temp path", func(t *testing.T) {
		store := newTestStore(t)
		var from []string
		stubRenameFile(t, func(oldpath, newpath string) error {
			from = append(from, oldpath)
			return os.Rename(oldpath, newpath)
		})
		require.NoError(t, store.Write(testRecord()))
		require.NoError(t, store.Write(testRecord()))
		assert.Equal(t, []string{store.tempPath(), store.tempPath()}, from)
	})

	t.Run("temp path belongs to one record", func(t *testing.T) {
		dir := t.TempDir()
		first := NewStore(filepath.Join(dir, "progress-cache.txt"))
		second := NewStore(filepath.Join(dir, "progress-cache-review.txt"))
		assert.NotEqual(t, first.tempPath(), second.tempPath())
		assert.Equal(t, dir, filepath.Dir(first.tempPath()))
		assert.Equal(t, "session-cache.tmp", filepath.Base(first.tempPath()))
	})

	t.Run("write replaces the leftover", func(t *testing.T) {
		store := newTestStore(t)
		leave(t, store)
		require.NoError(t, store.Write(testRecord()))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testRecord(), got)
		assert.Equal(t, []string{"session-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("write does not keep a wider leftover mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("windows has no unix file modes")
		}
		store := newTestStore(t)
		leave(t, store)
		require.NoError(t, os.Chmod(store.tempPath(), 0o644)) //nolint:gosec // the wide mode is the test input
		require.NoError(t, store.Write(testRecord()))

		info, err := os.Stat(store.Path())
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("write fails when the leftover cannot be removed", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))
		blockPath(t, store.tempPath())

		rec := testRecord()
		rec.Step = "task-4"
		require.ErrorContains(t, store.Write(rec), "delete session record temp file")

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testRecord(), got)
	})

	t.Run("clear removes the record and the leftover", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))
		leave(t, store)
		require.NoError(t, store.Clear())
		assert.Empty(t, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("clear removes a leftover without a record", func(t *testing.T) {
		store := newTestStore(t)
		leave(t, store)
		require.NoError(t, store.Clear())
		assert.Empty(t, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("clear reports a leftover that cannot be removed", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))
		blockPath(t, store.tempPath())
		require.ErrorContains(t, store.Clear(), "delete session record temp file")
		assert.NoFileExists(t, store.Path())
	})
}

func TestStore_Clear(t *testing.T) {
	t.Run("with a file", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.Write(testRecord()))
		require.NoError(t, store.Clear())
		assert.NoFileExists(t, store.Path())
	})

	t.Run("without a file", func(t *testing.T) {
		require.NoError(t, newTestStore(t).Clear())
	})

	t.Run("delete failure", func(t *testing.T) {
		store := newTestStore(t)
		blockPath(t, store.Path())
		require.NoError(t, os.WriteFile(store.tempPath(), []byte(testID), 0o600))
		require.ErrorContains(t, store.Clear(), "delete session record")
		assert.DirExists(t, store.Path())
		assert.NoFileExists(t, store.tempPath())
	})
}

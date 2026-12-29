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

const testPlanPath = "/repo/docs/plans/20261206-cache.md"

func testPhases() Phases {
	finished := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	return Phases{
		Version:  PhasesVersion,
		Mode:     "full",
		Executor: "claude",
		PlanFile: testPlanPath,
		Entries: []PhaseEntry{
			{Name: "task", PlanFile: testPlanPath, PlanHash: "sha256:9b1d", Branch: "cache", Head: "c6e65df0",
				Finished: finished},
			{Name: "first-review", PlanFile: testPlanPath, PlanHash: "sha256:9b1d", Branch: "cache", Head: "d1e2f3a4",
				BaseRef: "main", BaseCommit: "5e0a77b1", Finished: finished.Add(time.Minute)},
			{Name: "external-review", PlanFile: testPlanPath, PlanHash: "sha256:9b1d", Branch: "cache", Head: "e5f6a7b8",
				BaseRef: "main", BaseCommit: "5e0a77b1", Finished: finished.Add(2 * time.Minute),
				HadFindings: true, ExternalTool: "codex"},
		},
	}
}

// esc returns the six characters of a JSON unicode escape for the hex digits. a source literal would be
// read as the character itself by some tools, so the backslash is made here.
func esc(hex string) string {
	return string(rune(92)) + "u" + hex
}

func newTestPhasesStore(t *testing.T) *PhasesStore {
	t.Helper()
	return NewPhasesStore(filepath.Join(t.TempDir(), "progress-cache.txt"))
}

func testPhaseState() PhaseState {
	return PhaseState{PlanFile: testPlanPath, PlanHash: "sha256:9b1d", Branch: "cache", BaseRef: "main",
		BaseCommit: "5e0a77b1", ExternalTool: "codex"}
}

func testPhaseEntry() PhaseEntry {
	return testPhases().Entries[2]
}

func TestPhasesPath(t *testing.T) {
	dir := filepath.Join(".ralphex", "progress")
	tests := []struct {
		name     string
		progress string
		want     string
	}{
		{name: "plan stem", progress: "progress-cache.txt", want: "phases-cache.json"},
		{name: "review suffix", progress: "progress-cache-review.txt", want: "phases-cache-review.json"},
		{name: "external suffix", progress: "progress-cache-codex.txt", want: "phases-cache-codex.json"},
		{name: "mode only", progress: "progress-review.txt", want: "phases-review.json"},
		{name: "no stem", progress: "progress.txt", want: "phases.json"},
		{name: "stem contains progress", progress: "progress-show-progress-bar.txt", want: "phases-show-progress-bar.json"},
		{name: "stem starts with progress", progress: "progress-progress-bar.txt", want: "phases-progress-bar.json"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, filepath.Join(dir, tc.want), PhasesPath(filepath.Join(dir, tc.progress)))
		})
	}
}

func TestPhasesPath_NotAProgressFile(t *testing.T) {
	// the dashboard lists progress-*.txt, so neither name may match that pattern
	for _, progress := range []string{"progress-cache.txt", "progress.txt"} {
		name := filepath.Base(PhasesPath(progress))
		assert.False(t, strings.HasPrefix(name, "progress"), name)
		assert.Equal(t, ".json", filepath.Ext(name))
	}
}

func TestNewPhasesStore(t *testing.T) {
	dir := t.TempDir()
	store := NewPhasesStore(filepath.Join(dir, "progress-cache.txt"))
	assert.Equal(t, filepath.Join(dir, "phases-cache.json"), store.Path())
}

func TestPhases_Mismatch(t *testing.T) {
	tests := []struct {
		name     string
		change   func(p *Phases)
		mode     string
		executor string
		want     string
	}{
		{name: "match", change: func(*Phases) {}, mode: "full", executor: "claude", want: ""},
		{name: "unknown version", change: func(p *Phases) { p.Version = 2 }, mode: "full", executor: "claude", want: "unknown version"},
		{name: "no version", change: func(p *Phases) { p.Version = 0 }, mode: "full", executor: "claude", want: "unknown version"},
		{name: "mode", change: func(*Phases) {}, mode: "review", executor: "claude", want: "mode changed"},
		{name: "executor", change: func(*Phases) {}, mode: "full", executor: "codex", want: "executor changed"},
		{name: "mode wins over executor", change: func(*Phases) {}, mode: "review", executor: "codex", want: "mode changed"},
		{name: "plan file is not matched", change: func(p *Phases) { p.PlanFile = "other.md" }, mode: "full", executor: "claude", want: ""},
		{name: "no entries", change: func(p *Phases) { p.Entries = nil }, mode: "full", executor: "claude", want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := testPhases()
			tc.change(&p)
			assert.Equal(t, tc.want, p.Mismatch(tc.mode, tc.executor))
		})
	}
}

func TestPhaseEntry_Mismatch(t *testing.T) {
	tests := []struct {
		name   string
		change func(e *PhaseEntry, s *PhaseState)
		want   string
	}{
		{name: "full match", change: func(*PhaseEntry, *PhaseState) {}, want: ""},
		{name: "plan path", change: func(_ *PhaseEntry, s *PhaseState) { s.PlanFile = "/other/docs/plans/20261206-cache.md" }, want: "plan path changed"},
		{name: "plan path appears", change: func(e *PhaseEntry, _ *PhaseState) { e.PlanFile = "" }, want: "plan path changed"},
		{name: "plan hash", change: func(_ *PhaseEntry, s *PhaseState) { s.PlanHash = "sha256:0000" }, want: "plan changed"},
		{name: "plan hash appears", change: func(e *PhaseEntry, _ *PhaseState) { e.PlanHash = "" }, want: "plan changed"},
		{name: "same path and hash, unreadable plan on both sides", change: func(e *PhaseEntry, s *PhaseState) {
			e.PlanHash, s.PlanHash = "", ""
		}, want: "plan unknown"},
		{name: "planless run", change: func(e *PhaseEntry, s *PhaseState) {
			e.PlanFile, e.PlanHash, s.PlanFile, s.PlanHash = "", "", "", ""
		}, want: ""},
		{name: "branch", change: func(_ *PhaseEntry, s *PhaseState) { s.Branch = "other" }, want: "branch changed"},
		{name: "branch detached", change: func(_ *PhaseEntry, s *PhaseState) { s.Branch = "" }, want: "branch changed"},
		{name: "empty branch on both sides", change: func(e *PhaseEntry, s *PhaseState) { e.Branch, s.Branch = "", "" }, want: ""},
		{name: "base ref", change: func(_ *PhaseEntry, s *PhaseState) { s.BaseRef = "develop" }, want: "base ref changed"},
		{name: "base ref appears", change: func(e *PhaseEntry, _ *PhaseState) { e.BaseRef = "" }, want: "base ref changed"},
		{name: "base commit", change: func(_ *PhaseEntry, s *PhaseState) { s.BaseCommit = "9f2c0d44" }, want: "base commit changed"},
		{name: "base commit appears", change: func(e *PhaseEntry, _ *PhaseState) { e.BaseCommit = "" }, want: "base commit changed"},
		{name: "base commit disappears", change: func(_ *PhaseEntry, s *PhaseState) { s.BaseCommit = "" }, want: "base commit changed"},
		{name: "empty base commit on both sides under a base ref", change: func(e *PhaseEntry, s *PhaseState) {
			e.BaseCommit, s.BaseCommit = "", ""
		}, want: "base commit unknown"},
		{name: "no base ref and no base commit on both sides", change: func(e *PhaseEntry, s *PhaseState) {
			e.BaseRef, e.BaseCommit, s.BaseRef, s.BaseCommit = "", "", "", ""
		}, want: ""},
		{name: "external tool", change: func(_ *PhaseEntry, s *PhaseState) { s.ExternalTool = "custom" }, want: "external tool changed"},
		{name: "external tool appears", change: func(e *PhaseEntry, _ *PhaseState) { e.ExternalTool = "" }, want: "external tool changed"},
		{name: "no external tool on both sides", change: func(e *PhaseEntry, s *PhaseState) {
			e.ExternalTool, s.ExternalTool = "", ""
		}, want: ""},
		{name: "first reason wins", change: func(_ *PhaseEntry, s *PhaseState) { s.Branch, s.ExternalTool = "other", "custom" }, want: "branch changed"},
		{name: "fields that are not matched", change: func(e *PhaseEntry, _ *PhaseState) {
			e.Name, e.Head, e.Finished, e.HadFindings = "other", "810c0ff0", time.Time{}, false
		}, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			entry, state := testPhaseEntry(), testPhaseState()
			tc.change(&entry, &state)
			assert.Equal(t, tc.want, entry.Mismatch(state))
		})
	}
}

func TestPhaseEntry_MismatchAfterRoundTrip(t *testing.T) {
	store := newTestPhasesStore(t)
	p := testPhases()
	p.Entries[0].Branch = "feature/ü-ç"
	require.NoError(t, store.Write(p))
	got, ok, err := store.Read()
	require.NoError(t, err)
	require.True(t, ok)

	state := testPhaseState()
	state.Branch = "feature/ü-ç"
	state.BaseRef, state.BaseCommit, state.ExternalTool = "", "", ""
	assert.Empty(t, got.Entries[0].Mismatch(state))
	state.Branch = "feature/u-c"
	assert.Equal(t, "branch changed", got.Entries[0].Mismatch(state))
}

func TestPhasesStore_WriteRead(t *testing.T) {
	t.Run("all fields", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testPhases(), got)

		data, err := os.ReadFile(store.Path())
		require.NoError(t, err)
		assert.JSONEq(t, `{"version":1,"mode":"full","executor":"claude","plan_file":"/repo/docs/plans/20261206-cache.md","entries":[
			{"name":"task","plan_file":"/repo/docs/plans/20261206-cache.md","plan_hash":"sha256:9b1d","branch":"cache","head":"c6e65df0",
			 "base_ref":"","base_commit":"","finished":"2026-12-06T12:00:00Z","had_findings":false,"external_tool":""},
			{"name":"first-review","plan_file":"/repo/docs/plans/20261206-cache.md","plan_hash":"sha256:9b1d","branch":"cache","head":"d1e2f3a4",
			 "base_ref":"main","base_commit":"5e0a77b1","finished":"2026-12-06T12:01:00Z","had_findings":false,"external_tool":""},
			{"name":"external-review","plan_file":"/repo/docs/plans/20261206-cache.md","plan_hash":"sha256:9b1d","branch":"cache","head":"e5f6a7b8",
			 "base_ref":"main","base_commit":"5e0a77b1","finished":"2026-12-06T12:02:00Z","had_findings":true,"external_tool":"codex"}]}`, string(data))
	})

	t.Run("sets the version", func(t *testing.T) {
		store := newTestPhasesStore(t)
		p := testPhases()
		p.Version = 0
		require.NoError(t, store.Write(p))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, PhasesVersion, got.Version)
	})

	t.Run("planless entry", func(t *testing.T) {
		store := newTestPhasesStore(t)
		p := Phases{Mode: "review", Executor: "codex", Entries: []PhaseEntry{{Name: "first-review", Head: "abc", BaseRef: "main", BaseCommit: "def"}}}
		require.NoError(t, store.Write(p))

		got, ok, err := store.Read()
		require.NoError(t, err)
		require.True(t, ok)
		assert.Empty(t, got.PlanFile)
		assert.Empty(t, got.Entries[0].PlanFile)
		assert.Empty(t, got.Entries[0].PlanHash)
		assert.Empty(t, got.Entries[0].Mismatch(PhaseState{BaseRef: "main", BaseCommit: "def"}))
	})

	t.Run("no entries", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(Phases{Mode: "full", Executor: "claude"}))

		data, err := os.ReadFile(store.Path())
		require.NoError(t, err)
		assert.Contains(t, string(data), `"entries":[]`)

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Empty(t, got.Entries)
	})

	t.Run("text that needs care", func(t *testing.T) {
		// a valid U+FFFD, an escaped-looking backslash text and a quote must survive the file
		store := newTestPhasesStore(t)
		p := testPhases()
		p.Entries[0].Branch = "a" + string(rune(0xFFFD)) + "b"
		p.Entries[1].Branch = esc("fffd")
		p.Entries[2].Branch = "a" + string(rune(34)) + "b" + string(rune(92))
		require.NoError(t, store.Write(p))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, p, got)
	})

	t.Run("file mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("windows has no unix file modes")
		}
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))

		info, err := os.Stat(store.Path())
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("overwrite narrows a wider file mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("windows has no unix file modes")
		}
		store := newTestPhasesStore(t)
		require.NoError(t, os.WriteFile(store.Path(), []byte("{}"), 0o600))
		require.NoError(t, os.Chmod(store.Path(), 0o644)) //nolint:gosec // the wide mode is the test input
		require.NoError(t, store.Write(testPhases()))

		info, err := os.Stat(store.Path())
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("overwrite replaces the entries and leaves no temp file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))
		p := testPhases()
		p.Entries = p.Entries[:1]
		require.NoError(t, store.Write(p))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, p, got)
		assert.Equal(t, []string{"phases-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("does not touch the session record", func(t *testing.T) {
		dir := t.TempDir()
		progress := filepath.Join(dir, "progress-cache.txt")
		sessions := NewStore(progress)
		require.NoError(t, sessions.Write(testRecord()))
		require.NoError(t, NewPhasesStore(progress).Write(testPhases()))
		require.NoError(t, NewPhasesStore(progress).Clear())

		got, ok, err := sessions.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testRecord(), got)
	})
}

func TestPhasesStore_WriteFailures(t *testing.T) {
	refused := []struct {
		name   string
		change func(p *Phases)
		want   string
	}{
		{name: "empty entry name", change: func(p *Phases) { p.Entries[1].Name = "" }, want: "empty entry name"},
		{name: "repeated entry name", change: func(p *Phases) { p.Entries[2].Name = "task" }, want: "repeated entry name"},
		{name: "empty head", change: func(p *Phases) { p.Entries[1].Head = "" }, want: "empty HEAD"},
		{name: "invalid utf-8 in mode", change: func(p *Phases) { p.Mode = "full\xff" }, want: "invalid UTF-8 in mode"},
		{name: "invalid utf-8 in executor", change: func(p *Phases) { p.Executor = "\xc3\x28" }, want: "invalid UTF-8 in executor"},
		{name: "invalid utf-8 in plan file", change: func(p *Phases) { p.PlanFile = "plan\xfe.md" }, want: "invalid UTF-8 in plan file"},
		{name: "invalid utf-8 in name", change: func(p *Phases) { p.Entries[0].Name = "task\xc0" }, want: "invalid UTF-8 in entry name"},
		{name: "invalid utf-8 in entry plan file", change: func(p *Phases) { p.Entries[0].PlanFile = "\xff" }, want: "invalid UTF-8 in entry plan file"},
		{name: "invalid utf-8 in plan hash", change: func(p *Phases) { p.Entries[0].PlanHash = "sha\xfe" }, want: "invalid UTF-8 in entry plan hash"},
		{name: "invalid utf-8 in branch", change: func(p *Phases) { p.Entries[0].Branch = "feat\xffure" }, want: "invalid UTF-8 in entry branch"},
		{name: "invalid utf-8 in head", change: func(p *Phases) { p.Entries[0].Head = "abc\xff" }, want: "invalid UTF-8 in entry head"},
		{name: "invalid utf-8 in base ref", change: func(p *Phases) { p.Entries[1].BaseRef = "ma\xffin" }, want: "invalid UTF-8 in entry base ref"},
		{name: "invalid utf-8 in base commit", change: func(p *Phases) { p.Entries[1].BaseCommit = "5e\xff" }, want: "invalid UTF-8 in entry base commit"},
		{name: "invalid utf-8 in external tool", change: func(p *Phases) { p.Entries[2].ExternalTool = "cod\xffex" }, want: "invalid UTF-8 in entry external tool"},
	}
	for _, tc := range refused {
		t.Run(tc.name+" keeps the old file", func(t *testing.T) {
			store := newTestPhasesStore(t)
			old := testPhases()
			old.Entries = old.Entries[:1]
			require.NoError(t, store.Write(old))

			p := testPhases()
			tc.change(&p)
			err := store.Write(p)
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "cache")

			got, ok, err := store.Read()
			require.NoError(t, err)
			assert.True(t, ok)
			assert.Equal(t, old, got)
			assert.Equal(t, []string{"phases-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
		})
	}

	t.Run("longest progress file name", func(t *testing.T) {
		// 255 bytes is the usual file name limit; the phases name is not longer than the progress name
		stem := strings.Repeat("a", 255-len("progress-.txt"))
		store := NewPhasesStore(filepath.Join(t.TempDir(), "progress-"+stem+".txt"))
		require.NoError(t, store.Write(testPhases()))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testPhases(), got)
		assert.Equal(t, []string{"phases-" + stem + ".json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("missing directory", func(t *testing.T) {
		store := NewPhasesStore(filepath.Join(t.TempDir(), "missing", "progress-cache.txt"))
		require.ErrorIs(t, store.Write(testPhases()), fs.ErrNotExist)
	})

	t.Run("publish failure keeps the old file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))
		errRename := errors.New("rename refused")
		stubRenameFile(t, func(string, string) error { return errRename })

		p := testPhases()
		p.Entries = p.Entries[:1]
		require.ErrorIs(t, store.Write(p), errRename)

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testPhases(), got)
		assert.Equal(t, []string{"phases-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("rename failure leaves no temp file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		blockPath(t, store.Path())

		require.ErrorContains(t, store.Write(testPhases()), "publish phases record")
		assert.Equal(t, []string{"phases-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})
}

func TestPhasesStore_Read(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		got, ok, err := newTestPhasesStore(t).Read()
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Equal(t, Phases{}, got)
	})

	const entry = `{"name":"task","head":"abc"}`
	invalid := []struct {
		name    string
		content string
		cause   string
	}{
		{name: "corrupt json", content: `{"version":1,`, cause: "decode phases record"},
		{name: "empty file", content: "", cause: "decode phases record"},
		{name: "trailing data", content: `{"version":1,"entries":[]}{}`, cause: "decode phases record"},
		{name: "null", content: "null", cause: "unknown phases record version 0"},
		{name: "unknown version", content: `{"version":2,"entries":[` + entry + `]}`, cause: "unknown phases record version 2"},
		{name: "unknown version with an unknown key", content: `{"version":2,"extra":1}`, cause: "unknown phases record version 2"},
		{name: "no version", content: `{"entries":[]}`, cause: "unknown phases record version 0"},
		{name: "entries is not a list", content: `{"version":1,"entries":{}}`, cause: "decode phases record"},
		{name: "invalid time", content: `{"version":1,"entries":[{"name":"task","head":"abc","finished":"secret-branch"}]}`, cause: "decode phases record"},
		{name: "raw invalid utf-8 in a branch", content: `{"version":1,"entries":[{"name":"task","head":"abc","branch":"topic-` + "\xff" + `"}]}`, cause: "decode phases record"},
		{name: "unpaired surrogate escape", content: `{"version":1,"entries":[{"name":"task","head":"abc","branch":"topic-\ud800"}]}`, cause: "decode phases record"},
		{name: "surrogate pair escape", content: `{"version":1,"entries":[{"name":"task","head":"abc","branch":"` + esc("d83d") + esc("de00") + `"}]}`, cause: "decode phases record"},
		{name: "replacement escape in a branch", content: `{"version":1,"entries":[{"name":"task","head":"abc","branch":"topic-` + esc("fffd") + `"}]}`, cause: "decode phases record"},
		{name: "upper case replacement escape in the mode", content: `{"version":1,"mode":"a` + esc("FFFD") + `","entries":[]}`, cause: "decode phases record"},
		{name: "unknown top-level key", content: `{"version":1,"entries":[],"extra":1}`, cause: "decode phases record"},
		{name: "unknown entry key", content: `{"version":1,"entries":[{"name":"task","head":"abc","extra":1}]}`, cause: "decode phases record"},
		{name: "renamed raw key as in a session record", content: `{"version":1,"entries":[],"raw":{}}`, cause: "decode phases record"},
		{name: "duplicate top-level key", content: `{"version":1,"version":1,"entries":[]}`, cause: "decode phases record"},
		{name: "duplicate top-level key in another case", content: `{"version":1,"mode":"full","Mode":"review","entries":[]}`, cause: "decode phases record"},
		{name: "duplicate key in an entry", content: `{"version":1,"entries":[{"name":"task","head":"abc","branch":"a","branch":"b"}]}`, cause: "decode phases record"},
		{name: "duplicate key in an entry in another case", content: `{"version":1,"entries":[{"name":"task","head":"abc","Head":"def"}]}`, cause: "decode phases record"},
		{name: "empty entry name", content: `{"version":1,"entries":[{"name":"","head":"abc"}]}`, cause: "decode phases record"},
		{name: "missing entry name", content: `{"version":1,"entries":[{"head":"abc"}]}`, cause: "decode phases record"},
		{name: "repeated entry name", content: `{"version":1,"entries":[` + entry + `,` + entry + `]}`, cause: "decode phases record"},
		{name: "empty head", content: `{"version":1,"entries":[{"name":"task","head":""}]}`, cause: "decode phases record"},
		{name: "missing head", content: `{"version":1,"entries":[{"name":"task"}]}`, cause: "decode phases record"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestPhasesStore(t)
			require.NoError(t, os.WriteFile(store.Path(), []byte(tc.content), 0o600))
			require.NoError(t, os.WriteFile(store.tempPath(), []byte("leftover"), 0o600))

			got, ok, err := store.Read()
			require.ErrorIs(t, err, ErrDiscarded)
			assert.Contains(t, err.Error(), tc.cause)
			assert.NotContains(t, err.Error(), "secret-branch")
			assert.False(t, ok)
			assert.Equal(t, Phases{}, got)
			assert.NoFileExists(t, store.Path())
			assert.NoFileExists(t, store.tempPath())
		})
	}

	t.Run("read error keeps the file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		blockPath(t, store.Path())
		stubRemoveFile(t, func(string) error {
			t.Error("a read error must not delete the file")
			return nil
		})

		_, ok, err := store.Read()
		require.ErrorContains(t, err, "read phases record")
		require.NotErrorIs(t, err, ErrDiscarded)
		assert.False(t, ok)
		assert.DirExists(t, store.Path())
	})

	t.Run("delete failure of an invalid file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, os.WriteFile(store.Path(), []byte(`{"version":2}`), 0o600))
		errDelete := errors.New("delete refused")
		stubRemoveFile(t, func(string) error { return errDelete })

		got, ok, err := store.Read()
		require.ErrorIs(t, err, errDelete)
		require.NotErrorIs(t, err, ErrDiscarded)
		assert.Contains(t, err.Error(), "unknown phases record version 2")
		assert.False(t, ok)
		assert.Equal(t, Phases{}, got)
		assert.FileExists(t, store.Path())
	})

	t.Run("temp delete failure of an invalid file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, os.WriteFile(store.Path(), []byte(`{"version":2}`), 0o600))
		blockPath(t, store.tempPath())

		got, ok, err := store.Read()
		require.ErrorContains(t, err, "delete phases record temp file")
		require.NotErrorIs(t, err, ErrDiscarded)
		assert.Contains(t, err.Error(), "unknown phases record version 2")
		assert.False(t, ok)
		assert.Equal(t, Phases{}, got)
		assert.NoFileExists(t, store.Path())
	})

	t.Run("invalid file already gone counts as discarded", func(t *testing.T) {
		store := newTestPhasesStore(t)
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

func TestHasNestedDuplicateKey(t *testing.T) {
	tests := []struct {
		name string
		data string
		want bool
	}{
		{name: "no repeat", data: `{"a":1,"b":{"a":2},"c":[{"a":1},{"a":2}]}`, want: false},
		{name: "top level", data: `{"a":1,"a":2}`, want: true},
		{name: "top level in another case", data: `{"a":1,"A":2}`, want: true},
		{name: "nested object", data: `{"a":{"b":1,"b":2}}`, want: true},
		{name: "object in a list", data: `{"a":[{"b":1},{"c":1,"C":2}]}`, want: true},
		{name: "list in a list", data: `[[{"b":1,"b":1}]]`, want: true},
		{name: "scalars", data: `[1,"a",null,true]`, want: false},
		{name: "scalar document", data: `7`, want: false},
		{name: "syntax error", data: `{"a":`, want: true},
		{name: "empty", data: ``, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, hasNestedDuplicateKey([]byte(tc.data)))
		})
	}
}

// a forced stop between the temp file creation and the rename runs no cleanup,
// so a copy of the file stays at the temp path.
func TestPhasesStore_LeftoverTempFile(t *testing.T) {
	leave := func(t *testing.T, store *PhasesStore) {
		t.Helper()
		require.NoError(t, os.WriteFile(store.tempPath(), []byte(`{"version":1}`), 0o600))
	}

	t.Run("write publishes through the fixed temp path", func(t *testing.T) {
		store := newTestPhasesStore(t)
		var from []string
		stubRenameFile(t, func(oldpath, newpath string) error {
			from = append(from, oldpath)
			return os.Rename(oldpath, newpath)
		})
		require.NoError(t, store.Write(testPhases()))
		require.NoError(t, store.Write(testPhases()))
		assert.Equal(t, []string{store.tempPath(), store.tempPath()}, from)
	})

	t.Run("temp path belongs to one file", func(t *testing.T) {
		dir := t.TempDir()
		first := NewPhasesStore(filepath.Join(dir, "progress-cache.txt"))
		second := NewPhasesStore(filepath.Join(dir, "progress-cache-review.txt"))
		assert.NotEqual(t, first.tempPath(), second.tempPath())
		assert.Equal(t, dir, filepath.Dir(first.tempPath()))
		assert.Equal(t, "phases-cache.tmp", filepath.Base(first.tempPath()))
		assert.NotEqual(t, NewStore(filepath.Join(dir, "progress-cache.txt")).tempPath(), first.tempPath())
	})

	t.Run("write replaces the leftover", func(t *testing.T) {
		store := newTestPhasesStore(t)
		leave(t, store)
		require.NoError(t, store.Write(testPhases()))

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testPhases(), got)
		assert.Equal(t, []string{"phases-cache.json"}, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("write does not keep a wider leftover mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("windows has no unix file modes")
		}
		store := newTestPhasesStore(t)
		leave(t, store)
		require.NoError(t, os.Chmod(store.tempPath(), 0o644)) //nolint:gosec // the wide mode is the test input
		require.NoError(t, store.Write(testPhases()))

		info, err := os.Stat(store.Path())
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("write fails when the leftover cannot be removed", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))
		blockPath(t, store.tempPath())

		p := testPhases()
		p.Entries = p.Entries[:1]
		require.ErrorContains(t, store.Write(p), "delete phases record temp file")

		got, ok, err := store.Read()
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, testPhases(), got)
	})

	t.Run("clear removes the file and the leftover", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))
		leave(t, store)
		require.NoError(t, store.Clear())
		assert.Empty(t, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("clear removes a leftover without a file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		leave(t, store)
		require.NoError(t, store.Clear())
		assert.Empty(t, dirNames(t, filepath.Dir(store.Path())))
	})

	t.Run("clear reports a leftover that cannot be removed", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))
		blockPath(t, store.tempPath())
		require.ErrorContains(t, store.Clear(), "delete phases record temp file")
		assert.NoFileExists(t, store.Path())
	})
}

func TestPhasesStore_Clear(t *testing.T) {
	t.Run("with a file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))
		require.NoError(t, store.Clear())
		assert.NoFileExists(t, store.Path())
	})

	t.Run("without a file", func(t *testing.T) {
		require.NoError(t, newTestPhasesStore(t).Clear())
	})

	t.Run("delete failure", func(t *testing.T) {
		store := newTestPhasesStore(t)
		blockPath(t, store.Path())
		require.NoError(t, os.WriteFile(store.tempPath(), []byte("x"), 0o600))
		require.ErrorContains(t, store.Clear(), "delete phases record")
		assert.DirExists(t, store.Path())
		assert.NoFileExists(t, store.tempPath())
	})

	t.Run("injected delete failure keeps the file", func(t *testing.T) {
		store := newTestPhasesStore(t)
		require.NoError(t, store.Write(testPhases()))
		errDelete := errors.New("delete refused")
		stubRemoveFile(t, func(string) error { return errDelete })

		require.ErrorIs(t, store.Clear(), errDelete)
		assert.FileExists(t, store.Path())
	})
}

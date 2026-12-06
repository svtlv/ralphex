package phase

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/processor/phase/mocks"
	"github.com/svtlv/ralphex/pkg/session"
)

// finishedOrder is the run order of the phases in a full run.
var finishedOrder = []string{
	FinishedTask, FinishedFirstReview, FinishedReviewLoop, FinishedExternalReview, FinishedPostExternalReview, FinishedFinalize,
}

// finishedWorld is the state around a run that a restarted process finds again: the phases file, the
// plan, the branch, HEAD and the review range. a test builds one FinishedPhases for each simulated process.
type finishedWorld struct {
	store     *session.PhasesStore
	planPath  string
	branch    string
	head      string
	base      string          // merge base of the base ref and HEAD
	ancestor  map[string]bool // commits for which MergeBase answers "ancestor of HEAD"
	headErr   error
	branchErr error // when set, CurrentBranch fails
	mbErr     error // when set, every MergeBase call fails
	cfg       Config
	mode      string
	tool      string // effective external tool
	findings  bool   // result of the external review
	log       *mockLogger
}

func newFinishedWorld(t *testing.T) *finishedWorld {
	t.Helper()
	w := &finishedWorld{
		store:    session.NewPhasesStore(filepath.Join(t.TempDir(), "progress-plan.txt")),
		planPath: filepath.Join(t.TempDir(), "plan.md"),
		branch:   "feature", head: "head-1", base: "base-1",
		ancestor: map[string]bool{},
		cfg:      Config{BaseRef: "main"},
		mode:     "full", tool: "codex",
	}
	require.NoError(t, os.WriteFile(w.planPath, []byte("# plan\n"), 0o600))
	return w
}

// finishedBranches is the BranchReader of a finishedWorld.
type finishedBranches struct{ w *finishedWorld }

func (b finishedBranches) CurrentBranch() (string, error) { return b.w.branch, b.w.branchErr }

func (b finishedBranches) MergeBase(ref string) (string, error) {
	switch {
	case b.w.mbErr != nil:
		return "", b.w.mbErr
	case ref == b.w.cfg.BaseRef:
		return b.w.base, nil
	case b.w.ancestor[ref]:
		return ref, nil // an ancestor of HEAD is its own merge base with HEAD
	}
	return "diverged-" + ref, nil
}

// deps builds the shared deps of one process, with the real phases store.
func (w *finishedWorld) deps() *Deps {
	return &Deps{
		Phases: w.store,
		Branch: finishedBranches{w: w},
		Git: &gitCheckerMock{HeadHashFunc: func() (string, error) {
			if w.headErr != nil {
				return "", w.headErr
			}
			return w.head, nil
		}},
	}
}

// process builds the helper of one simulated process with a fresh log.
func (w *finishedWorld) process() *FinishedPhases {
	return w.processWith(w.deps())
}

func (w *finishedWorld) processWith(deps *Deps) *FinishedPhases {
	w.log = newMockLogger("")
	return NewFinishedPhases(FinishedPhasesOpts{
		Cfg: w.cfg, Mode: w.mode, Log: w.log, Deps: deps, Locator: testLocator{path: w.planPath},
	})
}

// opts returns the options that the runner passes for a phase.
func (w *finishedWorld) opts(name string) []FinishedOption {
	if name == FinishedExternalReview {
		return []FinishedOption{WithTool(w.tool)}
	}
	return nil
}

// finish runs the phases in the order given the way the runner does: Skip, run, Done.
func (w *finishedWorld) finish(t *testing.T, f *FinishedPhases, names ...string) {
	t.Helper()
	for _, name := range names {
		_, skipped, err := f.Skip(name, w.opts(name)...)
		require.NoError(t, err)
		require.False(t, skipped, "phase %s must run", name)
		done := w.opts(name)
		if name == FinishedExternalReview {
			done = append(done, WithFindings(w.findings))
		}
		f.Done(name, done...)
	}
}

// skips asks Skip for each phase and returns the answers. it stops asking after the first phase that is not skipped,
// like the runner, which runs that phase and every later one.
func (w *finishedWorld) skips(t *testing.T, f *FinishedPhases, names ...string) (skipped []string) {
	t.Helper()
	for _, name := range names {
		_, ok, err := f.Skip(name, w.opts(name)...)
		require.NoError(t, err)
		if !ok {
			return skipped
		}
		skipped = append(skipped, name)
	}
	return skipped
}

// entryNames returns the names stored in the phases file, nil when there is no file.
func (w *finishedWorld) entryNames(t *testing.T) []string {
	t.Helper()
	p, ok, err := w.store.Read()
	require.NoError(t, err)
	if !ok {
		return nil
	}
	var names []string
	for _, e := range p.Entries {
		names = append(names, e.Name)
	}
	return names
}

func (w *finishedWorld) lines() []string { return logLines(w.log) }

func TestFinishedPhases_SkipsAFinishedRun(t *testing.T) {
	w := newFinishedWorld(t)
	w.findings = true
	w.finish(t, w.process(), finishedOrder...)
	require.Equal(t, finishedOrder, w.entryNames(t))

	f := w.process()
	entries := make([]session.PhaseEntry, 0, len(finishedOrder))
	for _, name := range finishedOrder {
		entry, skipped, err := f.Skip(name, w.opts(name)...)
		require.NoError(t, err)
		require.True(t, skipped, name)
		entries = append(entries, entry)
	}

	assert.Equal(t, finishedOrder, w.entryNames(t), "a skip keeps the file")
	for _, name := range finishedOrder {
		assert.Contains(t, w.lines(), "skipping "+name+": finished in the previous run")
	}
	assert.True(t, entries[3].HadFindings)
	assert.Equal(t, "codex", entries[3].ExternalTool)
	assert.False(t, entries[0].HadFindings)
}

func TestFinishedPhases_NoFileRunsEveryPhaseSilently(t *testing.T) {
	w := newFinishedWorld(t)
	f := w.process()

	assert.Empty(t, w.skips(t, f, finishedOrder...))
	assert.Empty(t, w.lines(), "a first run logs nothing about skipping")
	assert.Empty(t, w.entryNames(t))
}

func TestFinishedPhases_HeadAndAncestor(t *testing.T) {
	tests := []struct {
		name        string
		moveHead    func(w *finishedWorld)
		wantSkipped []string
		wantReason  string
	}{
		{
			name:        "head moved forward by an outside commit still skips",
			moveHead:    func(w *finishedWorld) { w.head = "head-2"; w.ancestor["head-1"] = true },
			wantSkipped: []string{FinishedTask, FinishedFirstReview},
		},
		{
			name:       "head rewritten runs the phase again",
			moveHead:   func(w *finishedWorld) { w.head = "head-rewritten" },
			wantReason: "HEAD rewritten",
		},
		{
			name:       "ancestor test fails",
			moveHead:   func(w *finishedWorld) { w.head = "head-2"; w.mbErr = errors.New("git failed") },
			wantReason: "HEAD ancestry unknown",
		},
		{
			name:       "unreadable head",
			moveHead:   func(w *finishedWorld) { w.headErr = errors.New("git failed") },
			wantReason: "HEAD unreadable",
		},
		{
			name:       "empty head",
			moveHead:   func(w *finishedWorld) { w.head = "" },
			wantReason: "HEAD unreadable",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newFinishedWorld(t)
			w.finish(t, w.process(), FinishedTask, FinishedFirstReview)
			tt.moveHead(w)

			f := w.process()
			got := w.skips(t, f, FinishedTask, FinishedFirstReview)

			assert.Equal(t, tt.wantSkipped, got)
			if tt.wantReason != "" {
				assert.Contains(t, w.lines(), "not skipping task: "+tt.wantReason)
				assert.Empty(t, w.entryNames(t), "the file is cut at the first phase that runs")
			} else {
				assert.Equal(t, []string{FinishedTask, FinishedFirstReview}, w.entryNames(t))
			}
		})
	}
}

func TestFinishedPhases_StateChangesRunThePhaseAgain(t *testing.T) {
	tests := []struct {
		name        string
		change      func(w *finishedWorld)
		wantSkipped []string
		wantReason  string
	}{
		{
			name:       "plan changed",
			change:     func(w *finishedWorld) { writeFile(t, w.planPath, "# plan\n- [x] more\n") },
			wantReason: "plan changed",
		},
		{
			name:       "plan unreadable",
			change:     func(w *finishedWorld) { require.NoError(t, os.Remove(w.planPath)) },
			wantReason: "plan unreadable",
		},
		{
			name:       "branch changed",
			change:     func(w *finishedWorld) { w.branch = "other" },
			wantReason: "branch changed",
		},
		{
			name:       "branch unreadable",
			change:     func(w *finishedWorld) { w.branchErr = errors.New("git failed") },
			wantReason: "branch unreadable",
		},
		{
			name:        "base ref changed",
			change:      func(w *finishedWorld) { w.cfg.BaseRef = "develop" },
			wantSkipped: []string{FinishedTask},
			wantReason:  "base ref changed",
		},
		{
			name:        "merge base of the same ref moved",
			change:      func(w *finishedWorld) { w.base = "base-2" },
			wantSkipped: []string{FinishedTask},
			wantReason:  "base commit changed",
		},
		{
			name:        "merge base unreadable",
			change:      func(w *finishedWorld) { w.mbErr = errors.New("no merge base") },
			wantSkipped: []string{FinishedTask},
			wantReason:  "base commit changed",
		},
		{
			name:        "base ref removed",
			change:      func(w *finishedWorld) { w.cfg.BaseRef = "" },
			wantSkipped: []string{FinishedTask},
			wantReason:  "base ref changed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newFinishedWorld(t)
			w.finish(t, w.process(), FinishedTask, FinishedFirstReview, FinishedReviewLoop)
			tt.change(w)

			f := w.process()
			got := w.skips(t, f, FinishedTask, FinishedFirstReview, FinishedReviewLoop)

			assert.Equal(t, tt.wantSkipped, got)
			next := FinishedTask
			if len(got) > 0 {
				next = finishedOrder[len(got)]
			}
			assert.Contains(t, w.lines(), "not skipping "+next+": "+tt.wantReason)
			assert.Equal(t, tt.wantSkipped, w.entryNames(t), "the file keeps only the entries that were skipped")
			for _, line := range w.lines() {
				assert.NotContains(t, line, "head-1")
				assert.NotContains(t, line, "feature")
				assert.NotContains(t, line, w.planPath)
			}
		})
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestFinishedPhases_SamePlanContentAtAnotherPathDoesNotSkip(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask, FinishedFirstReview)

	// a second plan with the same basename and identical content, found by a run that shares the log path
	other := filepath.Join(t.TempDir(), filepath.Base(w.planPath))
	writeFile(t, other, "# plan\n")
	w.planPath = other

	got := w.skips(t, w.process(), FinishedTask, FinishedFirstReview)

	assert.Empty(t, got)
	assert.Contains(t, w.lines(), "not skipping task: plan path changed")
	assert.Empty(t, w.entryNames(t))
}

func TestFinishedPhases_PlanPathIsAbsoluteAndClean(t *testing.T) {
	w := newFinishedWorld(t)
	dir := filepath.Dir(w.planPath)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o700))
	sep := string(filepath.Separator)
	w.planPath = dir + sep + "sub" + sep + ".." + sep + "plan.md" // not cleaned: filepath.Join would clean it
	w.finish(t, w.process(), FinishedTask)

	p, ok, err := w.store.Read()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(dir, "plan.md"), p.Entries[0].PlanFile)

	// the same file under another spelling is the same plan
	w.planPath = filepath.Join(dir, "plan.md")
	assert.Equal(t, []string{FinishedTask}, w.skips(t, w.process(), FinishedTask))
}

func TestFinishedPhases_ExternalToolChangeIsNotReused(t *testing.T) {
	w := newFinishedWorld(t)
	w.findings = true
	w.finish(t, w.process(), finishedOrder[:5]...)

	w.tool = "custom"
	f := w.process()
	got := w.skips(t, f, finishedOrder...)

	assert.Equal(t, finishedOrder[:3], got)
	assert.Contains(t, w.lines(), "not skipping external-review: external tool changed")
	assert.Equal(t, finishedOrder[:3], w.entryNames(t), "the external entry and the later one are cut")

	// the phases after it stay unskipped for the rest of the run, even though the file held them
	_, skipped, err := f.Skip(FinishedPostExternalReview)
	require.NoError(t, err)
	assert.False(t, skipped)
}

func TestFinishedPhases_ExternalToolRequiredForTheExternalEntry(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), finishedOrder[:4]...)

	f := w.process()
	for _, name := range finishedOrder[:3] {
		_, skipped, err := f.Skip(name)
		require.NoError(t, err)
		require.True(t, skipped)
	}
	_, skipped, err := f.Skip(FinishedExternalReview) // no WithTool: the effective tool is unknown here

	require.NoError(t, err)
	assert.False(t, skipped)
	assert.Contains(t, w.lines(), "not skipping external-review: external tool changed")
}

func TestFinishedPhases_RunLevelMismatchIgnoresTheFile(t *testing.T) {
	tests := []struct {
		name       string
		change     func(w *finishedWorld)
		wantReason string
	}{
		{name: "mode changed", change: func(w *finishedWorld) { w.mode = "review" }, wantReason: "mode changed"},
		{
			name: "executor changed", wantReason: "executor changed",
			change: func(w *finishedWorld) { w.cfg.AppConfig = &config.Config{Executor: config.ExecutorCodex} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newFinishedWorld(t)
			w.finish(t, w.process(), FinishedTask, FinishedFirstReview)
			tt.change(w)

			got := w.skips(t, w.process(), FinishedTask, FinishedFirstReview)

			assert.Empty(t, got)
			assert.Contains(t, w.lines(), "not skipping task: "+tt.wantReason)
			assert.Empty(t, w.entryNames(t), "the whole file is deleted")
		})
	}
}

func TestFinishedPhases_DiscardedFile(t *testing.T) {
	w := newFinishedWorld(t)
	require.NoError(t, os.WriteFile(w.store.Path(), []byte("{not json"), 0o600))

	got := w.skips(t, w.process(), FinishedTask)

	assert.Empty(t, got)
	assert.Contains(t, w.lines(), "not skipping task: unusable phases record")
	_, err := os.Stat(w.store.Path())
	assert.ErrorIs(t, err, os.ErrNotExist, "the unusable file is gone")
}

func TestFinishedPhases_StopsSkippingAfterAPhaseRuns(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask, FinishedFirstReview, FinishedReviewLoop)

	// the task phase is skipped, then the plan is edited, so the first review runs again
	f := w.process()
	_, skipped, err := f.Skip(FinishedTask)
	require.NoError(t, err)
	require.True(t, skipped)
	writeFile(t, w.planPath, "# plan\nedited\n")
	_, skipped, err = f.Skip(FinishedFirstReview)
	require.NoError(t, err)
	assert.False(t, skipped)

	// the plan is restored: the entry of the review loop would match again, but must not be used
	writeFile(t, w.planPath, "# plan\n")
	_, skipped, err = f.Skip(FinishedReviewLoop)

	require.NoError(t, err)
	assert.False(t, skipped, "a later entry is never used after an earlier phase ran")
	assert.Equal(t, []string{FinishedTask}, w.entryNames(t))
}

func TestFinishedPhases_DoneAfterARunPhaseReplacesLaterEntries(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask, FinishedFirstReview, FinishedReviewLoop)

	// the restarted run skips the task, then runs the first review again (its entry mismatches)
	f := w.process()
	_, skipped, err := f.Skip(FinishedTask)
	require.NoError(t, err)
	require.True(t, skipped)
	w.head = "head-2" // not a descendant of head-1: the history was rewritten
	_, skipped, err = f.Skip(FinishedFirstReview)
	require.NoError(t, err)
	require.False(t, skipped)
	assert.Equal(t, []string{FinishedTask}, w.entryNames(t), "cut before the phase runs")

	f.Done(FinishedFirstReview)

	assert.Equal(t, []string{FinishedTask, FinishedFirstReview}, w.entryNames(t))
	p, _, err := w.store.Read()
	require.NoError(t, err)
	assert.Equal(t, "head-2", p.Entries[1].Head, "the new entry holds the HEAD at the end of the phase")
}

func TestFinishedPhases_FailClosed(t *testing.T) {
	cutErr := errors.New("disk full")

	t.Run("a failed cut returns an error and keeps the file as it was", func(t *testing.T) {
		w := newFinishedWorld(t)
		w.finish(t, w.process(), FinishedTask, FinishedFirstReview)
		before, err := os.ReadFile(w.store.Path())
		require.NoError(t, err)
		writeFile(t, w.planPath, "# plan\nedited\n") // every entry mismatches, so the cut deletes the file

		store := &mocks.PhasesStoreMock{
			ReadFunc:  w.store.Read,
			WriteFunc: func(session.Phases) error { return cutErr },
			ClearFunc: func() error { return cutErr },
		}
		deps := w.deps()
		deps.Phases = store
		f := w.processWith(deps)

		_, skipped, skipErr := f.Skip(FinishedTask)

		require.ErrorIs(t, skipErr, cutErr)
		assert.False(t, skipped)
		after, err := os.ReadFile(w.store.Path())
		require.NoError(t, err)
		assert.Equal(t, before, after)
		assert.Len(t, store.ClearCalls(), 1)
	})

	t.Run("a failed rewrite of the kept prefix returns an error", func(t *testing.T) {
		w := newFinishedWorld(t)
		w.finish(t, w.process(), FinishedTask, FinishedFirstReview)
		w.base = "base-2" // only the review entry mismatches: the task entry has no review range

		store := &mocks.PhasesStoreMock{
			ReadFunc:  w.store.Read,
			WriteFunc: func(session.Phases) error { return cutErr },
			ClearFunc: func() error { return cutErr },
		}
		deps := w.deps()
		deps.Phases = store
		f := w.processWith(deps)
		_, skipped, err := f.Skip(FinishedTask)
		require.NoError(t, err)
		require.True(t, skipped)

		_, skipped, err = f.Skip(FinishedFirstReview)

		require.ErrorIs(t, err, cutErr)
		assert.False(t, skipped)
		assert.Equal(t, []string{FinishedTask, FinishedFirstReview}, w.entryNames(t))
	})

	t.Run("a store that fails once and then works leaves no old entry", func(t *testing.T) {
		w := newFinishedWorld(t)
		w.finish(t, w.process(), FinishedTask, FinishedFirstReview)
		writeFile(t, w.planPath, "# plan\nedited\n")

		failures := 1
		store := &mocks.PhasesStoreMock{
			ReadFunc:  w.store.Read,
			WriteFunc: w.store.Write,
			ClearFunc: func() error {
				if failures > 0 {
					failures--
					return cutErr
				}
				return w.store.Clear()
			},
		}
		deps := w.deps()
		deps.Phases = store
		f := w.processWith(deps)

		_, _, err := f.Skip(FinishedTask)
		require.ErrorIs(t, err, cutErr)
		_, skipped, err := f.Skip(FinishedTask) // the caller may try again

		require.NoError(t, err)
		assert.False(t, skipped)
		assert.Empty(t, w.entryNames(t))
	})

	t.Run("a failed delete of a mismatched file returns an error", func(t *testing.T) {
		w := newFinishedWorld(t)
		w.finish(t, w.process(), FinishedTask)
		w.mode = "review"
		store := &mocks.PhasesStoreMock{ReadFunc: w.store.Read, ClearFunc: func() error { return cutErr }}
		deps := w.deps()
		deps.Phases = store
		f := w.processWith(deps)

		_, skipped, err := f.Skip(FinishedTask)

		require.ErrorIs(t, err, cutErr)
		assert.False(t, skipped)
		assert.Equal(t, []string{FinishedTask}, w.entryNames(t))
	})

	t.Run("a read error that keeps the file is cleared, and a failed clear returns an error", func(t *testing.T) {
		w := newFinishedWorld(t)
		readErr := errors.New("permission denied")
		deps := w.deps()
		deps.Phases = &mocks.PhasesStoreMock{
			ReadFunc:  func() (session.Phases, bool, error) { return session.Phases{}, false, readErr },
			ClearFunc: func() error { return cutErr },
		}
		f := w.processWith(deps)

		_, skipped, err := f.Skip(FinishedTask)

		require.ErrorIs(t, err, cutErr)
		assert.False(t, skipped)
	})

	t.Run("a read error that clears cleanly runs the phase", func(t *testing.T) {
		w := newFinishedWorld(t)
		deps := w.deps()
		deps.Phases = &mocks.PhasesStoreMock{
			ReadFunc:  func() (session.Phases, bool, error) { return session.Phases{}, false, errors.New("permission denied") },
			ClearFunc: func() error { return nil },
		}
		f := w.processWith(deps)

		_, skipped, err := f.Skip(FinishedTask)

		require.NoError(t, err)
		assert.False(t, skipped)
		assert.Contains(t, w.lines(), "not skipping task: unreadable phases record")
	})
}

func TestFinishedPhases_ReadsTheFileOnce(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask, FinishedFirstReview)
	reads := 0
	deps := w.deps()
	deps.Phases = &mocks.PhasesStoreMock{
		ReadFunc: func() (session.Phases, bool, error) { reads++; return w.store.Read() },
	}
	f := w.processWith(deps)

	assert.Equal(t, []string{FinishedTask, FinishedFirstReview}, w.skips(t, f, FinishedTask, FinishedFirstReview))
	assert.Equal(t, 1, reads)
}

func TestFinishedPhases_DoneRecordsTheStateAtTheEndOfThePhase(t *testing.T) {
	w := newFinishedWorld(t)
	w.findings = true
	w.finish(t, w.process(), FinishedTask, FinishedFirstReview, FinishedReviewLoop, FinishedExternalReview)

	p, ok, err := w.store.Read()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "full", p.Mode)
	assert.Equal(t, "claude", p.Executor)
	assert.Equal(t, w.planPath, p.PlanFile)
	require.Len(t, p.Entries, 4)
	task, first, ext := p.Entries[0], p.Entries[1], p.Entries[3]
	assert.Equal(t, w.planPath, task.PlanFile)
	assert.NotEmpty(t, task.PlanHash)
	assert.Equal(t, "feature", task.Branch)
	assert.Equal(t, "head-1", task.Head)
	assert.Empty(t, task.BaseRef, "the task entry has no review range")
	assert.Empty(t, task.BaseCommit)
	assert.False(t, task.Finished.IsZero())
	assert.Equal(t, "main", first.BaseRef)
	assert.Equal(t, "base-1", first.BaseCommit)
	assert.Equal(t, "codex", ext.ExternalTool)
	assert.True(t, ext.HadFindings)
	assert.Empty(t, first.ExternalTool)
}

func TestFinishedPhases_DoneRecordsNothingForAnUnreadableValue(t *testing.T) {
	tests := []struct {
		name   string
		change func(w *finishedWorld)
		phase  string
	}{
		{name: "plan unreadable", change: func(w *finishedWorld) { require.NoError(t, os.Remove(w.planPath)) }, phase: FinishedTask},
		{name: "branch unreadable", change: func(w *finishedWorld) { w.branch = "" }, phase: FinishedTask},
		{name: "HEAD unreadable", change: func(w *finishedWorld) { w.headErr = errors.New("git failed") }, phase: FinishedTask},
		{name: "HEAD empty", change: func(w *finishedWorld) { w.head = "" }, phase: FinishedTask},
		{name: "merge base unreadable", change: func(w *finishedWorld) { w.mbErr = errors.New("no merge base") }, phase: FinishedFirstReview},
		{name: "text that is not UTF-8", change: func(w *finishedWorld) { w.branch = "bad\xff" }, phase: FinishedTask},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newFinishedWorld(t)
			tt.change(w)
			f := w.process()

			f.Done(tt.phase)

			assert.Empty(t, w.entryNames(t))
			require.NotEmpty(t, w.lines())
			assert.Contains(t, w.lines()[0], "warning: finished "+tt.phase+" phase not recorded")
			assert.NotContains(t, w.lines()[0], "head-1")
		})
	}
}

func TestFinishedPhases_ADoneThatRecordsNothingEndsTheRecording(t *testing.T) {
	w := newFinishedWorld(t)
	w.mbErr = errors.New("no merge base") // the task phase needs no merge base, the review phase does
	f := w.process()
	w.finish(t, f, FinishedTask, FinishedFirstReview, FinishedReviewLoop)

	// a later phase must not be recorded behind the missing one: the file stays a contiguous prefix
	assert.Equal(t, []string{FinishedTask}, w.entryNames(t))
}

func TestFinishedPhases_UnfinishedEndsTheRecording(t *testing.T) {
	w := newFinishedWorld(t)
	f := w.process()
	w.finish(t, f, FinishedTask, FinishedFirstReview, FinishedReviewLoop)

	// the external review ran but did not finish (a manual break), so the runner records nothing for it
	f.Unfinished()
	f.Done(FinishedPostExternalReview)
	f.Done(FinishedFinalize)

	assert.Equal(t, []string{FinishedTask, FinishedFirstReview, FinishedReviewLoop}, w.entryNames(t),
		"no phase is recorded behind the unfinished one")
}

func TestFinishedPhases_UnfinishedOnANilReceiver(t *testing.T) {
	var f *FinishedPhases
	assert.NotPanics(t, f.Unfinished)
}

func TestFinishedPhases_AFailedWriteOfAnEntryOnlyWarns(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask)
	deps := w.deps()
	deps.Phases = &mocks.PhasesStoreMock{
		ReadFunc:  w.store.Read,
		WriteFunc: func(session.Phases) error { return errors.New("disk full") },
		ClearFunc: w.store.Clear,
	}
	f := w.processWith(deps)
	_, skipped, err := f.Skip(FinishedTask)
	require.NoError(t, err)
	require.True(t, skipped)
	_, skipped, err = f.Skip(FinishedFirstReview)
	require.NoError(t, err)
	require.False(t, skipped)

	f.Done(FinishedFirstReview)

	assert.Contains(t, w.lines()[len(w.lines())-1], "warning: finished first-review phase not recorded")
	assert.Equal(t, []string{FinishedTask}, w.entryNames(t), "the entries before it stay valid")
}

func TestFinishedPhases_PlanlessRuns(t *testing.T) {
	for _, mode := range []string{"review", "codex-only"} {
		t.Run(mode, func(t *testing.T) {
			w := newFinishedWorld(t)
			w.mode = mode
			w.planPath = "" // no plan file: the path and the hash are both empty
			w.finish(t, w.process(), FinishedFirstReview, FinishedReviewLoop)

			p, ok, err := w.store.Read()
			require.NoError(t, err)
			require.True(t, ok)
			assert.Empty(t, p.Entries[0].PlanFile)
			assert.Empty(t, p.Entries[0].PlanHash)

			got := w.skips(t, w.process(), FinishedFirstReview, FinishedReviewLoop)

			assert.Equal(t, []string{FinishedFirstReview, FinishedReviewLoop}, got)
		})
	}

	t.Run("a plan that appears after a planless run is not the same run", func(t *testing.T) {
		w := newFinishedWorld(t)
		w.mode = "review"
		planned := w.planPath
		w.planPath = ""
		w.finish(t, w.process(), FinishedFirstReview)
		w.planPath = planned

		assert.Empty(t, w.skips(t, w.process(), FinishedFirstReview))
	})

	t.Run("a nil locator is a planless run", func(t *testing.T) {
		w := newFinishedWorld(t)
		newProcess := func() *FinishedPhases {
			return NewFinishedPhases(FinishedPhasesOpts{Cfg: w.cfg, Mode: w.mode, Log: newMockLogger(""), Deps: w.deps()})
		}
		f := newProcess()
		f.Done(FinishedTask)

		_, skipped, err := newProcess().Skip(FinishedTask)

		require.NoError(t, err)
		assert.True(t, skipped)
	})
}

func TestFinishedPhases_NoOpWithoutItsParts(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask)
	complete := w.deps()
	tests := []struct {
		name string
		f    *FinishedPhases
	}{
		{name: "nil receiver", f: nil},
		{name: "nil deps", f: NewFinishedPhases(FinishedPhasesOpts{Mode: "full", Log: newMockLogger("")})},
		{name: "no phases store", f: w.processWith(&Deps{Branch: complete.Branch, Git: complete.Git})},
		{name: "no branch reader", f: w.processWith(&Deps{Phases: complete.Phases, Git: complete.Git})},
		{name: "no git checker", f: w.processWith(&Deps{Phases: complete.Phases, Branch: complete.Branch})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, skipped, err := tt.f.Skip(FinishedTask)
			require.NoError(t, err)
			assert.False(t, skipped)

			tt.f.Done(FinishedFirstReview)

			assert.Equal(t, []string{FinishedTask}, w.entryNames(t), "nothing is cut and nothing is written")
		})
	}
}

func TestFinishedPhases_DepsAreReadOnEachCall(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask)
	deps := &Deps{}
	f := w.processWith(deps)

	_, skipped, err := f.Skip(FinishedTask)
	require.NoError(t, err)
	assert.False(t, skipped, "the deps are not wired yet")

	full := w.deps()
	deps.Phases, deps.Branch, deps.Git = full.Phases, full.Branch, full.Git
	_, skipped, err = f.Skip(FinishedTask)

	require.NoError(t, err)
	assert.True(t, skipped, "the helper sees the deps that were wired later")
}

func TestFinishedPhases_MissingEntryLogsAndCuts(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask, FinishedFirstReview)

	f := w.process()
	got := w.skips(t, f, FinishedTask, FinishedFirstReview, FinishedReviewLoop)

	assert.Equal(t, []string{FinishedTask, FinishedFirstReview}, got)
	assert.Contains(t, w.lines(), "not skipping review-loop: not finished in the previous run")
	assert.Equal(t, []string{FinishedTask, FinishedFirstReview}, w.entryNames(t))
}

func TestFinishedPhases_AnotherPhaseOrderCutsTheFile(t *testing.T) {
	w := newFinishedWorld(t)
	w.finish(t, w.process(), FinishedTask, FinishedFirstReview)

	// a run that asks for a phase that the file does not list next must not skip a later entry
	f := w.process()
	_, skipped, err := f.Skip(FinishedTask)
	require.NoError(t, err)
	require.True(t, skipped)
	_, skipped, err = f.Skip(FinishedReviewLoop)

	require.NoError(t, err)
	assert.False(t, skipped)
	assert.Equal(t, []string{FinishedTask}, w.entryNames(t))
}

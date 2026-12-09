package phase

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/svtlv/ralphex/pkg/session"
)

// names of the phases that a restarted run can skip, in run order. a runner mode uses the part of
// this order that it runs.
const (
	FinishedTask               = "task"
	FinishedFirstReview        = "first-review"
	FinishedReviewLoop         = "review-loop"
	FinishedExternalReview     = "external-review"
	FinishedPostExternalReview = "post-external-review"
	FinishedFinalize           = "finalize"
)

// FinishedOption sets an optional detail of a Skip or Done call.
type FinishedOption func(*finishedOpts)

type finishedOpts struct {
	tool        string
	hadFindings bool
}

// WithTool names the effective external review tool ("codex" or "custom"). Done stores it and Skip
// requires the stored entry to carry the same one, because a result of another tool is not reusable.
func WithTool(tool string) FinishedOption {
	return func(o *finishedOpts) { o.tool = tool }
}

// WithFindings tells Done whether the external review found issues, which decides whether the
// post-external review runs after a restart. Skip ignores it: the caller reads it from the entry.
func WithFindings(hadFindings bool) FinishedOption {
	return func(o *finishedOpts) { o.hadFindings = hadFindings }
}

func newFinishedOpts(opts []FinishedOption) finishedOpts {
	var o finishedOpts
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// FinishedPhases remembers which phases a run finished, in the phases file that sits beside the
// progress file, and tells a restarted run which of them it can skip.
//
// the file holds a contiguous prefix of the run order. Skip walks that prefix: an entry that still
// matches the plan, branch, HEAD, base range and external tool is skipped, and the first phase that
// is not skipped cuts the file at that point, because the phase that runs may commit and so changes
// the state that every later entry described. Done appends the entry of a phase that finished.
//
// the cut must succeed before a phase runs. an old entry left on disk could match again after a
// later run restores an old plan, so Skip returns the error and the caller stops without running the
// phase. recording a finished phase is best effort and only warns.
//
// every method does nothing on a nil receiver and while the store, the branch reader or the git
// checker is not wired: the deps are late bound and read on each call.
type FinishedPhases struct {
	cfg     Config
	mode    string
	log     Logger
	deps    *Deps
	locator Locator

	loaded  bool                 // the file was read (once)
	hadFile bool                 // the file existed, so a missing entry is worth a log line
	kept    []session.PhaseEntry // what the file holds now
	pos     int                  // entries of kept that Skip used, the first unused one is the next to match
	stopped bool                 // a phase ran, so no later entry is used
	gap     bool                 // a phase finished but was not recorded, so no later phase is recorded
}

// FinishedPhasesOpts contains dependencies for FinishedPhases.
type FinishedPhasesOpts struct {
	Cfg     Config
	Mode    string // runner mode name, a restart in another mode ignores the file
	Log     Logger
	Deps    *Deps   // late-bound shared deps: the phases store, the branch reader and the git checker
	Locator Locator // resolves the plan file whose path and hash an entry keeps
}

// NewFinishedPhases creates the finished-phases helper of one run.
func NewFinishedPhases(opts FinishedPhasesOpts) *FinishedPhases {
	return &FinishedPhases{cfg: opts.Cfg, mode: opts.Mode, log: opts.Log, deps: opts.Deps, locator: opts.Locator}
}

// ready reports whether the helper can read and write the file and compare the state.
func (f *FinishedPhases) ready() bool {
	return f != nil && f.deps != nil && f.deps.Phases != nil && f.deps.Branch != nil && f.deps.Git != nil
}

// Skip reports whether the phase finished in the previous run and its entry still matches, so the
// caller can skip the phase and read details (such as HadFindings) from the returned entry.
//
// when the phase must run, Skip first removes the entries from this phase onward from the file and
// returns false. it stops skipping for the rest of the run. a failed cut returns an error and the
// caller must not run the phase. a log line tells why a phase that the file lists is not skipped.
func (f *FinishedPhases) Skip(name string, opts ...FinishedOption) (session.PhaseEntry, bool, error) {
	if !f.ready() {
		return session.PhaseEntry{}, false, nil
	}
	if !f.stopped {
		if err := f.load(name); err != nil {
			return session.PhaseEntry{}, false, err
		}
	}
	if f.stopped {
		return session.PhaseEntry{}, false, nil
	}

	if f.pos >= len(f.kept) || f.kept[f.pos].Name != name {
		if f.hadFile {
			f.log.Print("not skipping %s: not finished in the previous run", name)
		}
		return session.PhaseEntry{}, false, f.cut()
	}
	entry := f.kept[f.pos]
	if reason := f.entryMismatch(entry, newFinishedOpts(opts)); reason != "" {
		f.log.Print("not skipping %s: %s", name, reason)
		return session.PhaseEntry{}, false, f.cut()
	}
	f.pos++
	f.log.Print("skipping %s: finished in the previous run", name)
	return entry, true, nil
}

// Done records that the phase finished, after the entries that Skip used. the entry holds the state
// at the end of the phase. nothing is recorded, with a warning, when a value cannot be read or the
// write fails, and then no later phase is recorded either, so the file stays a contiguous prefix.
func (f *FinishedPhases) Done(name string, opts ...FinishedOption) {
	if !f.ready() || f.gap {
		return
	}
	o := newFinishedOpts(opts)
	entry, planPath, err := f.newEntry(name, o)
	if err != nil {
		f.gap = true
		f.log.Print("warning: finished %s phase not recorded: %v", name, err)
		return
	}
	entries := append(slices.Clone(f.kept[:f.pos]), entry)
	err = f.deps.Phases.Write(session.Phases{
		Mode: f.mode, Executor: f.cfg.executorName(), PlanFile: planPath, Entries: entries,
	})
	if err != nil {
		f.gap = true
		f.log.Print("warning: finished %s phase not recorded: %v", name, err)
		return
	}
	f.kept, f.pos = entries, len(entries)
	// the entry of this phase exists now, so a later Skip must not look at the entries it replaced
	f.stopped = true
}

// Unfinished tells the helper that a phase ran but did not finish cleanly (a manual break, a disabled or
// failed step), so the caller records nothing for it. no later phase is recorded either: the file
// holds a contiguous prefix, and a phase that ran after an unrecorded one would leave a gap that
// the next run could only cut.
func (f *FinishedPhases) Unfinished() {
	if f == nil {
		return
	}
	f.gap = true
}

// load reads the file on the first call and checks the run-level fields. a file that does not fit
// this run is deleted and ends the skipping. a failed read or delete returns an error and the file
// is read again on the next call.
func (f *FinishedPhases) load(name string) error {
	if f.loaded {
		return nil
	}
	p, ok, err := f.deps.Phases.Read()
	switch {
	case errors.Is(err, session.ErrDiscarded):
		// Read deleted the file
		f.log.Print("not skipping %s: unusable phases record", name)
		f.loaded, f.stopped = true, true
		return nil
	case err != nil:
		f.log.Print("not skipping %s: unreadable phases record", name)
		if clearErr := f.deps.Phases.Clear(); clearErr != nil {
			return fmt.Errorf("delete unreadable phases record: %w", clearErr)
		}
		f.loaded, f.stopped = true, true
		return nil
	case !ok:
		f.loaded, f.stopped = true, true
		return nil
	}

	if reason := p.Mismatch(f.mode, f.cfg.executorName()); reason != "" {
		f.log.Print("not skipping %s: %s", name, reason)
		if clearErr := f.deps.Phases.Clear(); clearErr != nil {
			return fmt.Errorf("delete mismatched phases record: %w", clearErr)
		}
		f.loaded, f.stopped = true, true
		return nil
	}
	f.loaded, f.hadFile = true, true
	f.kept = p.Entries
	return nil
}

// cut removes the entries from the first unused one onward from the file and ends the skipping.
// the file is rewritten with the entries that were used, or deleted when there are none.
// it changes nothing when the cut fails, so the next call tries again.
func (f *FinishedPhases) cut() error {
	if f.pos < len(f.kept) {
		var err error
		if f.pos == 0 {
			err = f.deps.Phases.Clear()
		} else {
			err = f.deps.Phases.Write(session.Phases{
				Mode: f.mode, Executor: f.cfg.executorName(), PlanFile: f.kept[0].PlanFile,
				Entries: slices.Clone(f.kept[:f.pos]),
			})
		}
		if err != nil {
			return fmt.Errorf("cut finished phases: %w", err)
		}
		f.kept = slices.Clone(f.kept[:f.pos])
	}
	f.stopped = true
	return nil
}

// entryMismatch returns "" when the entry matches the current state, otherwise the reason that the
// phase runs again. an unreadable value is a mismatch. a reason never holds a value.
func (f *FinishedPhases) entryMismatch(e session.PhaseEntry, o finishedOpts) string {
	planPath, planHash, err := f.plan()
	if err != nil {
		return "plan unreadable"
	}
	branch, err := f.deps.Branch.CurrentBranch()
	if err != nil {
		return "branch unreadable"
	}
	state := session.PhaseState{PlanFile: planPath, PlanHash: planHash, Branch: branch, ExternalTool: o.tool}
	if e.Name != FinishedTask {
		// the base values belong to the entries after the task phase, which Done records with them.
		// a ref that differs from the recorded one needs no merge base, the entry is rejected for the ref
		state.BaseRef = f.cfg.BaseRef
		if f.cfg.BaseRef != "" && f.cfg.BaseRef == e.BaseRef {
			state.BaseCommit = f.mergeBase(f.cfg.BaseRef)
		}
	}
	if reason := e.Mismatch(state); reason != "" {
		return reason
	}
	return f.headMismatch(e.Head)
}

// headMismatch returns "" when the recorded HEAD is the current HEAD or an ancestor of it, so that
// a commit made outside ralphex since the phase still skips it. a rewrite, a HEAD that cannot be
// read and a failed ancestor test give a reason.
func (f *FinishedPhases) headMismatch(recorded string) string {
	current, err := f.deps.Git.HeadHash()
	if err != nil || current == "" {
		return "HEAD unreadable"
	}
	if current == recorded {
		return ""
	}
	// the merge base of an ancestor and HEAD is the ancestor itself
	base, err := f.deps.Branch.MergeBase(recorded)
	if err != nil {
		return "HEAD ancestry unknown"
	}
	if base != recorded {
		return "HEAD rewritten"
	}
	return ""
}

// newEntry reads the state at the end of a phase. it returns an error that names what is missing.
// a phase is recorded only when the plan (unless the run has none), the branch and HEAD are known,
// and, for an entry after the task phase, when the merge base of the review range is known.
func (f *FinishedPhases) newEntry(name string, o finishedOpts) (session.PhaseEntry, string, error) {
	planPath, planHash, err := f.plan()
	if err != nil {
		return session.PhaseEntry{}, "", errors.New("plan unreadable")
	}
	branch, err := f.deps.Branch.CurrentBranch()
	if err != nil || branch == "" {
		return session.PhaseEntry{}, "", errors.New("branch unknown")
	}
	head, err := f.deps.Git.HeadHash()
	if err != nil || head == "" {
		return session.PhaseEntry{}, "", errors.New("HEAD unknown")
	}
	entry := session.PhaseEntry{
		Name: name, PlanFile: planPath, PlanHash: planHash, Branch: branch, Head: head,
		Finished: time.Now(), HadFindings: o.hadFindings, ExternalTool: o.tool,
	}
	if name != FinishedTask {
		entry.BaseRef = f.cfg.BaseRef
		if entry.BaseRef != "" {
			if entry.BaseCommit = f.mergeBase(entry.BaseRef); entry.BaseCommit == "" {
				return session.PhaseEntry{}, "", errors.New("review base unknown")
			}
		}
	}
	return entry, planPath, nil
}

// plan returns the plan path the run resolved, absolute and clean, and the hash of its content.
// a run without a plan file gives two empty values. a plan path that cannot be made absolute or
// read is an error, so an unreadable plan never looks like no plan.
func (f *FinishedPhases) plan() (path, hash string, err error) {
	if f.locator == nil {
		return "", "", nil
	}
	located := f.locator.Path()
	if located == "" {
		return "", "", nil
	}
	hash, err = planFileHash(located)
	if err != nil {
		return "", "", err
	}
	path, err = filepath.Abs(located)
	if err != nil {
		return "", "", fmt.Errorf("resolve plan path: %w", err)
	}
	return filepath.Clean(path), hash, nil
}

// mergeBase returns the merge base of ref and HEAD, "" when it cannot be read.
func (f *FinishedPhases) mergeBase(ref string) string {
	base, err := f.deps.Branch.MergeBase(ref)
	if err != nil {
		return ""
	}
	return base
}

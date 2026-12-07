package phase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/plan"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

// resumeCompletionRules ends every resume prompt. a resume prompt must not demand a signal on its
// own: the default review prompts end a round that fixed issues with a plain-text summary and no
// signal, so completion rules stay with the original instructions that the resumed session holds.
const resumeCompletionRules = `by following the completion rules of the original instructions exactly:
emit a signal only where those instructions require one, and otherwise end as they describe.`

// resumeReviewPrompt is sent instead of the full review prompt when a retried review round resumes
// its session.
const resumeReviewPrompt = `Your previous session for this review round was interrupted before it finished.
Continue where you stopped. Do not repeat research, file reads or agent runs that already finished.
Finish the review ` + resumeCompletionRules

// resumePlanPrompt is sent when a plan creation iteration resumes its session. answers and draft
// feedback are in the progress file, which the original instructions name.
const resumePlanPrompt = `Your previous session for this plan creation step was interrupted before it finished.
Continue where you stopped. Do not repeat research or file reads that already finished.
Read the progress file named in the original instructions for the answers to your questions and for draft review feedback.
Finish the step ` + resumeCompletionRules

// the plan continuation prompts are sent to the plan session after the user acted on its output. the
// session ended its turn on purpose, so each prompt carries what the user said (see withContinuation).
// a retry of the turn sends the same prompt again, so each one also forbids to repeat finished work.
const (
	planContinuationStart = `The user replied to the output of your plan creation session.
Continue where you stopped. Do not repeat research or file reads that already finished.
`
	planContinuationEnd = `
Continue the plan creation ` + resumeCompletionRules

	planAcceptPrompt = planContinuationStart + `
The user accepted your plan draft. Write the plan file as the original instructions describe.
If you already wrote that file, do not write a second one.
` + planContinuationEnd
)

// planAnswerPrompt is the continuation after the user answered a question of the plan session.
func planAnswerPrompt(question, answer string) string {
	return fmt.Sprintf("%s\nYou asked this question:\n%s\n\nThe user gave this answer:\n%s\n%s",
		planContinuationStart, question, answer, planContinuationEnd)
}

// planRevisePrompt is the continuation after the user asked for changes to the plan draft. the
// feedback is free text or a diff of the draft that the user edited.
func planRevisePrompt(feedback string) string {
	return fmt.Sprintf("%s\nThe user asked for a revision of your plan draft with this feedback:\n%s\n\n"+
		"Revise the plan and present the new draft as the original instructions describe.\n%s",
		planContinuationStart, feedback, planContinuationEnd)
}

// resumeDesignPrompt is sent when a design creation iteration resumes its session.
const resumeDesignPrompt = `Your previous session for this design creation step was interrupted before it finished.
Continue where you stopped. Do not repeat research or file reads that already finished.
Read the progress file named in the original instructions for the answers to your questions and for draft review feedback.
Finish the step ` + resumeCompletionRules

// the design continuation carries to the design session what it has not applied yet: the answer to
// its question, the pending revision, or both. a restart sends it too, so it fits a session that
// ended its turn and a session that was stopped.
const (
	designContinuationStart = `Your design creation session goes on.
Continue where you stopped. Do not repeat research or file reads that already finished.
The progress file named in the original instructions also records each answer and draft review.
`
	designContinuationEnd = `
Continue the design creation ` + resumeCompletionRules
)

// designAnswer is the part of a design continuation that carries the answer to a question.
func designAnswer(question, answer string) string {
	return fmt.Sprintf("You asked this question:\n%s\n\nThe user gave this answer:\n%s\n", question, answer)
}

// designRevision is the part of a prompt that carries a pending revision: the feedback of the user,
// the check problems or both.
func designRevision(rev *session.PlanRevision) string {
	var b strings.Builder
	if rev.Feedback != "" {
		fmt.Fprintf(&b, "The user asked for a revision of your design draft with this feedback:\n%s\n\n", rev.Feedback)
	}
	if len(rev.Problems) > 0 {
		fmt.Fprintf(&b, "The check of your design draft found these problems:\n- %s\n\n", strings.Join(rev.Problems, "\n- "))
	}
	b.WriteString("Apply all of this and present the whole epic again as PLAN_DRAFT, as the original instructions describe.\n")
	return b.String()
}

// designContinuation builds the continuation of a design session from the answer part and the pending
// revision. it returns "" when there is neither, so a resume sends the resume prompt.
func designContinuation(answer string, pending *session.PlanRevision) string {
	parts := make([]string, 0, 2)
	if answer != "" {
		parts = append(parts, answer)
	}
	if pending != nil {
		parts = append(parts, designRevision(pending))
	}
	if len(parts) == 0 {
		return ""
	}
	return designContinuationStart + "\n" + strings.Join(parts, "\n") + designContinuationEnd
}

// designRevisionBlock is appended to the full design prompt for a session that cannot continue: it
// has not seen the draft, so the block holds the draft too.
func designRevisionBlock(rev *session.PlanRevision) string {
	return fmt.Sprintf("\n\n---\nPENDING REVISION:\nAn earlier session presented a design draft that is not final.\n%s\n"+
		"--- previous draft start ---\n%s\n--- previous draft end ---", designRevision(rev), rev.Draft)
}

// resumeCodexReviewPrompt is sent when the external codex review step resumes its session.
const resumeCodexReviewPrompt = `Your previous session for this external review was interrupted before it finished.
Continue where you stopped. Do not repeat research or file reads that already finished.
Report the findings in the format of the original instructions.
Finish the review ` + resumeCompletionRules

// resumeEvalPrompt is sent when the evaluation of external review findings resumes its session.
const resumeEvalPrompt = `Your previous session for this evaluation of external review findings was interrupted before it finished.
Continue where you stopped. Do not repeat checks, fixes or test runs that already finished.
Finish the evaluation ` + resumeCompletionRules

// resumeFinalizePrompt is sent when the finalize step resumes its session.
const resumeFinalizePrompt = `Your previous session for this finalize step was interrupted before it finished.
Continue where you stopped. Do not repeat steps that already finished: check the repository state before you run a step again.
Finish the step ` + resumeCompletionRules

// step keys of the session record for the phases other than the review phase, which keeps its keys
// in review.go. a key names one place where a phase runs a session round.
const (
	stepPlanIteration    = "iteration"          // one plan creation iteration
	stepDesignIteration  = "design-iteration"   // one design creation iteration
	stepCodexReview      = "codex-review"       // the external codex review call
	stepClaudeEval       = "claude-eval"        // claude evaluates the findings of codex
	stepClaudeEvalCustom = "claude-eval-custom" // claude evaluates the findings of a custom script
	stepFinalize         = "finalize"           // the finalize step
)

// evalStep returns the step key of the evaluation that follows the external tool. each tool has its
// own key, so a session whose input came from one tool is never resumed after the tool changed.
func evalStep(tool string) string {
	if tool == externalToolCustom {
		return stepClaudeEvalCustom
	}
	return stepClaudeEval
}

// errSessionLost reports that a resume-only round could not continue its session: the CLI refused the
// resume, HEAD moved during a rate-limit wait, or no session id is known. the round started no new
// session, so the phase must produce the input of the step again.
var errSessionLost = errors.New("previous session cannot be resumed")

// missingSessionMarkers are lowercase substrings of Result.DiagnosticText that mean the resumed
// session does not exist: claude prints "No conversation found with session ID ...", codex prints
// "no rollout found for thread id ..." on stderr (the codex executor reports only that CLI error line).
var missingSessionMarkers = []string{"no conversation found", "no rollout found for thread id"}

// roundStore tells a sessionRound how to keep its session record. a nil *roundStore means no
// persistence: the round then keeps the session id in memory only.
type roundStore struct {
	store    SessionStore
	step     string // step key of the record, for example "first-pass"
	executor string // executor kind, "claude" or "codex"
	command  string // command identity, see session.CommandName
	planFile string // plan file path, stored for diagnosis and never matched
	baseRef  string // review base of the diff: a session that read another range must not resume

	// baseCommit returns the merge base of baseRef and HEAD ("" when unknown), the commit where the
	// review range starts. the ref name alone is not enough: a ref that moved gives another range.
	baseCommit func() string

	// fingerprint returns the plan hash and the current branch. it returns an error when either one
	// cannot be read: Record.Mismatch treats two empty values as a match, so an unreadable value must
	// never reach the record or a comparison.
	fingerprint func() (planHash, branch string, err error)
}

// base returns the merge base of the review range, "" when it is unknown or not wired.
func (rs *roundStore) base() string {
	if rs.baseCommit == nil {
		return ""
	}
	return rs.baseCommit()
}

// holdsStep reports whether the stored record belongs to this step. it only reads, so a record of
// another step stays on disk for the round of that step. no record, an unreadable record or an
// unusable one gives false (the store deletes an unusable file itself).
func (rs *roundStore) holdsStep() bool {
	rec, ok, err := rs.store.Read()
	return err == nil && ok && rec.Step == rs.step
}

// storeOption changes an optional part of the record identity that newRoundStore builds.
type storeOption func(*storeSettings)

// storeSettings holds the values the store options set. the zero value keeps the defaults.
type storeSettings struct {
	codex         bool   // keep the codex executor and command in place of the phase executor
	planHash      string // hash of the plan description, set in place of the plan file hash
	noBaseRef     bool   // keep no base ref and no base commit
	originBaseRef bool   // keep origin/<baseRef> in place of a non-empty base ref
	taskIdentity  bool   // the identity of a task step, see withTaskIdentity
}

// withCodexExecutor records the codex executor and the configured codex command in place of the phase
// executor: the external codex review runs codex even when the phase executor is claude.
func withCodexExecutor() storeOption {
	return func(s *storeSettings) { s.codex = true }
}

// withDescriptionHash makes the plan hash the hash of the plan description instead of a plan file.
// plan creation uses it, because it has no plan file yet.
func withDescriptionHash(description string) storeOption {
	return func(s *storeSettings) { s.planHash = textHash([]byte(description)) }
}

// withoutBaseRef keeps no base ref and no base commit, for a step that has no review range. without
// it a repo that lacks the default base ref would never match ("base commit unknown").
func withoutBaseRef() storeOption {
	return func(s *storeSettings) { s.noBaseRef = true }
}

// withOriginBaseRef records origin/<baseRef> and the merge base of that ref. finalize uses it,
// because its prompt rebases onto origin/{{DEFAULT_BRANCH}}, so a changed target never resumes the
// old work. it does nothing when there is no base ref.
func withOriginBaseRef() storeOption {
	return func(s *storeSettings) { s.originBaseRef = true }
}

// withTaskIdentity gives the store the identity of a task step. a task session ticks the checkboxes of
// the plan itself, so its plan hash ignores the tick state (see taskPlanHash): a raw hash taken when
// the session started would never match again after the first tick. a task session also reads no
// review range, so the record keeps no base ref and no base commit. a VCS wrapper without merge-base
// would otherwise make every restart read "base commit unknown" and never resume.
func withTaskIdentity() storeOption {
	return func(s *storeSettings) { s.taskIdentity = true }
}

// newRoundStore builds the roundStore of one phase step. it returns nil, which keeps persistence
// off, when the shared deps, the session store or the branch reader is missing. the deps are late
// bound, so a phase calls this each time it creates a round, after the runner setters ran.
// the plan hash is read from the plan file at the path the locator reports (an empty path gives an
// empty hash, a locator that is nil means no plan), and the branch comes from the branch reader.
// both are read on every fingerprint call, so a change between two sessions is seen.
// without options it builds the identity of a review step: raw plan bytes and the review base.
// opts change the executor identity, the plan hash source and the base ref (see the store options).
func newRoundStore(cfg Config, deps *Deps, locator Locator, step string, opts ...storeOption) *roundStore {
	if deps == nil || deps.Sessions == nil || deps.Branch == nil {
		return nil
	}
	var set storeSettings
	for _, opt := range opts {
		opt(&set)
	}
	planPath := func() string {
		if locator == nil {
			return ""
		}
		return locator.Path()
	}
	branches := deps.Branch
	execName := cfg.executorName()
	if set.codex {
		execName = "codex"
	}
	command := ""
	if cfg.AppConfig != nil {
		command = cfg.AppConfig.ClaudeCommand
		if execName == "codex" {
			command = cfg.AppConfig.CodexCommand
		}
	}
	hashPlan, baseRef := planFileHash, cfg.BaseRef
	switch {
	case set.taskIdentity:
		hashPlan, baseRef = taskPlanHash, ""
	case set.noBaseRef:
		baseRef = ""
	case set.originBaseRef && baseRef != "":
		// a detected default branch can already be origin/<name> (no local branch of that name)
		baseRef = "origin/" + strings.TrimPrefix(baseRef, "origin/")
	}
	return &roundStore{
		store: deps.Sessions, step: step, executor: execName,
		command: session.CommandName(command, execName), planFile: planPath(), baseRef: baseRef,
		baseCommit: func() string {
			if baseRef == "" {
				return ""
			}
			// an unreadable merge base (a VCS wrapper without merge-base, a missing ref) gives "",
			// which never matches a record that holds a value, so such a record is not resumed
			base, err := branches.MergeBase(baseRef)
			if err != nil {
				return ""
			}
			return base
		},
		fingerprint: func() (string, string, error) {
			hash := set.planHash
			if hash == "" {
				var err error
				if hash, err = hashPlan(planPath()); err != nil {
					return "", "", err
				}
			}
			branch, err := branches.CurrentBranch()
			if err != nil {
				return "", "", fmt.Errorf("read branch: %w", err)
			}
			return hash, branch, nil
		},
	}
}

// planFileHash returns the textHash of the plan file content. an empty path gives an empty hash,
// because a run without a plan file has nothing to hash. a configured path that cannot be read is
// an error, so that an unreadable plan never looks like "no plan".
func planFileHash(path string) (string, error) {
	return hashPlanContent(path, nil)
}

// taskPlanHash is planFileHash with the checkbox state ignored: every [x] reads as [ ] before the
// hash is taken (plan.NormalizeCheckboxes). any other change of the plan text changes the hash. the
// task step uses it for the session record and for the in-memory guard of a retry, so both checks
// read the plan the same way.
func taskPlanHash(path string) (string, error) {
	return hashPlanContent(path, plan.NormalizeCheckboxes)
}

// hashPlanContent hashes the plan file after transform, when there is one.
func hashPlanContent(path string, transform func([]byte) []byte) (string, error) {
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // plan path comes from the user's own selection
	if err != nil {
		return "", fmt.Errorf("read plan file: %w", err)
	}
	if transform != nil {
		data = transform(data)
	}
	return textHash(data), nil
}

// textHash returns "sha256:<hex>" of data, the form of every plan hash in a session record.
func textHash(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// roundOption changes an optional part of a sessionRound.
type roundOption func(*sessionRound)

// withLogName makes the log lines of the round use name in place of the phase name, also where a
// reason says "plan". design creation uses it, because its record keeps the plan phase. the record
// does not hold the name, so a record written without it still matches.
func withLogName(name string) roundOption {
	return func(r *sessionRound) { r.logName = name }
}

// withRoundStore makes the round keep its session record in rs. nil keeps persistence off.
func withRoundStore(rs *roundStore) roundOption {
	return func(r *sessionRound) { r.rs = rs }
}

// withResumeOnly makes the round only continue the session it restored from the record. it never
// starts a new session, because its phase cannot build the full prompt again: the input of the step
// came from an earlier step whose output the restart lost. a refused resume, a HEAD that moved during
// a rate-limit wait and a missing session id each delete the record and return errSessionLost.
// the phase calls Pending first, so the round holds a session when Run is called.
func withResumeOnly() roundOption {
	return func(r *sessionRound) { r.resumeOnly = true }
}

// withContinuation makes a resume send prompt in place of the resume prompt of the phase. a phase
// uses it when the session ended its turn and the user replied: the session was not interrupted, so a
// match of the record logs "continuing", and the reply starts a new turn with its own timeout
// allowance. a new session never gets the prompt, because it holds no earlier turn: it receives the
// full prompt, and its retries send the resume prompt. an empty prompt changes nothing.
func withContinuation(prompt string) roundOption {
	return func(r *sessionRound) { r.continuation = prompt }
}

// sessionRound owns the session of one phase step (one round of work done by one session at a
// time). the first Run starts a session with the full prompt, later Runs resume it with the
// phase's resume prompt (or the continuation prompt, see withContinuation), so a retry does not
// repeat the research. the session id lives in memory.
// with a roundStore the round also keeps it in the session record, so a restarted ralphex can
// resume the session (see restore). the progress log never holds an id.
type sessionRound struct {
	parent         context.Context
	exec           Executor
	sess           SessionExecutor // nil when the executor cannot resume
	sessionTimeout time.Duration
	resumePrompt   string // sent instead of the full prompt when a session is resumed
	continuation   string // sent instead of resumePrompt, empty once the round starts a new session
	logger         Logger // nil logs nothing
	phaseName      status.Phase
	logName        string // word for the step in log lines, empty to use phaseName (see withLogName)

	// rs holds the session record settings, nil when the round does not persist.
	// the round persists only when it also has a resumable executor and a HEAD reader (see persistent)
	rs       *roundStore
	restored bool // the record was read, which happens once per round

	// resumeOnly is set by withResumeOnly: the round never starts a new session
	resumeOnly bool

	// head reads the current HEAD ("" when unknown); nil disables the commit check below
	head func() string

	id       string // session id, empty when no session is known
	timedOut bool   // the current session already timed out once
	// keepTimedOut is set by the phase when the continuation holds no new reply: the restored session
	// then keeps the timeout flag of its record
	keepTimedOut bool

	// HEAD when the current session started ("" when unknown). the phase sets it when it creates the
	// round, and a replacement session started after a moved HEAD updates it, so the phase judges
	// "did this round commit" against the session it actually ran, not the one it replaced.
	// it is also the head of the session record.
	startHead string

	// HEAD recorded when a Run ended on a rate limit. the policy then waits and calls Run again inside
	// one iteration, where the phase cannot see a commit made during the wait.
	limitHead    string
	limitHeadSet bool

	// plan hash and branch read when the current session started (fpSet false when unknown or unreadable).
	// the record of a session keeps these for the session's whole life: a resume or a timeout flag
	// rewrite must not pair the old session id with a plan or branch that changed after it began.
	fpHash, fpBranch, fpBase string
	fpSet                    bool
}

// newSessionRound creates the helper for one phase step. parent is the phase context,
// sessionTimeout is the configured per-session timeout (0 = none), resumePrompt is the short
// prompt a resumed session receives, and log and phaseName name the phase in progress lines
// (see withLogName for another name).
// an executor that is not a SessionExecutor, or whose CanResume is false, gets the current
// behavior: every Run is a plain exec.Run with the full prompt, and nothing is persisted.
func newSessionRound(parent context.Context, exec Executor, sessionTimeout time.Duration, resumePrompt string,
	log Logger, phaseName status.Phase, opts ...roundOption) *sessionRound {
	r := &sessionRound{
		parent: parent, exec: exec, sessionTimeout: sessionTimeout, resumePrompt: resumePrompt,
		logger: log, phaseName: phaseName,
	}
	if se, ok := exec.(SessionExecutor); ok && se.CanResume() {
		r.sess = se
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Run has the signature of Executor.Run, so it can be handed to Policy.Run in place of exec.Run.
func (r *sessionRound) Run(ctx context.Context, prompt string) executor.Result {
	if r.sess == nil {
		if r.resumeOnly {
			// an executor that cannot resume has no session to continue
			return executor.Result{Error: errSessionLost}
		}
		return r.exec.Run(ctx, prompt)
	}
	r.restore()
	result := r.run(ctx, prompt)
	r.noteLimit(result)
	return result
}

func (r *sessionRound) run(ctx context.Context, prompt string) executor.Result {
	if r.id == "" && r.resumeOnly {
		r.limitHeadSet = false
		r.clearRecord()
		r.logNotResumed("session id unknown")
		return executor.Result{Error: errSessionLost}
	}
	if r.id == "" {
		// no session to resume (the first attempt kept no id, e.g. codex printed none). after a rate
		// limit the new session starts at the current HEAD whether or not it moved since the limit was
		// recorded: the first attempt may have committed before it hit the limit, so the HEAD the phase
		// stored when the round began can already be stale. unknown stays unknown.
		if r.limitHeadSet && r.head != nil {
			r.limitHeadSet = false
			r.startHead = r.head()
		}
		return r.runNew(ctx, prompt)
	}
	if r.headMoved() {
		// a commit landed while the policy waited out a rate limit. the old session judged the old
		// commit, so a new session with the full prompt reviews the current diff.
		// the old record goes now: a replacement that fails before it reports an id (codex prints
		// none) would leave it on disk, and a restart that reads the original HEAD could resume it.
		r.id = ""
		r.timedOut = false
		r.clearRecord()
		if r.resumeOnly {
			// the session judged the old commit, and a new one would need the full prompt
			r.logNotResumed("HEAD changed")
			return executor.Result{Error: errSessionLost}
		}
		return r.runNew(ctx, prompt)
	}

	resumePrompt := r.resumePrompt
	if r.continuation != "" {
		resumePrompt = r.continuation
	}
	result := r.sess.RunSession(ctx, resumePrompt, executor.SessionSpec{ID: r.id, Resume: true, OnStart: r.onStart(false)})
	if r.shouldFallBack(ctx, result) {
		// the CLI refused the resume, so the record of the refused session must go before the new one
		// is written: a codex fallback that reports no banner id never calls OnStart, and the refused
		// id would stay on disk. the same line covers a restart resume and an in-process resume.
		r.clearRecord()
		if r.resumeOnly {
			r.id = ""
			r.timedOut = false
			r.logf("previous %s session no longer exists", r.name())
			return executor.Result{Error: errSessionLost}
		}
		r.logf("previous %s session no longer exists, starting a new session", r.name())
		fbCtx, cancel := r.fallbackContext(ctx)
		defer cancel()
		if r.head != nil {
			// HEAD may have moved while the resume failed. the fallback session starts at the
			// current HEAD, so the phase must judge its commits against that one.
			r.startHead = r.head()
		}
		fb := r.runNew(fbCtx, prompt)
		// tell the retry policy that this result ran under its own timeout, not the one it set up.
		// only the fallback's own deadline is a timeout: a break or an abort cancels it instead
		fb.Fallback = true
		fb.FallbackTimedOut = errors.Is(fbCtx.Err(), context.DeadlineExceeded) && r.parent.Err() == nil
		return fb
	}
	if result.SessionID != "" {
		r.id = result.SessionID
	}
	return result
}

// noteLimit records HEAD when a Run ended on a rate limit, after the failed attempt and before the
// policy waits, so commits the session made itself are not counted as a change.
func (r *sessionRound) noteLimit(result executor.Result) {
	r.limitHeadSet = false
	if r.head == nil {
		return
	}
	if _, ok := errors.AsType[*executor.LimitPatternError](result.Error); ok {
		r.limitHead = r.head()
		r.limitHeadSet = true
	}
}

// headMoved reports whether HEAD differs from the value recorded at the last rate limit. an unreadable
// HEAD on either side counts as moved, because an unchanged HEAD cannot be proven.
func (r *sessionRound) headMoved() bool {
	if !r.limitHeadSet || r.head == nil {
		return false
	}
	r.limitHeadSet = false
	current := r.head()
	moved := r.limitHead == "" || current == "" || current != r.limitHead
	if moved {
		// the replacement session starts at the current HEAD (unknown stays unknown)
		r.startHead = current
	}
	return moved
}

// noteTimedOut records that the last Run ended in a timeout. the first timeout keeps the
// session so the next Run resumes it. a second timeout in the same session drops it, so the
// next Run starts a new session with the full prompt.
func (r *sessionRound) noteTimedOut() {
	if r.sess == nil || r.id == "" {
		return
	}
	if r.timedOut {
		r.id = ""
		r.timedOut = false
		r.clearRecord()
		return
	}
	r.timedOut = true
	// keep the flag in the record: a restart then resumes this session once, not once more per restart
	if rec, ok := r.recordTemplate(false); ok {
		saveRecord(r.rs.store, r.logger, r.name(), rec, r.id)
	}
}

// runNew starts a new session with the full prompt and remembers its id.
func (r *sessionRound) runNew(ctx context.Context, prompt string) executor.Result {
	// the flag is reset before the record template is built, so a replacement session writes
	// timed_out=false and gets its own timeout allowance
	r.timedOut = false
	r.continuation = ""
	id := r.sess.NewSessionID()
	result := r.sess.RunSession(ctx, prompt, executor.SessionSpec{ID: id, OnStart: r.onStart(true)})
	r.id = id
	if result.SessionID != "" {
		r.id = result.SessionID
	}
	return result
}

// shouldFallBack reports whether a resume attempt failed because the session does not exist.
// only a plain error counts: pattern errors, a canceled phase context and an attempt that was
// canceled or timed out (ctx is the attempt's own context) never fall back, and empty output is not
// evidence of a missing session. an attempt that expired while the CLI printed the message may have
// failed for that reason, so the policy handles it as a timeout and the next call resumes again.
func (r *sessionRound) shouldFallBack(ctx context.Context, result executor.Result) bool {
	if result.Error == nil || r.parent.Err() != nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(result.Error, context.Canceled) || errors.Is(result.Error, context.DeadlineExceeded) {
		return false
	}
	if _, ok := errors.AsType[*executor.PatternMatchError](result.Error); ok {
		return false
	}
	if _, ok := errors.AsType[*executor.LimitPatternError](result.Error); ok {
		return false
	}
	if _, ok := errors.AsType[*executor.RetryPatternError](result.Error); ok {
		return false
	}
	// only DiagnosticText counts: the executors fill it with CLI-produced error text alone. Output and
	// RecentText hold the model's own words, and the codex Error carries a raw stderr tail that echoes
	// model text, so all of them can quote a marker when ralphex reviews its own source.
	text := strings.ToLower(result.DiagnosticText)
	for _, marker := range missingSessionMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// fallbackContext returns the context for the fallback session. it derives from the phase
// context, so a user abort still cancels it, and carries a new full session timeout instead of
// what is left of the failed resume. callCtx is the context of the Run call that started the
// fallback: a cancel of callCtx (a Ctrl+\ break cancels the iteration context, not the phase
// context) also stops the fallback. an expired callCtx does not: that is the deadline of the
// earlier session, which the fresh fallback timeout deliberately replaces. the returned cancel
// function releases both the timer and the watcher of callCtx.
func (r *sessionRound) fallbackContext(callCtx context.Context) (context.Context, context.CancelFunc) {
	var fbCtx context.Context
	var cancel context.CancelFunc
	if r.sessionTimeout <= 0 {
		fbCtx, cancel = context.WithCancel(r.parent)
	} else {
		fbCtx, cancel = context.WithTimeout(r.parent, r.sessionTimeout)
	}
	stop := context.AfterFunc(callCtx, func() {
		if errors.Is(callCtx.Err(), context.Canceled) {
			cancel()
		}
	})
	return fbCtx, func() {
		stop()
		cancel()
	}
}

// Done tells the round that its step finished: the record is deleted and the round forgets its
// session, so the next Run starts a new session. only the phase knows that a result is a signal
// it acts on, so the phase calls this, never the round itself. it does nothing when the round
// does not persist. a failed delete only warns.
func (r *sessionRound) Done() {
	if !r.persistent() {
		return
	}
	r.id = ""
	r.timedOut = false
	r.clearRecord()
}

// persistent reports whether the round keeps a session record: it needs a record store, an
// executor that can resume, and a HEAD reader (without HEAD no record could ever match).
func (r *sessionRound) persistent() bool {
	return r.rs != nil && r.sess != nil && r.head != nil
}

// Pending reports whether an earlier run left an unfinished session of this step that the round can
// resume. it looks at the record first and leaves a record of another step alone, so a phase can ask
// about a later step before it runs an earlier one without deleting the record of the earlier step.
// a record of this step goes through restore: a match makes the round hold its session, a mismatch
// deletes the record. a round that does not persist has nothing pending.
func (r *sessionRound) Pending() bool {
	if !r.persistent() {
		return false
	}
	if !r.restored && !r.rs.holdsStep() {
		return false
	}
	r.restore()
	return r.id != ""
}

// restore runs once, before the first session of the round: it reads the record that an earlier
// run left and, when the record matches the current state, adopts its session so the existing resume
// branch continues it. a record that does not match is deleted and the round starts a new session.
// the progress log gets one line for each outcome and never an id.
func (r *sessionRound) restore() {
	if r.restored || !r.persistent() {
		return
	}
	r.restored = true
	if r.startHead == "" {
		r.startHead = r.head()
	}

	rec, ok, err := r.rs.store.Read()
	switch {
	case errors.Is(err, session.ErrDiscarded):
		r.logNotResumed("unusable record")
		return
	case err != nil:
		r.logNotResumed("unreadable record")
		return
	case !ok:
		return
	}

	reason := "plan or branch unreadable"
	planHash, branch, fpErr := r.rs.fingerprint()
	baseCommit := r.rs.base()
	if fpErr == nil {
		reason = rec.Mismatch(session.State{
			Phase: r.phaseName, Step: r.rs.step, Executor: r.rs.executor, Command: r.rs.command,
			PlanHash: planHash, Branch: branch, BaseRef: r.rs.baseRef, BaseCommit: baseCommit, Head: r.startHead,
		})
	}
	if reason == "" {
		// HEAD was read before the record, the plan and the base, so a commit made during those reads
		// would leave a stale startHead that still matches. read it again, last, and keep the newer value.
		if now := r.head(); now != r.startHead {
			r.startHead = now
			reason = "HEAD changed"
		}
	}
	if reason != "" {
		r.clearRecord()
		// "plan changed" and "plan or branch unreadable" name the thing that this round works on
		r.logNotResumed(strings.Replace(reason, "plan", r.subject(), 1))
		return
	}

	r.id = rec.SessionID
	if r.continuation != "" {
		// a new reply starts a new turn, so the timeout of an earlier turn does not count (see keepTimedOut)
		r.logf("continuing the %s session", r.name())
		r.timedOut = r.keepTimedOut && rec.TimedOut
	} else {
		r.logf("resuming the interrupted %s session of the previous run", r.name())
		r.timedOut = rec.TimedOut
	}
	// the record matched, so these values are also the ones the session started with
	r.fpHash, r.fpBranch, r.fpBase, r.fpSet = planHash, branch, baseCommit, true
}

// onStart returns the start report for the next RunSession call, nil when the round does not
// persist. newSession is true when the call starts a new session (see recordTemplate).
// the record template is built here, on the caller goroutine, because the codex executor
// calls the report from its stderr reader goroutine, where the callback must not read round fields.
func (r *sessionRound) onStart(newSession bool) func(id string) {
	rec, ok := r.recordTemplate(newSession)
	if !ok {
		return nil
	}
	store, log, name := r.rs.store, r.logger, r.name()
	return func(id string) { saveRecord(store, log, name, rec, id) }
}

// recordTemplate builds the record of the current session without its id. a new session reads the
// plan hash and the branch again, because a limit retry or a fallback can start after the plan or
// the branch changed, and a stale value would let a later restart match the wrong state. when
// either cannot be read the old record is deleted and no template is returned, so that session runs
// without persistence. a resume or a timeout flag rewrite (newSession false) reuses the values the
// session started with: they describe the state its research was based on, so a later restart
// must not match a plan or branch that changed during the session. it writes nothing when the
// session has no such values.
func (r *sessionRound) recordTemplate(newSession bool) (session.Record, bool) {
	if !r.persistent() {
		return session.Record{}, false
	}
	if newSession {
		planHash, branch, err := r.rs.fingerprint()
		if err != nil {
			r.fpSet = false
			r.clearRecord()
			r.logf("warning: %s session not saved: %s or branch unreadable", r.name(), r.subject())
			return session.Record{}, false
		}
		r.fpHash, r.fpBranch, r.fpBase, r.fpSet = planHash, branch, r.rs.base(), true
	}
	if !r.fpSet {
		return session.Record{}, false
	}
	return session.Record{
		Phase: r.phaseName, Step: r.rs.step, Executor: r.rs.executor, Command: r.rs.command,
		Started: time.Now(), PlanFile: r.rs.planFile, PlanHash: r.fpHash, Branch: r.fpBranch,
		BaseRef: r.rs.baseRef, BaseCommit: r.fpBase, Head: r.startHead, TimedOut: r.timedOut,
	}, true
}

// clearRecord deletes the record. persistence is best effort, so a failure only warns.
func (r *sessionRound) clearRecord() {
	if !r.persistent() {
		return
	}
	if err := r.rs.store.Clear(); err != nil {
		r.logf("warning: could not delete the %s session record: %v", r.name(), err)
	}
}

// saveRecord writes rec for the session id. a failure only warns and never carries the id.
// name is the word for the step in that warning.
func saveRecord(store SessionStore, log Logger, name string, rec session.Record, id string) {
	rec.SessionID = id
	if err := store.Write(rec); err != nil && log != nil {
		log.Print("warning: could not save the %s session record: %v", name, err)
	}
}

// name is the word for the step in log lines.
func (r *sessionRound) name() string {
	if r.logName != "" {
		return r.logName
	}
	return string(r.phaseName)
}

// subject is the word for what the sessions of the round work on: the plan, unless the round has its
// own log name.
func (r *sessionRound) subject() string {
	if r.logName != "" {
		return r.logName
	}
	return "plan"
}

func (r *sessionRound) logNotResumed(reason string) {
	r.logf("previous %s session not resumed: %s", r.name(), reason)
}

func (r *sessionRound) logf(format string, args ...any) {
	if r.logger != nil {
		r.logger.Print(format, args...)
	}
}

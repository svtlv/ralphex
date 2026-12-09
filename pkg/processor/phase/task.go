package phase

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/svtlv/ralphex/pkg/plan"
	"github.com/svtlv/ralphex/pkg/status"
)

// resumeTaskPrompt is sent instead of the full task prompt when an interrupted task resumes its
// session. it must not demand a signal on its own: the task prompt sends a completion signal only
// when no unchecked box is left, so completion rules stay with the original instructions that the
// resumed session already holds.
const resumeTaskPrompt = `Your previous session for this task was interrupted before it finished.
Continue the same task where you stopped. The plan file may already show boxes you ticked, so read it again.
Do not repeat work that is already finished.
Uncommitted edits from before the interruption may be gone, so check git status and the files before you rely on earlier work.
Finish the task by following the completion rules of the original instructions exactly:
tick a box only when its work is done, commit as instructed, and emit a signal only where those instructions require one.`

// TaskPhase executes plan tasks until completion.
type TaskPhase struct {
	cfg            Config
	log            TaskLogger
	exec           Executor
	policy         Policy
	prompts        TaskPrompts
	locator        Locator
	deps           *Deps
	breaks         *BreakController
	git            *GitState
	iterationDelay time.Duration
	retryCount     int
}

// TaskPhaseOpts contains dependencies for TaskPhase.
type TaskPhaseOpts struct {
	Cfg            Config
	Log            TaskLogger
	Exec           Executor
	Policy         Policy
	Prompts        TaskPrompts
	Locator        Locator
	Deps           *Deps
	Breaks         *BreakController
	Git            *GitState
	IterationDelay time.Duration
	RetryCount     int
}

// NewTaskPhase creates a task phase engine.
func NewTaskPhase(opts TaskPhaseOpts) *TaskPhase {
	breaks := opts.Breaks
	if breaks == nil {
		breaks = NewBreakController(opts.Deps)
	}
	return &TaskPhase{
		cfg: opts.Cfg, log: opts.Log, exec: opts.Exec, policy: opts.Policy,
		prompts: opts.Prompts, locator: opts.Locator, deps: opts.Deps, breaks: breaks, git: opts.Git,
		iterationDelay: opts.IterationDelay, retryCount: opts.RetryCount,
	}
}

// taskGuard is the state a task round was created for. a kept round runs again only while the plan
// and the branch still read the same, so an in-process retry follows the same rules as the restart
// match of the session record (plan hash, branch and HEAD).
type taskGuard struct {
	position int    // 1-indexed task position, 0 when the round has no known task
	planHash string // taskPlanHash: the checkbox state does not count
	branch   string // empty when no branch reader is wired
}

// taskStep returns the step key of the session record of a task.
func taskStep(position int) string {
	return fmt.Sprintf("task-%d", position)
}

// Run executes one plan task per iteration until all task checkboxes are complete.
// A plan with no unchecked task (or an already archived plan) starts no session: a restarted run
// must not pay for a task session when the previous run finished every task. An unparseable plan
// still counts as open (see HasUncompletedTasks), so the loop runs.
// Each iteration runs through a sessionRound: a task starts a new session, and only the same task that
// was interrupted resumes its own session. interrupts that keep the session record are a Ctrl+\ pause,
// a user abort, a canceled context, an executor or pattern error, a timeout, an interrupted sleep, a
// FAILED signal that is retried, and an exhausted iteration budget. the record is deleted (Done) at a normal
// iteration end, a completion signal, a FAILED signal after the retries, and a round that is dropped
// because the task position, the plan, the branch or HEAD changed. every Done is followed by dropping
// the round, because Done does nothing for a round that does not persist, which would keep its
// in-memory session id and resume a finished session.
func (p *TaskPhase) Run(ctx context.Context) error {
	if !p.HasUncompletedTasks() {
		p.log.Print("all tasks already completed, skipping task execution")
		return nil
	}
	return p.runIterations(ctx)
}

// runIterations runs the task iterations of Run once the plan has an unchecked task.
func (p *TaskPhase) runIterations(ctx context.Context) error {
	prompt := p.prompts.TaskPrompt()
	retryCount := 0
	execName := p.cfg.executorName()

	var round *sessionRound
	var guard taskGuard

	for i := 1; i <= p.cfg.MaxIterations; i++ {
		select {
		case <-ctx.Done():
			return fmt.Errorf("task phase: %w", ctx.Err())
		default:
		}

		position := p.NextPlanTaskPosition()
		taskNum := i
		if position > 0 {
			taskNum = position
		}
		p.log.PrintSection(status.NewTaskIterationSection(taskNum))

		// a kept round (FAILED retry, timeout retry, next iteration) resumes only the task it started for,
		// and only while the plan, the branch and HEAD read the same. otherwise its session is finished.
		if round != nil && !p.roundStillValid(round, guard, position) {
			round.Done()
			round = nil
		}
		if round == nil {
			round, guard = p.newRound(ctx, position)
		}

		loopCtx, loopCancel := p.breaks.context(ctx)

		execResult := p.policy.Run(loopCtx, round.Run, prompt, execName)
		result := execResult.Result

		manualBreak := p.breaks.isBreak(loopCtx, ctx)
		loopCancel()

		if manualBreak {
			p.log.Print("session interrupted by break signal")
			// the round is dropped without Done: the record stays, and the round of the next iteration
			// restores it with the full match, so a pause with an unchanged plan resumes the session and a
			// pause with an edited plan starts a new one
			round = nil
			p.breaks.drain()
			if p.deps.PauseHandler == nil || !p.deps.PauseHandler(ctx) {
				return ErrUserAborted
			}
			p.breaks.drain()
			i--
			retryCount = 0
			continue
		}

		if err := wrapExecutorError(p.policy, result.Error, execName); err != nil {
			return err
		}

		// a wrapper can exit 0 with an empty result after a SIGTERM, so a canceled phase context is not an
		// ended round: Done would delete the record that the restart needs
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("task phase: %w", err)
		}

		if execResult.TimedOut {
			// a rate-limit wait retry can replace the session inside the policy call after HEAD moved, so
			// compare against the HEAD the final session started at, not the one the round began with
			round = p.afterTimeout(round, round.startHead)
			p.log.Print("%s session timed out, retrying task iteration after %s...", execName, retryBackoff)
			if err := p.policy.Sleep(ctx, retryBackoff); err != nil {
				return fmt.Errorf("interrupted: %w", err)
			}
			continue
		}

		if result.Signal == SignalCompleted {
			round.Done()
			round = nil
			if p.HasUncompletedTasks() {
				p.log.Print("warning: completion signal received but plan still has [ ] items, continuing...")
				continue
			}
			p.log.PrintRaw("\nall tasks completed, starting code review...\n")
			return nil
		}

		if result.Signal == SignalFailed {
			if retryCount < p.retryCount {
				p.log.Print("task failed, retrying...")
				retryCount++
				if err := p.policy.Sleep(ctx, p.iterationDelay); err != nil {
					return fmt.Errorf("interrupted: %w", err)
				}
				continue
			}
			round.Done()
			return errors.New("task execution failed after retry (FAILED signal received)")
		}

		retryCount = 0
		round.Done()
		round = nil
		if err := p.policy.Sleep(ctx, p.iterationDelay); err != nil {
			return fmt.Errorf("interrupted: %w", err)
		}
	}

	// a round kept by the last iteration (timeout or FAILED retry) keeps its record on purpose: the task is
	// not finished, and a restart with a new iteration budget can resume it
	return fmt.Errorf("max iterations (%d) reached without completion", p.cfg.MaxIterations)
}

// newRound creates the session helper of the task at position. the round persists its session only for
// a known task (position above 0) whose plan hash and branch can be read, and only when the runner wired
// a session store and a branch reader. the store option is built here, not in the constructor, because
// the deps are late bound. the returned guard describes the state the round was created for.
func (p *TaskPhase) newRound(ctx context.Context, position int) (*sessionRound, taskGuard) {
	var opts []roundOption
	var guard taskGuard
	if position > 0 {
		if g, ok := p.readGuard(position); ok {
			guard = g
			opts = append(opts, withRoundStore(newRoundStore(p.cfg, p.deps, p.locator, taskStep(position), withTaskIdentity())))
		}
	}
	round := newSessionRound(ctx, p.exec, p.sessionTimeout(), resumeTaskPrompt, p.log, status.PhaseTask, opts...)
	if p.git.hasGit() {
		round.head = p.headHash
	}
	round.startHead = p.headHash()
	return round, guard
}

// readGuard reads the plan hash and the branch for the task at position. ok is false when either cannot
// be read, because two empty values would otherwise look like an unchanged state.
func (p *TaskPhase) readGuard(position int) (taskGuard, bool) {
	planPath := ""
	if p.locator != nil {
		planPath = p.locator.Path()
	}
	hash, err := taskPlanHash(planPath)
	if err != nil {
		return taskGuard{}, false
	}
	branch := ""
	if p.deps != nil && p.deps.Branch != nil {
		if branch, err = p.deps.Branch.CurrentBranch(); err != nil {
			return taskGuard{}, false
		}
	}
	return taskGuard{position: position, planHash: hash, branch: branch}, true
}

// roundStillValid reports whether a kept round may run again for the task at position. an unknown task
// position, another task, a plan or branch that changed or cannot be read, and a HEAD that moved or cannot
// be read since the session started all end the round, because its session no longer describes the state.
func (p *TaskPhase) roundStillValid(round *sessionRound, guard taskGuard, position int) bool {
	if position == 0 {
		return false
	}
	// readGuard sets the position, so the comparison below also ends a round of another task
	current, ok := p.readGuard(position)
	if !ok || current != guard {
		return false
	}
	head := p.headHash()
	return head != "" && head == round.startHead
}

// afterTimeout handles the round of a timed-out iteration and returns the round the retry uses. the
// timed-out round may already have ended with a commit: HEAD moved or unknown means it cannot be proven
// unfinished, so it is dropped and the retry starts a new session. otherwise the round is kept.
func (p *TaskPhase) afterTimeout(round *sessionRound, roundHead string) *sessionRound {
	if headAfter := p.headHash(); roundHead == "" || headAfter == "" || headAfter != roundHead {
		round.Done()
		return nil
	}
	round.noteTimedOut()
	return round
}

func (p *TaskPhase) headHash() string {
	return p.git.headHash()
}

// sessionTimeout returns the configured per-session timeout, 0 when none applies.
// the task phase always runs claude or codex, so the policy's executor gating always holds.
func (p *TaskPhase) sessionTimeout() time.Duration {
	if p.cfg.AppConfig == nil {
		return 0
	}
	return p.cfg.AppConfig.SessionTimeout
}

// ValidatePlanHasTasks rejects plan files without executable task sections.
func (p *TaskPhase) ValidatePlanHasTasks() error {
	path := p.locator.Path()
	parsed, err := plan.ParsePlanFile(path)
	if err != nil {
		return fmt.Errorf("parse plan for validation: %w", err)
	}
	if len(parsed.Tasks) == 0 {
		return fmt.Errorf("plan file %q has no executable task sections (### Task N: or ### Iteration N:); add task sections or pass a different plan file", path)
	}
	return nil
}

// HasUncompletedTasks reports whether the current plan still has unchecked task checkboxes.
func (p *TaskPhase) HasUncompletedTasks() bool {
	path := p.locator.Path()
	if path == "" {
		return false
	}
	parsed, err := plan.ParsePlanFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false
		}
		p.log.Print("[WARN] failed to parse plan file for completion check: %v", err)
		return true
	}
	for _, t := range parsed.Tasks {
		if t.HasUncompletedCheckbox() {
			return true
		}
	}
	if len(parsed.Tasks) == 0 {
		has, err := plan.FileHasUncompletedCheckbox(path)
		if err != nil {
			return true
		}
		if has {
			return true
		}
	}
	return false
}

// NextPlanTaskPosition returns the 1-indexed first uncompleted task position, or zero when unavailable.
func (p *TaskPhase) NextPlanTaskPosition() int {
	parsed, err := plan.ParsePlanFile(p.locator.Path())
	if err != nil {
		p.log.Print("[WARN] failed to parse plan file for task position: %v", err)
		return 0
	}
	for i, t := range parsed.Tasks {
		if t.HasUncompletedCheckbox() {
			return i + 1
		}
	}
	return 0
}

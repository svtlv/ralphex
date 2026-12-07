package phase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
)

type externalReviewPhaseTestOpts struct {
	cfg      Config
	review   Executor
	external Executor
	custom   *executor.CustomExecutor
	log      *mockLogger
}

func externalReviewPhaseFromRunner(t *testing.T, opts externalReviewPhaseTestOpts) (*externalReviewPhase, *mockLogger) {
	t.Helper()
	if opts.cfg.AppConfig == nil {
		opts.cfg.AppConfig = testAppConfig(t)
	}
	if opts.log == nil {
		opts.log = newMockLogger("progress.txt")
	}
	if opts.review == nil {
		opts.review = newTaskPhaseMockExecutor(nil)
	}
	if opts.external == nil {
		opts.external = newTaskPhaseMockExecutor(nil)
	}
	r := newTestRunner(testRunnerOpts{cfg: opts.cfg, log: opts.log, execs: Executors{Task: opts.review, External: opts.external, Custom: opts.custom}, holder: &status.PhaseHolder{}})
	phase, ok := r.phases.external.(*externalReviewPhase)
	require.True(t, ok)
	return phase, opts.log
}

func TestExternalReviewPhaseTool(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{name: "codex enabled default", cfg: Config{CodexEnabled: true, AppConfig: testAppConfig(t)}, want: "codex"},
		{name: "disabled backward compat", cfg: Config{CodexEnabled: false, AppConfig: testAppConfig(t)}, want: "none"},
		{name: "explicit override", cfg: explicitExternalToolConfig(t, "codex", false), want: "codex"},
		{name: "configured none", cfg: configuredExternalToolConfig(t, "none"), want: "none"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{cfg: tc.cfg})

			assert.Equal(t, tc.want, phase.Tool())
		})
	}
}

func TestResolveExternalReviewTool(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{name: "nil app config and codex enabled", cfg: Config{CodexEnabled: true}, want: "codex"},
		{name: "nil app config and codex disabled", cfg: Config{}, want: "none"},
		{name: "codex enabled default", cfg: Config{CodexEnabled: true, AppConfig: testAppConfig(t)}, want: "codex"},
		{name: "disabled backward compat", cfg: Config{AppConfig: testAppConfig(t)}, want: "none"},
		{name: "explicit override", cfg: explicitExternalToolConfig(t, "codex", false), want: "codex"},
		{name: "configured none", cfg: configuredExternalToolConfig(t, "none"), want: "none"},
		{name: "configured custom", cfg: configuredExternalToolConfig(t, "custom"), want: "custom"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ResolveExternalReviewTool(tc.cfg))
		})
	}
}

func TestExternalReviewPhaseToolMatchesResolver(t *testing.T) {
	cfg := configuredExternalToolConfig(t, "custom")
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{cfg: cfg})

	assert.Equal(t, ResolveExternalReviewTool(cfg), phase.Tool())
}

func TestExternalReviewPhaseRunCodexNoFindings(t *testing.T) {
	review := newTaskPhaseMockExecutor([]executor.Result{{Output: "done", Signal: status.CodexDone}})
	external := newTaskPhaseMockExecutor([]executor.Result{{Output: "found issue"}})
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, review: review, external: external,
	})

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
	assert.True(t, outcome.Completed)
	assert.Len(t, external.RunCalls(), 1)
	assert.Len(t, review.RunCalls(), 1)
}

func TestExternalReviewPhaseRunCodexNilPhaseHolder(t *testing.T) {
	review := newTaskPhaseMockExecutor([]executor.Result{{Output: "done", Signal: status.CodexDone}})
	external := newTaskPhaseMockExecutor([]executor.Result{{Output: "found issue"}})
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, review: review, external: external,
	})
	phase.phaseHolder = nil

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
}

func TestExternalReviewPhaseRunCodexFindings(t *testing.T) {
	review := newTaskPhaseMockExecutor([]executor.Result{{Output: "fixed"}, {Output: "done", Signal: status.CodexDone}})
	external := newTaskPhaseMockExecutor([]executor.Result{{Output: "found issue"}, {Output: "clean"}})
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, review: review, external: external,
	})

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.True(t, outcome.HadFindings)
	assert.True(t, outcome.Completed)
	assert.Len(t, external.RunCalls(), 2)
	assert.Len(t, review.RunCalls(), 2)
}

// regression: the phase reset after eval left live lines codex while progress-file replay showed eval.
func TestExternalReviewPhaseSetsCodexPhaseAtIterationHeader(t *testing.T) {
	var holder *status.PhaseHolder
	var externalPhases, reviewPhases []status.Phase
	reviewResults := []executor.Result{{Output: "fixed"}, {Output: "done", Signal: status.CodexDone}}
	review := &executorMock{RunFunc: func(_ context.Context, _ string) executor.Result {
		reviewPhases = append(reviewPhases, holder.Get())
		return reviewResults[len(reviewPhases)-1]
	}}
	external := &executorMock{RunFunc: func(_ context.Context, _ string) executor.Result {
		externalPhases = append(externalPhases, holder.Get())
		return executor.Result{Output: "found issue"}
	}}
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, review: review, external: external,
	})
	holder = phase.phaseHolder
	holder.Set(status.PhaseTask)

	_, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []status.Phase{status.PhaseCodex, status.PhaseCodex}, externalPhases)
	assert.Equal(t, []status.Phase{status.PhaseClaudeEval, status.PhaseClaudeEval}, reviewPhases)
	assert.Equal(t, status.PhaseClaudeEval, holder.Get())
}

func TestExternalReviewPhaseRunCustomSuccess(t *testing.T) {
	review := newTaskPhaseMockExecutor([]executor.Result{{Output: "done", Signal: status.CodexDone}})
	custom := &executor.CustomExecutor{Script: "/path/to/script.sh"}
	custom.SetRunner(&mockCustomRunnerImpl{results: []executor.Result{{Output: "found issue in foo.go:10"}}})
	appCfg := testAppConfig(t)
	appCfg.ExternalReviewTool = "custom"
	appCfg.CustomReviewScript = custom.Script
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: appCfg}, review: review, custom: custom,
	})

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
	assert.Len(t, review.RunCalls(), 1)
}

func TestExternalReviewPhaseRunCustomNoDuplicateOutput(t *testing.T) {
	log := newMockLogger("progress.txt")
	custom := &executor.CustomExecutor{Script: "/path/to/script.sh", OutputHandler: func(text string) { log.PrintAligned(text) }}
	custom.SetRunner(&mockCustomRunnerImpl{results: []executor.Result{{Output: "issue in foo.go:10\n"}}})
	appCfg := testAppConfig(t)
	appCfg.ExternalReviewTool = "custom"
	appCfg.CustomReviewScript = custom.Script
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg:    Config{MaxIterations: 50, CodexEnabled: true, AppConfig: appCfg},
		review: newTaskPhaseMockExecutor([]executor.Result{{Output: "done", Signal: status.CodexDone}}),
		custom: custom,
		log:    log,
	})

	_, err := phase.Run(t.Context())

	require.NoError(t, err)
	count := 0
	for _, call := range log.PrintAlignedCalls() {
		if strings.Contains(call.Text, "issue in foo.go:10") {
			count++
		}
	}
	assert.Equal(t, 1, count, "custom review output should be streamed once and not duplicated by summary")
}

func TestExternalReviewPhaseRunCustomNotConfigured(t *testing.T) {
	appCfg := testAppConfig(t)
	appCfg.ExternalReviewTool = "custom"
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: appCfg},
	})

	_, err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "custom review script not configured")
}

func TestExternalReviewPhaseRunBreakChannelExitsEarly(t *testing.T) {
	breakCh := make(chan struct{}, 1)
	external := &executorMock{RunFunc: func(ctx context.Context, _ string) executor.Result {
		breakCh <- struct{}{}
		<-ctx.Done()
		return executor.Result{Error: ctx.Err()}
	}}
	phase, log := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, external: external,
	})
	phase.breaks.deps.BreakCh = breakCh

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
	assert.False(t, outcome.Completed, "a manual break must not count as a finished review")
	assertLogContains(t, log, "manual break requested")
}

func TestExternalReviewPhaseShowSummary(t *testing.T) {
	log := newMockLogger("")
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{log: log})

	phase.showSummary("codex", "line 1\n\nline 2\n```go\ncode")

	require.Len(t, log.PrintCalls(), 1)
	assert.Equal(t, "%s findings:", log.PrintCalls()[0].Format)
	assert.Equal(t, []any{"codex"}, log.PrintCalls()[0].Args)
	aligned := log.PrintAlignedCalls()
	require.Len(t, aligned, 2)
	assert.Equal(t, "  line 1", aligned[0].Text)
	assert.Equal(t, "  line 2", aligned[1].Text)
}

func TestExternalReviewPhaseRunPatternError(t *testing.T) {
	external := newTaskPhaseMockExecutor([]executor.Result{{Error: &executor.PatternMatchError{Pattern: "limit", HelpCmd: "usage"}}})
	phase, log := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, external: external,
	})

	_, err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit")
	assertLogContains(t, log, "detected")
}

func TestExternalReviewPhaseRunClaudeEvalError(t *testing.T) {
	review := newTaskPhaseMockExecutor([]executor.Result{{Error: errors.New("eval failed")}})
	external := newTaskPhaseMockExecutor([]executor.Result{{Output: "found issue"}})
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, review: review, external: external,
	})

	_, err := phase.Run(t.Context())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "claude execution")
}

func explicitExternalToolConfig(t *testing.T, tool string, codexEnabled bool) Config {
	t.Helper()
	appCfg := testAppConfig(t)
	appCfg.ExternalReviewTool = tool
	return Config{MaxIterations: 50, CodexEnabled: codexEnabled, ExternalReviewToolSet: true, AppConfig: appCfg}
}

func configuredExternalToolConfig(t *testing.T, tool string) Config {
	t.Helper()
	appCfg := testAppConfig(t)
	appCfg.ExternalReviewTool = tool
	return Config{MaxIterations: 50, CodexEnabled: true, AppConfig: appCfg}
}

type mockCustomRunnerImpl struct {
	results []executor.Result
	idx     int
}

func (m *mockCustomRunnerImpl) Run(_ context.Context, _, _ string) (io.Reader, func() error, error) {
	if m.idx >= len(m.results) {
		return nil, nil, errors.New("no more mock results")
	}
	result := m.results[m.idx]
	m.idx++
	return strings.NewReader(result.Output), func() error { return result.Error }, nil
}

func TestExternalReviewPhaseStalemateBreaksAfterPatience(t *testing.T) {
	log := newMockLogger("progress.txt")
	review := newTaskPhaseMockExecutor([]executor.Result{{Output: "rejected findings"}, {Output: "rejected findings again"}})
	external := newTaskPhaseMockExecutor([]executor.Result{{Output: "found issue"}, {Output: "found issue"}})
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg:    Config{MaxIterations: 50, MaxExternalIterations: 5, CodexEnabled: true, ReviewPatience: 2, AppConfig: testAppConfig(t)},
		review: review, external: external, log: log,
	})
	phase.git.deps.Git = &gitCheckerMock{
		HeadHashFunc:        func() (string, error) { return "abc123def456abc123def456abc123def456abcd", nil },
		DiffFingerprintFunc: func() (string, error) { return "unchanged-diff", nil },
	}

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.True(t, outcome.HadFindings)
	assert.True(t, outcome.Completed, "a stalemate is a normal end of the loop")
	assert.Len(t, external.RunCalls(), 2)
	assert.Len(t, review.RunCalls(), 2)
	assertLogContains(t, log, "stalemate detected")
}

func TestExternalReviewPhaseTimeoutRetriesNextIteration(t *testing.T) {
	tests := []struct {
		name        string
		firstOutput string
	}{
		{name: "empty output", firstOutput: ""},
		{name: "partial output", firstOutput: "partial findings before timeout..."},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			log := newMockLogger("progress.txt")
			review := newTaskPhaseMockExecutor(nil)
			external := newTaskPhaseMockExecutor(nil)
			phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
				cfg:    Config{MaxIterations: 50, MaxExternalIterations: 3, CodexEnabled: true, AppConfig: testAppConfig(t)},
				review: review, external: external, log: log,
			})
			phase.policy = newScriptedTestPolicy(log,
				ExecutionResult{Result: executor.Result{Output: tc.firstOutput}, TimedOut: true},
				ExecutionResult{Result: executor.Result{Output: "found issue in foo.go:42"}},
				ExecutionResult{Result: executor.Result{Output: "done", Signal: status.CodexDone}},
			)

			_, err := phase.Run(t.Context())

			require.NoError(t, err)
			assert.Len(t, external.RunCalls(), 2)
			assert.Len(t, review.RunCalls(), 1)
			assertLogContains(t, log, "session timed out, retrying on next iteration")
		})
	}
}

func TestExternalReviewPhaseOutcomeNotCompletedWhenEveryIterationTimesOut(t *testing.T) {
	log := newMockLogger("progress.txt")
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, MaxExternalIterations: 2, CodexEnabled: true, AppConfig: testAppConfig(t)}, log: log,
	})
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "found issue"}},
		ExecutionResult{TimedOut: true},
	)

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.Completed, "a review that only timed out never ran, so a restart must run it again")
	assert.False(t, outcome.HadFindings)
	assertLogContains(t, log, "iterations reached, continuing to next phase")
}

// waitSleepPolicy sends the break from inside Sleep and waits for it, so a break always lands in the sleep.
type waitSleepPolicy struct {
	*testPolicy
	breakCh chan<- struct{}
}

func (p waitSleepPolicy) Sleep(ctx context.Context, _ time.Duration) error {
	p.breakCh <- struct{}{}
	<-ctx.Done()
	return fmt.Errorf("sleep interrupted: %w", ctx.Err())
}

func TestExternalReviewPhaseBreakDuringSleepIsNotCompleted(t *testing.T) {
	breakCh := make(chan struct{}, 1)
	log := newMockLogger("progress.txt")
	external := &executorMock{RunFunc: func(_ context.Context, _ string) executor.Result {
		return executor.Result{Output: "found issue"}
	}}
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, external: external, log: log,
	})
	phase.breaks.deps.BreakCh = breakCh
	phase.policy = waitSleepPolicy{testPolicy: newScriptedTestPolicy(log,
		ExecutionResult{Result: executor.Result{Output: "found issue"}},
		ExecutionResult{Result: executor.Result{Output: "fixed"}},
	), breakCh: breakCh}

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.Completed, "a manual break in the sleep must not count as a finished review")
	assert.True(t, outcome.HadFindings)
	assertLogContains(t, log, "manual break requested")
}

func TestExternalReviewPhaseTimeoutSkipsStalemate(t *testing.T) {
	log := newMockLogger("progress.txt")
	review := newTaskPhaseMockExecutor(nil)
	external := newTaskPhaseMockExecutor(nil)
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg:    Config{MaxIterations: 50, MaxExternalIterations: 5, CodexEnabled: true, ReviewPatience: 2, AppConfig: testAppConfig(t)},
		review: review, external: external, log: log,
	})
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{Result: executor.Result{Output: "found issue in foo.go:10"}},
		ExecutionResult{Result: executor.Result{Output: "partial output"}, TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "found issue in bar.go:20"}},
		ExecutionResult{Result: executor.Result{Output: "partial output"}, TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "no issues found"}},
		ExecutionResult{Result: executor.Result{Output: "done", Signal: status.CodexDone}},
	)
	phase.git.deps.Git = &gitCheckerMock{
		HeadHashFunc:        func() (string, error) { return "abc123def456abc123def456abc123def456abcd", nil },
		DiffFingerprintFunc: func() (string, error) { return "unchanged-diff", nil },
	}

	_, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, external.RunCalls(), 3)
	assertLogContains(t, log, "claude eval session timed out")
	for _, call := range log.PrintCalls() {
		assert.NotContains(t, call.Format, "stalemate detected")
	}
}

func TestExternalReviewPhaseKeepsBranchDiffAfterTimeout(t *testing.T) {
	var prompts []string
	review := newTaskPhaseMockExecutor(nil)
	external := &executorMock{RunFunc: func(_ context.Context, prompt string) executor.Result {
		prompts = append(prompts, prompt)
		return executor.Result{}
	}}
	phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
		cfg: Config{MaxIterations: 50, CodexEnabled: true, AppConfig: testAppConfig(t)}, review: review, external: external,
	})
	phase.policy = newScriptedTestPolicy(newMockLogger(""),
		ExecutionResult{Result: executor.Result{Output: "found issue"}},
		ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "found issue"}},
		ExecutionResult{Result: executor.Result{Output: "done", Signal: status.CodexDone}},
	)

	_, err := phase.Run(t.Context())

	require.NoError(t, err)
	require.Len(t, prompts, 2)
	assert.Contains(t, prompts[0], "git diff")
	assert.Contains(t, prompts[1], "git diff")
	assert.NotContains(t, prompts[1], "PREVIOUS REVIEW CONTEXT")
}

// externalWorld is the state a restarted external review finds again: the record file, the plan file,
// the branch, HEAD, the merge base and the diff. a test builds one external review phase for each
// simulated process on the same world, and the phases share nothing else.
type externalWorld struct {
	*reviewWorld
	diff   string                   // diff fingerprint that the git checker returns
	custom *executor.CustomExecutor // when set, the phases run the custom tool with this script
}

func newExternalWorld(t *testing.T) *externalWorld {
	t.Helper()
	return &externalWorld{reviewWorld: newReviewWorld(t), diff: "diff-1"}
}

// useCustom makes the phases run the custom tool, whose script runs run.
func (w *externalWorld) useCustom(run funcCustomRunner) {
	w.custom = &executor.CustomExecutor{Script: "/path/to/script.sh"}
	w.custom.SetRunner(run)
	w.appCfg.ExternalReviewTool = externalToolCustom
	w.appCfg.CustomReviewScript = w.custom.Script
}

// externalPhase builds the external review phase of one simulated process. its policy runs the
// executors and returns their results, a test sets phase.policy to script the timeout verdicts.
func (w *externalWorld) externalPhase(external, review Executor, log *mockLogger) *ExternalReviewPhase {
	deps := &Deps{Sessions: w.sessions, Branch: worldBranches{w: w.reviewWorld}}
	if !w.noGit {
		deps.Git = &gitCheckerMock{
			HeadHashFunc:        func() (string, error) { return w.head, nil },
			DiffFingerprintFunc: func() (string, error) { return w.diff, nil },
		}
	}
	return NewExternalReviewPhase(ExternalReviewPhaseOpts{
		Cfg: Config{MaxIterations: 50, MaxExternalIterations: 3, CodexEnabled: true, BaseRef: w.baseRef, AppConfig: w.appCfg},
		Log: log, External: external, Custom: w.custom, Review: review, Policy: newScriptedTestPolicy(log),
		Prompts: testPrompts{}, Breaks: NewBreakController(deps), Git: NewGitState(deps, log),
		PhaseHolder: &status.PhaseHolder{}, Deps: deps, Locator: testLocator{path: w.planPath},
	})
}

// interruptedCodex runs an external review whose codex session dies with an error. the record of the
// codex step stays (codex style id idA, reported by the result).
func (w *externalWorld) interruptedCodex(t *testing.T) {
	t.Helper()
	codex, _ := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Error: errors.New("signal: killed")})
	review, _ := scriptedSessions(t, true, nil)
	_, err := w.externalPhase(codex, review, newMockLogger("")).Run(t.Context())
	require.ErrorContains(t, err, "codex execution")
	rec := w.record(t)
	require.Equal(t, idA, rec.SessionID)
	require.Equal(t, stepCodexReview, rec.Step)
}

// interruptedEval runs an external review whose review step returns findings and whose evaluation
// session dies with an error. the record of the evaluation stays (claude style id idB).
func (w *externalWorld) interruptedEval(t *testing.T) {
	t.Helper()
	codex, _ := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "found issue"})
	review, _ := scriptedSessions(t, true, []string{idB}, executor.Result{Error: errors.New("signal: killed")})
	_, err := w.externalPhase(codex, review, newMockLogger("")).Run(t.Context())
	require.ErrorContains(t, err, "claude execution")
	rec := w.record(t)
	require.Equal(t, idB, rec.SessionID)
	require.Equal(t, evalStep(w.appCfg.ExternalReviewTool), rec.Step)
}

// limitWaitPolicy runs its first call twice, as the retry policy does after it waited out a rate limit,
// and calls during between the two attempts. later calls run once.
type limitWaitPolicy struct {
	*testPolicy
	during func()
	calls  int
}

func (p *limitWaitPolicy) Run(ctx context.Context, run func(context.Context, string) executor.Result, prompt, _ string) ExecutionResult {
	p.calls++
	res := run(ctx, prompt)
	if p.calls == 1 {
		p.during()
		res = run(ctx, prompt)
	}
	return ExecutionResult{Result: res}
}

// funcCustomRunner is a custom script runner made from a function.
type funcCustomRunner func(ctx context.Context, script, promptFile string) (io.Reader, func() error, error)

func (f funcCustomRunner) Run(ctx context.Context, script, promptFile string) (io.Reader, func() error, error) {
	return f(ctx, script, promptFile)
}

// customOutputs returns a custom script runner that prints outputs in order and counts its calls in n.
// check, when set, runs at the start of every call.
func customOutputs(t *testing.T, n *int, check func(), outputs ...string) funcCustomRunner {
	t.Helper()
	return func(context.Context, string, string) (io.Reader, func() error, error) {
		if check != nil {
			check()
		}
		require.Less(t, *n, len(outputs), "unexpected extra custom script call")
		*n++
		return strings.NewReader(outputs[*n-1]), func() error { return nil }, nil
	}
}

func assertResumedCall(t *testing.T, call sessionCall, id, prompt string) {
	t.Helper()
	assert.Equal(t, executor.SessionSpec{ID: id, Resume: true}, call.spec)
	assert.Equal(t, prompt, call.prompt)
}

func TestExternalReviewPhase_RecordIdentity(t *testing.T) {
	t.Run("codex review step", func(t *testing.T) {
		w := newExternalWorld(t)
		w.appCfg.CodexCommand = "/opt/tools/codex-wrapper.sh"
		w.interruptedCodex(t)

		rec := w.record(t)
		assert.Equal(t, status.PhaseCodex, rec.Phase)
		assert.Equal(t, stepCodexReview, rec.Step)
		assert.Equal(t, "codex", rec.Executor, "the codex step runs codex also in claude mode")
		assert.Equal(t, session.CommandName(w.appCfg.CodexCommand, "codex"), rec.Command)
		assert.Equal(t, "codex-wrapper.sh", rec.Command)
		assert.Equal(t, textHash([]byte("# plan\n")), rec.PlanHash)
		assert.Equal(t, w.planPath, rec.PlanFile)
		assert.Equal(t, "feature", rec.Branch)
		assert.Equal(t, "main", rec.BaseRef, "the codex step diffs against the base ref")
		assert.Equal(t, "base-1", rec.BaseCommit)
		assert.Equal(t, "head-1", rec.Head)
	})

	t.Run("evaluation step", func(t *testing.T) {
		w := newExternalWorld(t)
		w.appCfg.CodexCommand = "/opt/tools/codex-wrapper.sh"
		w.interruptedEval(t)

		rec := w.record(t)
		assert.Equal(t, status.PhaseClaudeEval, rec.Phase)
		assert.Equal(t, stepClaudeEval, rec.Step)
		assert.Equal(t, "claude", rec.Executor)
		assert.Equal(t, session.CommandName(w.appCfg.ClaudeCommand, "claude"), rec.Command)
		assert.Equal(t, "main", rec.BaseRef, "the evaluation diffs against the base ref")
		assert.Equal(t, "base-1", rec.BaseCommit)
	})
}

func TestExternalReviewPhase_RestartResumesCodexStep(t *testing.T) {
	w := newExternalWorld(t)
	w.interruptedCodex(t)

	log := newMockLogger("")
	codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{Output: "found issue"})
	review, reviewCalls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.CodexDone})
	outcome, err := w.externalPhase(codex, review, log).Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
	require.Len(t, *codexCalls, 1)
	assertResumedCall(t, (*codexCalls)[0], idA, resumeCodexReviewPrompt)
	require.Len(t, *reviewCalls, 1)
	assertNewSession(t, (*reviewCalls)[0], idB, "codex eval: found issue")
	assertLine(t, log, "resuming the interrupted codex session of the previous run")
	assertNoLineWith(t, log, "not resumed")
	assertNoSessionID(t, log, idA, idB)
	w.noRecord(t)
}

func TestExternalReviewPhase_RestartResumesEvaluation(t *testing.T) {
	w := newExternalWorld(t)
	w.interruptedEval(t)

	log := newMockLogger("")
	codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "clean"})
	review, reviewCalls := scriptedSessions(t, true, []string{idC},
		executor.Result{Output: "fixed the finding"}, executor.Result{Signal: status.CodexDone})
	inner := review.RunSessionFunc
	review.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		if len(*reviewCalls) == 0 {
			assert.Empty(t, *codexCalls, "the codex step must not run before the pending evaluation")
			assert.Equal(t, stepClaudeEval, w.record(t).Step, "the evaluation record must still exist")
		}
		return inner(ctx, prompt, spec)
	}
	outcome, err := w.externalPhase(codex, review, log).Run(t.Context())

	require.NoError(t, err)
	assert.True(t, outcome.HadFindings)
	require.Len(t, *reviewCalls, 2)
	assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
	assertNewSession(t, (*reviewCalls)[1], idC, "codex eval: clean")
	require.Len(t, *codexCalls, 1, "the next iteration runs the codex step")
	assertNewSession(t, (*codexCalls)[0], "", "git diff\ncodex review prompt")
	assertLine(t, log, "resuming the interrupted claude-eval session of the previous run")
	assertNoLineWith(t, log, "not resumed")
	assertNoSessionID(t, log, idA, idB, idC)
	w.noRecord(t)
}

// a pending evaluation shows that the interrupted review had findings, and the killed session may have
// edited files: the run counts as one with findings even when the resumed evaluation says done
func TestExternalReviewPhase_PendingEvaluationDoneKeepsFindings(t *testing.T) {
	w := newExternalWorld(t)
	w.interruptedEval(t)

	codex, codexCalls := scriptedSessions(t, true, nil)
	review, reviewCalls := scriptedSessions(t, true, nil, executor.Result{Signal: status.CodexDone})
	outcome, err := w.externalPhase(codex, review, newMockLogger("")).Run(t.Context())

	require.NoError(t, err)
	assert.True(t, outcome.HadFindings)
	assert.Empty(t, *codexCalls)
	require.Len(t, *reviewCalls, 1)
	assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
	w.noRecord(t)
}

func TestExternalReviewPhase_PendingEvaluationLostFallsBackToReview(t *testing.T) {
	t.Run("refused resume", func(t *testing.T) {
		w := newExternalWorld(t)
		w.interruptedEval(t)

		log := newMockLogger("")
		codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "found issue"})
		review, reviewCalls := scriptedSessions(t, true, []string{idC},
			executor.Result{Error: errors.New("exit status 1"), DiagnosticText: "No conversation found with session ID: " + idB},
			executor.Result{Signal: status.CodexDone})
		outcome, err := w.externalPhase(codex, review, log).Run(t.Context())

		require.NoError(t, err)
		assert.True(t, outcome.HadFindings, "the killed evaluation may have edited files")
		require.Len(t, *reviewCalls, 2)
		assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
		assertNewSession(t, (*reviewCalls)[1], idC, "codex eval: found issue")
		require.Len(t, *codexCalls, 1, "the codex step runs again in the same iteration")
		assertNewSession(t, (*codexCalls)[0], "", "git diff\ncodex review prompt")
		assertLine(t, log, "previous claude-eval session no longer exists")
		assertNoLineWith(t, log, "starting a new session")
		assertNoSessionID(t, log, idA, idB, idC)
		w.noRecord(t)
	})

	t.Run("HEAD moved during a rate-limit wait", func(t *testing.T) {
		w := newExternalWorld(t)
		w.interruptedEval(t)

		log := newMockLogger("")
		codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "found issue"})
		review, reviewCalls := scriptedSessions(t, true, []string{idC},
			executor.Result{Error: &executor.LimitPatternError{Pattern: "limit"}}, executor.Result{Signal: status.CodexDone})
		phase := w.externalPhase(codex, review, log)
		// the pending evaluation hits the limit and is called again after the wait, inside one policy call
		phase.policy = &limitWaitPolicy{testPolicy: newScriptedTestPolicy(log), during: func() {
			w.head = "head-2" // a commit landed while the policy waited out the limit
		}}
		outcome, err := phase.Run(t.Context())

		require.NoError(t, err)
		assert.True(t, outcome.HadFindings)
		require.Len(t, *reviewCalls, 2, "the lost evaluation starts no session")
		assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
		assertNewSession(t, (*reviewCalls)[1], idC, "codex eval: found issue")
		require.Len(t, *codexCalls, 1)
		assertNewSession(t, (*codexCalls)[0], "", "git diff\ncodex review prompt")
		assertLine(t, log, "previous claude-eval session not resumed: HEAD changed")
		assertNoSessionID(t, log, idA, idB, idC)
		w.noRecord(t)
	})
}

// the pending evaluation is not counted by the stalemate check: its snapshot would be taken after the
// killed session may have edited files. the codex step of the next iteration still runs.
func TestExternalReviewPhase_PendingEvaluationSkipsStalemate(t *testing.T) {
	w := newExternalWorld(t)
	w.interruptedEval(t)

	log := newMockLogger("")
	codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "found issue"})
	review, reviewCalls := scriptedSessions(t, true, []string{idC},
		executor.Result{Output: "rejected the findings"}, executor.Result{Output: "rejected the findings again"})
	phase := w.externalPhase(codex, review, log)
	phase.cfg.ReviewPatience = 1

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.True(t, outcome.HadFindings)
	require.Len(t, *codexCalls, 1, "the codex step of the next iteration runs")
	require.Len(t, *reviewCalls, 2)
	assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
	// the second iteration counts: HEAD and the diff did not change, so patience 1 ends the loop there
	assertLogContains(t, log, "stalemate detected")
	w.noRecord(t)
}

func TestExternalReviewPhase_RestartMismatchStartsFresh(t *testing.T) {
	t.Run("codex step", func(t *testing.T) {
		w := newExternalWorld(t)
		w.interruptedCodex(t)
		w.head = "head-2"

		log := newMockLogger("")
		codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idC, Output: "found issue"})
		review, _ := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.CodexDone})
		_, err := w.externalPhase(codex, review, log).Run(t.Context())

		require.NoError(t, err)
		require.Len(t, *codexCalls, 1)
		assertNewSession(t, (*codexCalls)[0], "", "git diff\ncodex review prompt")
		assertLine(t, log, "previous codex session not resumed: HEAD changed")
		assertNoLineWith(t, log, "resuming")
		assertNoSessionID(t, log, idA, idB, idC)
		w.noRecord(t)
	})

	t.Run("evaluation step", func(t *testing.T) {
		w := newExternalWorld(t)
		w.interruptedEval(t)
		w.head = "head-2"

		log := newMockLogger("")
		codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "found issue"})
		review, reviewCalls := scriptedSessions(t, true, []string{idC}, executor.Result{Signal: status.CodexDone})
		outcome, err := w.externalPhase(codex, review, log).Run(t.Context())

		require.NoError(t, err)
		assert.True(t, outcome.HadFindings,
			"an evaluation record shows earlier findings, also when it no longer matches: its session may have committed fixes")
		require.Len(t, *codexCalls, 1)
		require.Len(t, *reviewCalls, 1)
		assertNewSession(t, (*reviewCalls)[0], idC, "codex eval: found issue")
		assertLine(t, log, "previous claude-eval session not resumed: HEAD changed")
		assertNoLineWith(t, log, "resuming")
		assertNoSessionID(t, log, idA, idB, idC)
		w.noRecord(t)
	})
}

// a canceled call can return partial output with no error. the codex record must stay for the restart,
// and the evaluation must not start: its round would write its record over the codex record.
func TestExternalReviewPhase_CanceledCodexCallKeepsRecord(t *testing.T) {
	w := newExternalWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	codex, _ := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "partial findings"})
	inner := codex.RunSessionFunc
	codex.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		res := inner(c, prompt, spec)
		cancel() // the user aborted while codex ran, and codex still returned its partial output
		return res
	}
	review, reviewCalls := scriptedSessions(t, true, []string{idB})

	_, err := w.externalPhase(codex, review, newMockLogger("")).Run(ctx)

	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, *reviewCalls, "the evaluation must not start")
	assert.Empty(t, review.NewSessionIDCalls())
	rec := w.record(t)
	assert.Equal(t, idA, rec.SessionID)
	assert.Equal(t, stepCodexReview, rec.Step)
}

// a wrapper can exit 0 after a SIGTERM: the evaluation record stays for the restart
func TestExternalReviewPhase_CanceledEvaluationKeepsRecord(t *testing.T) {
	w := newExternalWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	codex, _ := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "found issue"})
	review, _ := scriptedSessions(t, true, []string{idB}, executor.Result{Output: "partial evaluation"})
	inner := review.RunSessionFunc
	review.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		res := inner(c, prompt, spec)
		cancel()
		return res
	}

	_, err := w.externalPhase(codex, review, newMockLogger("")).Run(ctx)

	require.ErrorIs(t, err, context.Canceled)
	rec := w.record(t)
	assert.Equal(t, idB, rec.SessionID)
	assert.Equal(t, stepClaudeEval, rec.Step)
}

// a manual break during a pending evaluation ends the external review, and the run still counts as one
// with findings, because the killed session may have edited files
func TestExternalReviewPhase_BreakDuringPendingEvaluationKeepsFindings(t *testing.T) {
	w := newExternalWorld(t)
	w.interruptedEval(t)

	breakCh := make(chan struct{}, 1)
	review, reviewCalls := scriptedSessions(t, true, nil, executor.Result{Error: context.Canceled})
	inner := review.RunSessionFunc
	review.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		breakCh <- struct{}{}
		<-c.Done()
		return inner(c, prompt, spec)
	}
	codex, codexCalls := scriptedSessions(t, true, nil)
	log := newMockLogger("")
	phase := w.externalPhase(codex, review, log)
	phase.breaks.deps.BreakCh = breakCh

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.True(t, outcome.HadFindings)
	require.Len(t, *reviewCalls, 1)
	assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
	assert.Empty(t, *codexCalls)
	assertLogContains(t, log, "manual break requested")
	w.noRecord(t)
}

// an evaluation record of another tool is not a pending evaluation of this tool, and it does not count
// as findings: the step key separates the tools
func TestExternalReviewPhase_ForeignEvaluationRecordIsNoFindings(t *testing.T) {
	w := newExternalWorld(t)
	w.interruptedEval(t) // codex tool, step claude-eval
	w.useCustom(customOutputs(t, new(int), nil, "NO ISSUES FOUND"))

	review, reviewCalls := scriptedSessions(t, true, []string{idC}, executor.Result{Signal: status.CodexDone})
	outcome, err := w.externalPhase(nil, review, newMockLogger("")).Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
	require.Len(t, *reviewCalls, 1)
	assertNewSession(t, (*reviewCalls)[0], idC, "custom eval: NO ISSUES FOUND\n")
}

// the codex step ends its round also when it returns no output: no later run may resume a finished session
func TestExternalReviewPhase_EmptyCodexOutputClearsRecord(t *testing.T) {
	w := newExternalWorld(t)
	log := newMockLogger("")
	codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idA})
	review, reviewCalls := scriptedSessions(t, true, []string{idB})

	outcome, err := w.externalPhase(codex, review, log).Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
	require.Len(t, *codexCalls, 1)
	assert.Empty(t, *reviewCalls, "no output starts no evaluation")
	assertLine(t, log, "codex review returned no output, skipping...")
	w.noRecord(t)
}

// a manual break that arrives while the codex call returns output with no error ends the external review
// before the evaluation, and no later run may resume the codex session
func TestExternalReviewPhase_BreakAfterCodexOutputClearsRecord(t *testing.T) {
	w := newExternalWorld(t)
	breakCh := make(chan struct{}, 1)
	codex, _ := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "partial"})
	inner := codex.RunSessionFunc
	codex.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		breakCh <- struct{}{}
		<-c.Done()
		return inner(c, prompt, spec)
	}
	review, reviewCalls := scriptedSessions(t, true, []string{idB})
	log := newMockLogger("")
	phase := w.externalPhase(codex, review, log)
	phase.breaks.deps.BreakCh = breakCh

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
	assert.Empty(t, *reviewCalls, "the evaluation must not start after a break")
	assertLogContains(t, log, "manual break requested")
	w.noRecord(t)
}

func TestExternalReviewPhase_PendingEvaluationTimeoutAndError(t *testing.T) {
	t.Run("timeout ends the round and the codex step runs next", func(t *testing.T) {
		w := newExternalWorld(t)
		w.interruptedEval(t)

		log := newMockLogger("")
		codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Output: "found issue"})
		review, reviewCalls := scriptedSessions(t, true, []string{idC},
			executor.Result{Output: "partial"}, executor.Result{Signal: status.CodexDone})
		phase := w.externalPhase(codex, review, log)
		phase.policy = &timeoutFirstPolicy{testPolicy: newScriptedTestPolicy(log)}

		outcome, err := phase.Run(t.Context())

		require.NoError(t, err)
		assert.True(t, outcome.HadFindings)
		require.Len(t, *reviewCalls, 2)
		assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
		assertNewSession(t, (*reviewCalls)[1], idC, "codex eval: found issue")
		require.Len(t, *codexCalls, 1, "the retry iteration runs the codex step")
		assertLine(t, log, "claude eval session timed out, retrying codex iteration...")
		w.noRecord(t)
	})

	t.Run("executor error keeps the record and the findings", func(t *testing.T) {
		w := newExternalWorld(t)
		w.interruptedEval(t)

		codex, codexCalls := scriptedSessions(t, true, nil)
		review, reviewCalls := scriptedSessions(t, true, nil, executor.Result{Error: errors.New("exit status 1")})

		outcome, err := w.externalPhase(codex, review, newMockLogger("")).Run(t.Context())

		require.ErrorContains(t, err, "claude execution")
		assert.True(t, outcome.HadFindings)
		assert.Empty(t, *codexCalls)
		require.Len(t, *reviewCalls, 1)
		assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
		rec := w.record(t)
		assert.Equal(t, idB, rec.SessionID)
		assert.Equal(t, stepClaudeEval, rec.Step)
	})
}

// timeoutFirstPolicy runs every call and reports the first one as timed out.
type timeoutFirstPolicy struct {
	*testPolicy
	calls int
}

func (p *timeoutFirstPolicy) Run(ctx context.Context, run func(context.Context, string) executor.Result, prompt, _ string) ExecutionResult {
	p.calls++
	return ExecutionResult{Result: run(ctx, prompt), TimedOut: p.calls == 1}
}

// a manual break ends the external review on purpose: no later run may resume the broken session
func TestExternalReviewPhase_BreakClearsRecord(t *testing.T) {
	w := newExternalWorld(t)
	breakCh := make(chan struct{}, 1)
	codex, _ := scriptedSessions(t, true, nil, executor.Result{SessionID: idA, Error: context.Canceled})
	inner := codex.RunSessionFunc
	codex.RunSessionFunc = func(c context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		breakCh <- struct{}{}
		<-c.Done()
		return inner(c, prompt, spec)
	}
	log := newMockLogger("")
	phase := w.externalPhase(codex, newTaskPhaseMockExecutor(nil), log)
	phase.breaks.deps.BreakCh = breakCh

	outcome, err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.False(t, outcome.HadFindings)
	assertLogContains(t, log, "manual break requested")
	w.noRecord(t)
}

// a timed-out codex step keeps its record with timed_out=true, and the retry iteration resumes it
func TestExternalReviewPhase_CodexTimeoutResumesOnRetry(t *testing.T) {
	w := newExternalWorld(t)
	log := newMockLogger("")
	codex, codexCalls := scriptedSessions(t, true, nil, executor.Result{SessionID: idA}, executor.Result{Output: "found issue"})
	inner := codex.RunSessionFunc
	codex.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		if len(*codexCalls) == 1 {
			rec := w.record(t)
			assert.Equal(t, idA, rec.SessionID)
			assert.True(t, rec.TimedOut, "the record keeps the timeout, so a restart resumes once")
		}
		return inner(ctx, prompt, spec)
	}
	review, _ := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.CodexDone})
	phase := w.externalPhase(codex, review, log)
	phase.policy = newScriptedTestPolicy(log, ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "found issue"}}, ExecutionResult{Result: executor.Result{Signal: status.CodexDone}})

	_, err := phase.Run(t.Context())

	require.NoError(t, err)
	require.Len(t, *codexCalls, 2)
	assertNewSession(t, (*codexCalls)[0], "", "git diff\ncodex review prompt")
	assertResumedCall(t, (*codexCalls)[1], idA, resumeCodexReviewPrompt)
	assertLine(t, log, "codex review session timed out, retrying on next iteration...")
	assertLine(t, log, "resuming the interrupted codex session of the previous run")
	assertNoSessionID(t, log, idA, idB)
	w.noRecord(t)
}

// a timed-out evaluation ends its round: the retry runs the codex step again, and a resumed evaluation
// would never see the new findings
func TestExternalReviewPhase_EvaluationTimeoutClearsRecord(t *testing.T) {
	w := newExternalWorld(t)
	log := newMockLogger("")
	codex, codexCalls := scriptedSessions(t, true, nil,
		executor.Result{SessionID: idA, Output: "found issue"}, executor.Result{SessionID: idC, Output: "found issue"})
	inner := codex.RunSessionFunc
	codex.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
		if len(*codexCalls) == 1 {
			w.noRecord(t)
		}
		return inner(ctx, prompt, spec)
	}
	review, reviewCalls := scriptedSessions(t, true, []string{idB, idC}, executor.Result{}, executor.Result{Signal: status.CodexDone})
	phase := w.externalPhase(codex, review, log)
	phase.policy = newScriptedTestPolicy(log,
		ExecutionResult{Result: executor.Result{Output: "found issue"}}, ExecutionResult{TimedOut: true},
		ExecutionResult{Result: executor.Result{Output: "found issue"}}, ExecutionResult{Result: executor.Result{Signal: status.CodexDone}})

	_, err := phase.Run(t.Context())

	require.NoError(t, err)
	require.Len(t, *codexCalls, 2)
	assertNewSession(t, (*codexCalls)[1], "", "git diff\ncodex review prompt")
	require.Len(t, *reviewCalls, 2)
	assertNewSession(t, (*reviewCalls)[0], idB, "codex eval: found issue")
	assertNewSession(t, (*reviewCalls)[1], idC, "codex eval: found issue")
	assertLine(t, log, "claude eval session timed out, retrying codex iteration...")
	assertNoLineWith(t, log, "resuming")
	w.noRecord(t)
}

func TestExternalReviewPhase_CustomScriptNeverResumes(t *testing.T) {
	t.Run("the script writes no record", func(t *testing.T) {
		w := newExternalWorld(t)
		calls := 0
		w.useCustom(customOutputs(t, &calls, func() { w.noRecord(t) }, "found issue in foo.go:10"))
		review, reviewCalls := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.CodexDone})
		inner := review.RunSessionFunc
		review.RunSessionFunc = func(ctx context.Context, prompt string, spec executor.SessionSpec) executor.Result {
			res := inner(ctx, prompt, spec)
			assert.Equal(t, stepClaudeEvalCustom, w.record(t).Step, "the custom evaluation keeps its own step key")
			return res
		}

		_, err := w.externalPhase(nil, review, newMockLogger("")).Run(t.Context())

		require.NoError(t, err)
		assert.Equal(t, 1, calls)
		require.Len(t, *reviewCalls, 1)
		assertNewSession(t, (*reviewCalls)[0], idB, "custom eval: found issue in foo.go:10\n")
		w.noRecord(t)
	})

	t.Run("the custom evaluation resumes", func(t *testing.T) {
		w := newExternalWorld(t)
		calls := 0
		w.useCustom(customOutputs(t, &calls, nil, "found issue in foo.go:10"))
		w.interruptedEval(t)
		require.Equal(t, stepClaudeEvalCustom, w.record(t).Step)

		calls = 0
		log := newMockLogger("")
		review, reviewCalls := scriptedSessions(t, true, nil, executor.Result{Signal: status.CodexDone})
		outcome, err := w.externalPhase(nil, review, log).Run(t.Context())

		require.NoError(t, err)
		assert.True(t, outcome.HadFindings)
		assert.Zero(t, calls, "the custom script is not run before the pending evaluation")
		require.Len(t, *reviewCalls, 1)
		assertResumedCall(t, (*reviewCalls)[0], idB, resumeEvalPrompt)
		assertLine(t, log, "resuming the interrupted claude-eval session of the previous run")
		w.noRecord(t)
	})

	t.Run("an evaluation of another tool is not resumed", func(t *testing.T) {
		w := newExternalWorld(t)
		w.interruptedEval(t) // codex tool, step claude-eval
		calls := 0
		w.useCustom(customOutputs(t, &calls, nil, "found issue in foo.go:10"))

		log := newMockLogger("")
		review, reviewCalls := scriptedSessions(t, true, []string{idC}, executor.Result{Signal: status.CodexDone})
		_, err := w.externalPhase(nil, review, log).Run(t.Context())

		require.NoError(t, err)
		assert.Equal(t, 1, calls)
		require.Len(t, *reviewCalls, 1)
		assertNewSession(t, (*reviewCalls)[0], idC, "custom eval: found issue in foo.go:10\n")
		assertLine(t, log, "previous claude-eval session not resumed: step changed")
		w.noRecord(t)
	})
}

// external codex review in claude mode runs outside the session timeout, so a replacement codex
// session after a refused resume gets no deadline. the evaluation keeps the configured timeout.
func TestExternalReviewPhase_SessionTimeout(t *testing.T) {
	w := newExternalWorld(t)
	w.appCfg.SessionTimeout = 3 * time.Minute
	phase := w.externalPhase(newTaskPhaseMockExecutor(nil), newTaskPhaseMockExecutor(nil), newMockLogger(""))
	assert.Zero(t, phase.newCodexRound(t.Context()).sessionTimeout)
	assert.Equal(t, 3*time.Minute, phase.newEvalRound(t.Context(), externalToolCodex).sessionTimeout)

	w.interruptedCodex(t)
	log := newMockLogger("")
	codex, codexCalls := scriptedSessions(t, true, nil,
		executor.Result{Error: errors.New("exit status 1"), DiagnosticText: "ERROR: no rollout found for thread id " + idA},
		executor.Result{SessionID: idC, Output: "found issue"})
	review, _ := scriptedSessions(t, true, []string{idB}, executor.Result{Signal: status.CodexDone})
	_, err := w.externalPhase(codex, review, log).Run(t.Context())

	require.NoError(t, err)
	require.Len(t, *codexCalls, 2)
	assertResumedCall(t, (*codexCalls)[0], idA, resumeCodexReviewPrompt)
	assertNewSession(t, (*codexCalls)[1], "", "git diff\ncodex review prompt")
	assert.False(t, (*codexCalls)[1].hasDeadline, "the codex step runs outside the session timeout")
	assertLine(t, log, "previous codex session no longer exists, starting a new session")
	assertNoSessionID(t, log, idA, idB, idC)
	w.noRecord(t)
}

func TestExternalReviewPhaseOutcomeCompleted(t *testing.T) {
	tests := []struct {
		name          string
		cfg           func(t *testing.T) Config
		review        []executor.Result
		external      []executor.Result
		wantErr       bool
		wantCompleted bool
		wantFindings  bool
	}{
		{
			name:          "review done signal ends the loop",
			cfg:           func(t *testing.T) Config { return configuredExternalToolConfig(t, "codex") },
			review:        []executor.Result{{Output: "done", Signal: status.CodexDone}},
			external:      []executor.Result{{Output: "found issue"}},
			wantCompleted: true,
		},
		{
			name: "iteration limit reached",
			cfg: func(t *testing.T) Config {
				c := configuredExternalToolConfig(t, "codex")
				c.MaxExternalIterations = 1
				return c
			},
			review:        []executor.Result{{Output: "fixed"}},
			external:      []executor.Result{{Output: "found issue"}},
			wantCompleted: true,
			wantFindings:  true,
		},
		{
			name:          "tool without output ends the loop",
			cfg:           func(t *testing.T) Config { return configuredExternalToolConfig(t, "codex") },
			external:      []executor.Result{{Output: ""}},
			wantCompleted: true,
		},
		{
			name:     "tool none runs nothing",
			cfg:      func(t *testing.T) Config { return explicitExternalToolConfig(t, "none", false) },
			external: nil,
		},
		{
			name:     "external tool error",
			cfg:      func(t *testing.T) Config { return configuredExternalToolConfig(t, "codex") },
			external: []executor.Result{{Error: errors.New("boom")}},
			wantErr:  true,
		},
		{
			name:     "evaluation error after findings",
			cfg:      func(t *testing.T) Config { return configuredExternalToolConfig(t, "codex") },
			review:   []executor.Result{{Error: errors.New("eval failed")}},
			external: []executor.Result{{Output: "found issue"}},
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			phase, _ := externalReviewPhaseFromRunner(t, externalReviewPhaseTestOpts{
				cfg: tc.cfg(t), review: newTaskPhaseMockExecutor(tc.review), external: newTaskPhaseMockExecutor(tc.external),
			})

			outcome, err := phase.Run(t.Context())

			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantCompleted, outcome.Completed)
			assert.Equal(t, tc.wantFindings, outcome.HadFindings)
		})
	}
}

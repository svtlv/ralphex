package phase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/executor"
	"github.com/svtlv/ralphex/pkg/status"
)

type finalizePhaseTestOpts struct {
	cfg  Config
	exec Executor
	log  *mockLogger
}

func finalizePhaseFromRunner(t *testing.T, opts finalizePhaseTestOpts) (*finalizePhase, *mockLogger, *status.PhaseHolder) {
	t.Helper()
	if opts.cfg.AppConfig == nil {
		opts.cfg.AppConfig = testAppConfig(t)
	}
	if opts.log == nil {
		opts.log = newMockLogger("progress.txt")
	}
	if opts.exec == nil {
		opts.exec = newTaskPhaseMockExecutor(nil)
	}
	holder := &status.PhaseHolder{}
	r := newTestRunner(testRunnerOpts{cfg: opts.cfg, log: opts.log, execs: Executors{Task: opts.exec, Review: opts.exec}, holder: holder})
	phase, ok := r.phases.finalize.(*finalizePhase)
	require.True(t, ok)
	return phase, opts.log, holder
}

func TestFinalizePhase_RunEnabled(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "finalize done"}})
	phase, log, holder := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
	assert.Equal(t, status.PhaseFinalize, holder.Get())
	assertFinalizeSectionPrinted(t, log)
}

func TestFinalizePhase_SkippedWhenDisabled(t *testing.T) {
	exec := newTaskPhaseMockExecutor(nil)
	phase, _, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: false}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Empty(t, exec.RunCalls())
}

func TestFinalizePhase_FailureDoesNotBlockSuccess(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: errors.New("finalize error")}})
	phase, log, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assertLogContains(t, log, "finalize step failed")
}

func TestFinalizePhase_FailedSignalDoesNotBlockSuccess(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Output: "failed", Signal: status.Failed}})
	phase, log, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assertLogContains(t, log, "finalize step reported failure")
}

func TestFinalizePhase_ContextCancellationPropagates(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: context.Canceled}})
	phase, _, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestFinalizePhase_LimitPatternWithoutWaitLogsAndContinues(t *testing.T) {
	exec := newTaskPhaseMockExecutor([]executor.Result{{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}}})
	phase, log, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
		cfg: Config{MaxIterations: 50, FinalizeEnabled: true}, exec: exec,
	})

	err := phase.Run(t.Context())

	require.NoError(t, err)
	assert.Len(t, exec.RunCalls(), 1)
	assertLogContains(t, log, "detected")
}

func assertFinalizeSectionPrinted(t *testing.T, log *mockLogger) {
	t.Helper()
	for _, call := range log.PrintSectionCalls() {
		if strings.Contains(call.Section.Label, "finalize") {
			return
		}
	}
	assert.Fail(t, "finalize section header was not printed")
}

func TestFinalizePhase_RunOutcome(t *testing.T) {
	tests := []struct {
		name          string
		enabled       bool
		results       []executor.Result
		wantErr       error
		wantCompleted bool
		wantCalls     int
	}{
		{name: "clean finish", enabled: true, results: []executor.Result{{Output: "done"}}, wantCompleted: true, wantCalls: 1},
		{name: "disabled", enabled: false, wantCalls: 0},
		{name: "executor error", enabled: true, results: []executor.Result{{Error: errors.New("boom")}}, wantCalls: 1},
		{
			name: "failed signal", enabled: true, wantCalls: 1,
			results: []executor.Result{{Output: "failed", Signal: status.Failed}},
		},
		{
			name: "pattern error handled", enabled: true, wantCalls: 1,
			results: []executor.Result{{Error: &executor.LimitPatternError{Pattern: "limit", HelpCmd: "usage"}}},
		},
		{
			name: "canceled context", enabled: true, wantCalls: 1,
			results: []executor.Result{{Error: context.Canceled}}, wantErr: context.Canceled,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			exec := newTaskPhaseMockExecutor(tc.results)
			phase, _, _ := finalizePhaseFromRunner(t, finalizePhaseTestOpts{
				cfg: Config{MaxIterations: 50, FinalizeEnabled: tc.enabled}, exec: exec,
			})

			outcome, err := phase.RunOutcome(t.Context())

			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantCompleted, outcome.Completed)
			assert.Len(t, exec.RunCalls(), tc.wantCalls)
		})
	}
}

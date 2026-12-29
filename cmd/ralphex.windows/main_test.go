package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fatih/color"
	flags "github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmaxmax/go-sse"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/git"
	gitmocks "github.com/svtlv/ralphex/pkg/git/mocks"
	"github.com/svtlv/ralphex/pkg/input"
	"github.com/svtlv/ralphex/pkg/notify"
	"github.com/svtlv/ralphex/pkg/plan"
	"github.com/svtlv/ralphex/pkg/processor"
	"github.com/svtlv/ralphex/pkg/processor/mocks"
	"github.com/svtlv/ralphex/pkg/progress"
	sessionrec "github.com/svtlv/ralphex/pkg/session"
	"github.com/svtlv/ralphex/pkg/status"
	"github.com/svtlv/ralphex/pkg/web"
)

// captureStdout runs fn while redirecting os.Stdout (and the fatih/color Output
// target, which many progress prints use) to a pipe and returns the captured output.
// uses defer to restore global state even if fn panics or calls t.FailNow, preventing
// leaked redirections from breaking later tests.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	origStdout := os.Stdout
	origColorOutput := color.Output
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	color.Output = w

	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		done <- buf.String()
	}()

	// ensure pipe is closed and globals are restored even if fn panics or t.FailNow is called;
	// closing w unblocks the reader goroutine so the pipe FDs are released, and closing r
	// releases the read-end FD rather than waiting for GC finalization.
	var closed bool
	closePipe := func() {
		if !closed {
			_ = w.Close()
			closed = true
		}
	}
	defer func() {
		closePipe()
		_ = r.Close()
		os.Stdout = origStdout
		color.Output = origColorOutput
	}()

	fn()

	closePipe()
	return <-done
}

// testColors returns a Colors instance for testing.
func testColors() *progress.Colors {
	return progress.NewColors(config.ColorConfig{
		Task:       "0,255,0",
		Review:     "0,255,255",
		Codex:      "255,0,255",
		ClaudeEval: "100,200,255",
		Warn:       "255,255,0",
		Error:      "255,0,0",
		Signal:     "255,100,100",
		Timestamp:  "138,138,138",
		Info:       "180,180,180",
	})
}

// skipIfClaudeNotAvailable loads config (read-only) and skips test if configured claude command is not in PATH.
// uses LoadReadOnly to avoid installing defaults to real user config directory during tests.
func skipIfClaudeNotAvailable(t *testing.T) {
	t.Helper()
	cfg, err := config.LoadReadOnly("")
	if err != nil {
		t.Skipf("failed to load config: %v", err)
	}
	claudeCmd := cfg.ClaudeCommand
	if claudeCmd == "" {
		claudeCmd = "claude"
	}
	if _, err := exec.LookPath(claudeCmd); err != nil {
		t.Skipf("%s not installed", claudeCmd)
	}
}

// parseTestOpts parses command-line args and marks explicitly set flags.
func parseTestOpts(t *testing.T, args ...string) opts {
	t.Helper()
	var o opts
	parser := flags.NewParser(&o, flags.Default)
	remaining, err := parser.ParseArgs(args)
	require.NoError(t, err)
	if len(remaining) > 0 {
		o.PlanFile = remaining[0]
	}
	o.markFlagsSet(parser)
	return o
}

func TestPromptPlanDescription(t *testing.T) {
	colors := testColors()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "normal_input", input: "add user authentication\n", expected: "add user authentication"},
		{name: "input_with_whitespace", input: "  add caching  \n", expected: "add caching"},
		{name: "empty_input", input: "\n", expected: ""},
		{name: "only_whitespace", input: "   \n", expected: ""},
		{name: "multiword_description", input: "implement health check endpoint with metrics\n", expected: "implement health check endpoint with metrics"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reader := strings.NewReader(tc.input)
			result := plan.PromptDescription(t.Context(), reader, colors)
			assert.Equal(t, tc.expected, result)
		})
	}

	t.Run("eof_returns_empty", func(t *testing.T) {
		// empty reader simulates EOF (Ctrl+D)
		reader := strings.NewReader("")
		result := plan.PromptDescription(t.Context(), reader, colors)
		assert.Empty(t, result)
	})

	t.Run("context_canceled_returns_empty", func(t *testing.T) {
		// canceled context simulates Ctrl+C
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // cancel immediately
		reader := strings.NewReader("some input\n")
		result := plan.PromptDescription(ctx, reader, colors)
		assert.Empty(t, result)
	})
}

func TestDetermineMode(t *testing.T) {
	tests := []struct {
		name     string
		opts     opts
		expected processor.Mode
	}{
		{name: "default_is_full", opts: opts{}, expected: processor.ModeFull},
		{name: "review_flag", opts: opts{Review: true}, expected: processor.ModeReview},
		{name: "codex_only_flag", opts: opts{CodexOnly: true}, expected: processor.ModeCodexOnly},
		{name: "external_only_flag", opts: opts{ExternalOnly: true}, expected: processor.ModeCodexOnly},
		{name: "both_external_and_codex_flags", opts: opts{ExternalOnly: true, CodexOnly: true}, expected: processor.ModeCodexOnly},
		{name: "codex_only_takes_precedence_over_review", opts: opts{Review: true, CodexOnly: true}, expected: processor.ModeCodexOnly},
		{name: "external_only_takes_precedence_over_review", opts: opts{Review: true, ExternalOnly: true}, expected: processor.ModeCodexOnly},
		{name: "tasks_only_flag", opts: opts{TasksOnly: true}, expected: processor.ModeTasksOnly},
		{name: "tasks_only_takes_precedence_over_codex", opts: opts{TasksOnly: true, CodexOnly: true}, expected: processor.ModeTasksOnly},
		{name: "tasks_only_takes_precedence_over_external", opts: opts{TasksOnly: true, ExternalOnly: true}, expected: processor.ModeTasksOnly},
		{name: "tasks_only_takes_precedence_over_review", opts: opts{TasksOnly: true, Review: true}, expected: processor.ModeTasksOnly},
		{name: "plan_flag", opts: opts{PlanDescription: "add caching"}, expected: processor.ModePlan},
		{name: "plan_takes_precedence_over_review", opts: opts{PlanDescription: "add caching", Review: true}, expected: processor.ModePlan},
		{name: "plan_takes_precedence_over_codex", opts: opts{PlanDescription: "add caching", CodexOnly: true}, expected: processor.ModePlan},
		{name: "plan_takes_precedence_over_external", opts: opts{PlanDescription: "add caching", ExternalOnly: true}, expected: processor.ModePlan},
		{name: "plan_takes_precedence_over_tasks_only", opts: opts{PlanDescription: "add caching", TasksOnly: true}, expected: processor.ModePlan},
		{name: "plan_review_flag", opts: opts{PlanReview: true}, expected: processor.ModePlanReview},
		{name: "plan_review_with_plan_file", opts: opts{PlanReview: true, PlanFile: "docs/plans/x.md"}, expected: processor.ModePlanReview},
		{name: "design_flag", opts: opts{Design: "add exports"}, expected: processor.ModeDesign},
		{name: "design_review_flag", opts: opts{DesignReview: true}, expected: processor.ModeDesignReview},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := determineMode(tc.opts)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestIsWatchOnlyMode(t *testing.T) {
	tests := []struct {
		name            string
		opts            opts
		configWatchDirs []string
		expected        bool
	}{
		{name: "serve_with_watch_and_no_plan", opts: opts{Serve: true, Watch: []string{"/tmp"}}, configWatchDirs: nil, expected: true},
		{name: "serve_with_config_watch_and_no_plan", opts: opts{Serve: true}, configWatchDirs: []string{"/home"}, expected: true},
		{name: "serve_without_watch", opts: opts{Serve: true}, configWatchDirs: nil, expected: false},
		{name: "no_serve_with_watch", opts: opts{Watch: []string{"/tmp"}}, configWatchDirs: nil, expected: false},
		{name: "serve_with_plan_file", opts: opts{Serve: true, Watch: []string{"/tmp"}, PlanFile: "plan.md"}, configWatchDirs: nil, expected: false},
		{name: "serve_with_plan_description", opts: opts{Serve: true, Watch: []string{"/tmp"}, PlanDescription: "add feature"}, configWatchDirs: nil, expected: false},
		{name: "serve_with_design", opts: opts{Serve: true, Watch: []string{"/tmp"}, Design: "add exports"}, configWatchDirs: nil, expected: false},
		{name: "serve_with_plan_review", opts: opts{Serve: true, Watch: []string{"/tmp"}, PlanReview: true}, expected: false},
		{name: "serve_with_design_review", opts: opts{Serve: true, Watch: []string{"/tmp"}, DesignReview: true}, expected: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := isWatchOnlyMode(tc.opts, tc.configWatchDirs)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestPlanFlagConflict(t *testing.T) {
	// run() installs the default config into the home folder, so keep it away from the real one
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the home folder on Windows

	t.Run("returns_error_when_plan_and_planfile_both_set", func(t *testing.T) {
		o := opts{
			PlanDescription: "add caching",
			PlanFile:        "docs/plans/some-plan.md",
		}
		err := run(t.Context(), o)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--plan flag conflicts")
	})

	t.Run("no_error_when_only_plan_flag_set", func(t *testing.T) {
		// this test will fail at a later point (missing git repo etc), but not at validation
		o := opts{PlanDescription: "add caching"}
		err := run(t.Context(), o)
		// should fail at git repo check, not at validation
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "--plan flag conflicts")
	})

	t.Run("no_error_when_only_planfile_set", func(t *testing.T) {
		// this test will fail at a later point (file not found etc), but not at validation
		o := opts{PlanFile: "nonexistent-plan.md"}
		err := run(t.Context(), o)
		// should fail at git repo check, not at validation
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "--plan flag conflicts")
	})
}

func TestPlanModeIntegration(t *testing.T) {
	t.Run("plan_mode_requires_git_repo", func(t *testing.T) {
		// skip if configured claude command is not installed
		skipIfClaudeNotAvailable(t)

		// run from a non-git directory
		tmpDir := t.TempDir()
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(tmpDir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		o := opts{PlanDescription: "add caching feature", ConfigDir: t.TempDir()}
		err = run(t.Context(), o)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no .git directory")
	})

	t.Run("plan_mode_runs_from_git_repo", func(t *testing.T) {
		// create a test git repo
		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// run in plan mode - will fail at claude execution but should pass validation and setup
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // cancel immediately to stop execution

		o := opts{PlanDescription: "add caching feature", MaxIterations: 1, ConfigDir: t.TempDir()}
		err = run(ctx, o)

		// should fail with context canceled, not validation errors
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "--plan flag conflicts")
		assert.NotContains(t, err.Error(), "no .git directory")
	})

	t.Run("plan_mode_progress_file_naming", func(t *testing.T) {
		// skip if configured claude command is not installed
		skipIfClaudeNotAvailable(t)

		// test that progress filename is generated correctly for plan mode
		// the actual file creation is tested by the integration test with real runner

		// verify progress filename function handles plan mode correctly
		// note: progressFilename is not exported, but progress.Config with PlanDescription
		// is used in runPlanMode - this test verifies the wiring is correct by checking
		// that the run() routes to runPlanMode without validation errors
		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create docs/plans directory to avoid config loading errors
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))

		// run with immediate cancel - should fail at executor, not validation
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		o := opts{PlanDescription: "test plan description", MaxIterations: 1, ConfigDir: t.TempDir()}
		err = run(ctx, o)

		// error should be from plan creation (context canceled), not from config or validation
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plan creation")
	})
}

func TestAutoPlanModeDetection(t *testing.T) {
	t.Run("feature_branch_with_no_plans_still_errors", func(t *testing.T) {
		// skip if configured claude command is not installed
		skipIfClaudeNotAvailable(t)

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create empty plans dir
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))

		// create and switch to a feature branch
		gitSvc, err := git.NewService(".", testColors().Info())
		require.NoError(t, err)
		require.NoError(t, gitSvc.CreateBranch("feature-test"))

		// run without arguments - should error because we're on feature branch
		o := opts{MaxIterations: 1, ConfigDir: t.TempDir()}
		err = run(t.Context(), o)
		require.Error(t, err)
		// should still get the no plans found error, not auto-plan-mode
		assert.ErrorIs(t, err, plan.ErrNoPlansFound, "should return ErrNoPlansFound on feature branch")
	})

	t.Run("review_mode_skips_auto_plan_mode", func(t *testing.T) {
		// skip if configured claude command is not installed
		skipIfClaudeNotAvailable(t)

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create empty plans dir
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))

		// run in review mode with canceled context - should not trigger auto-plan-mode
		// plan is optional in review mode, so it proceeds (then fails on canceled context)
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // cancel immediately to avoid actual execution

		o := opts{Review: true, MaxIterations: 1, ConfigDir: t.TempDir()}
		err = run(ctx, o)
		// error should be from context cancellation or runner, not "no plans found"
		// this verifies auto-plan-mode is skipped for --review flag
		require.Error(t, err)
		assert.NotErrorIs(t, err, plan.ErrNoPlansFound, "review mode should skip auto-plan-mode")
	})

	t.Run("codex_only_mode_skips_auto_plan_mode", func(t *testing.T) {
		// skip if configured claude command is not installed
		skipIfClaudeNotAvailable(t)

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create empty plans dir
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))

		// run in codex-only mode with canceled context - should not trigger auto-plan-mode
		// plan is optional in codex-only mode, so it proceeds (then fails on canceled context)
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // cancel immediately to avoid actual execution

		o := opts{CodexOnly: true, MaxIterations: 1, ConfigDir: t.TempDir()}
		err = run(ctx, o)
		// error should be from context cancellation or runner, not "no plans found"
		// this verifies auto-plan-mode is skipped for --codex-only flag
		require.Error(t, err)
		assert.NotErrorIs(t, err, plan.ErrNoPlansFound, "codex-only mode should skip auto-plan-mode")
	})

	t.Run("external_only_mode_skips_auto_plan_mode", func(t *testing.T) {
		// skip if configured claude command is not installed
		skipIfClaudeNotAvailable(t)

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create empty plans dir
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))

		// run in external-only mode with canceled context - should not trigger auto-plan-mode
		// plan is optional in external-only mode, so it proceeds (then fails on canceled context)
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // cancel immediately to avoid actual execution

		o := opts{ExternalOnly: true, MaxIterations: 1, ConfigDir: t.TempDir()}
		err = run(ctx, o)
		// error should be from context cancellation or runner, not "no plans found"
		// this verifies auto-plan-mode is skipped for --external-only flag
		require.Error(t, err)
		assert.NotErrorIs(t, err, plan.ErrNoPlansFound, "external-only mode should skip auto-plan-mode")
	})
}

func TestTryAutoPlanMode(t *testing.T) {
	newReq := func(t *testing.T, branch string) (executePlanRequest, *plan.Selector) {
		t.Helper()
		dir := setupTestRepo(t)
		gitSvc, err := git.NewService(dir, testColors().Info())
		require.NoError(t, err)
		if branch != "master" {
			require.NoError(t, gitSvc.CreateBranch(branch))
		}
		selector := plan.NewSelector(filepath.Join(dir, "docs", "plans"), testColors())
		req := executePlanRequest{GitSvc: gitSvc, DefaultBranch: "master", Colors: testColors()}
		return req, selector
	}

	t.Run("non_default_branch_refuses_with_reason", func(t *testing.T) {
		req, selector := newReq(t, "feature-x")
		handled, err := tryAutoPlanMode(t.Context(), plan.ErrNoPlansFound, opts{}, req, selector)
		assert.True(t, handled, "missing-plans error on feature branch is handled")
		require.Error(t, err)
		require.ErrorIs(t, err, plan.ErrNoPlansFound, "wrapped sentinel preserved for callers")
		assert.Contains(t, err.Error(), "default branch")
		assert.Contains(t, err.Error(), "feature-x")
		assert.Contains(t, err.Error(), "--plan")
	})

	t.Run("origin_prefixed_default_branch_is_normalized_for_display", func(t *testing.T) {
		req, selector := newReq(t, "master")
		req.DefaultBranch = "origin/main"
		handled, err := tryAutoPlanMode(t.Context(), plan.ErrNoPlansFound, opts{}, req, selector)
		assert.True(t, handled)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"main"`, "origin/ prefix stripped for display")
		assert.NotContains(t, err.Error(), "origin/main", "raw remote-tracking ref not shown to user")
	})

	t.Run("tasks_only_mode_refuses_with_reason", func(t *testing.T) {
		req, selector := newReq(t, "master")
		handled, err := tryAutoPlanMode(t.Context(), plan.ErrNoPlansFound, opts{TasksOnly: true}, req, selector)
		assert.True(t, handled)
		require.Error(t, err)
		require.ErrorIs(t, err, plan.ErrNoPlansFound)
		assert.Contains(t, err.Error(), "not available in this mode")
	})

	t.Run("unrelated_error_is_not_handled", func(t *testing.T) {
		req, selector := newReq(t, "master")
		handled, err := tryAutoPlanMode(t.Context(), errors.New("fzf not found"), opts{}, req, selector)
		assert.False(t, handled, "non-missing-plans error propagates to caller untouched")
		require.NoError(t, err)
	})

	t.Run("unset_default_branch_names_main_or_master", func(t *testing.T) {
		req, selector := newReq(t, "feature-x")
		req.DefaultBranch = ""
		handled, err := tryAutoPlanMode(t.Context(), plan.ErrNoPlansFound, opts{}, req, selector)
		assert.True(t, handled)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"main/master"`)
	})

	t.Run("branch_lookup_failure_refuses_with_reason", func(t *testing.T) {
		req, selector := newReq(t, "master")
		require.NoError(t, os.RemoveAll(filepath.Join(req.GitSvc.Root(), ".git")))
		handled, err := tryAutoPlanMode(t.Context(), plan.ErrNoPlansFound, opts{}, req, selector)
		assert.True(t, handled)
		require.Error(t, err)
		require.ErrorIs(t, err, plan.ErrNoPlansFound)
		assert.Contains(t, err.Error(), "failed to determine current branch")
	})

	t.Run("empty_description_cancels", func(t *testing.T) {
		req, selector := newReq(t, "master")
		setTestStdin(t, "")
		handled, err := tryAutoPlanMode(t.Context(), plan.ErrNoPlansFound, opts{}, req, selector)
		assert.True(t, handled)
		require.NoError(t, err)
	})

	t.Run("description_switches_to_plan_mode", func(t *testing.T) {
		req, selector := newReq(t, "master")
		t.Chdir(req.GitSvc.Root())
		blocker := filepath.Join(".ralphex", "progress", "progress-plan-add-caching.txt")
		require.NoError(t, os.MkdirAll(blocker, 0o750))
		setTestStdin(t, "add caching\n")
		handled, err := tryAutoPlanMode(t.Context(), plan.ErrNoPlansFound, opts{}, req, selector)
		assert.True(t, handled)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "progress-plan-add-caching.txt", "plan mode names its log after the typed description")
	})
}

func setTestStdin(t *testing.T, content string) {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	_, err = w.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	orig := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = orig
		_ = r.Close()
	})
}

func TestCheckClaudeDep(t *testing.T) {
	t.Run("uses_configured_command", func(t *testing.T) {
		cfg := &config.Config{ClaudeCommand: "nonexistent-command-12345"}
		err := checkClaudeDep(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nonexistent-command-12345")
	})

	t.Run("falls_back_to_claude_when_empty", func(t *testing.T) {
		// force PATH lookup to fail deterministically so the assertion runs on dev machines too
		t.Setenv("PATH", "")
		cfg := &config.Config{ClaudeCommand: ""}
		err := checkClaudeDep(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "claude")
	})
}

func TestCheckCodexDep(t *testing.T) {
	t.Run("uses_configured_command", func(t *testing.T) {
		cfg := &config.Config{CodexCommand: "nonexistent-codex-12345"}
		err := checkCodexDep(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nonexistent-codex-12345")
		assert.Contains(t, err.Error(), "not found in PATH")
	})

	t.Run("falls_back_to_codex_when_empty", func(t *testing.T) {
		// force PATH lookup to fail deterministically so the assertion runs on dev machines too
		t.Setenv("PATH", "")
		cfg := &config.Config{CodexCommand: ""}
		err := checkCodexDep(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "codex")
	})
}

func TestCreateRunner(t *testing.T) {
	t.Run("creates_runner_without_panic", func(t *testing.T) {
		tmpDir := t.TempDir()
		oldWd, wdErr := os.Getwd()
		require.NoError(t, wdErr)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { _ = os.Chdir(oldWd) })

		cfg := &config.Config{IterationDelayMs: 5000, TaskRetryCount: 3, CodexEnabled: false}
		o := opts{MaxIterations: 100, Debug: true, NoColor: true}

		colors := testColors()
		holder := &status.PhaseHolder{}
		log, err := progress.NewLogger(progress.Config{PlanFile: "", Mode: "full", Branch: "test", NoColor: true}, colors, holder)
		require.NoError(t, err)
		defer log.Close()

		req := executePlanRequest{PlanFile: "/path/to/plan.md", Mode: processor.ModeFull, Config: cfg, DefaultBranch: "master"}
		runner := createRunner(req, o, log, holder)
		assert.NotNil(t, runner)
	})

	t.Run("with_git_service_creates_runner_without_panic", func(t *testing.T) {
		dir := setupTestRepo(t)
		oldWd, wdErr := os.Getwd()
		require.NoError(t, wdErr)
		require.NoError(t, os.Chdir(dir))
		t.Cleanup(func() { _ = os.Chdir(oldWd) })

		gitSvc, err := git.NewService(dir, testColors().Info())
		require.NoError(t, err)
		holder := &status.PhaseHolder{}
		log, err := progress.NewLogger(progress.Config{Mode: "review", Branch: "master", NoColor: true}, testColors(), holder)
		require.NoError(t, err)
		defer log.Close()

		req := executePlanRequest{Mode: processor.ModeReview, Config: &config.Config{}, DefaultBranch: "master", GitSvc: gitSvc}
		runner := createRunner(req, opts{MaxIterations: 5}, log, holder)

		// createRunner cannot read the runner deps back, so this covers the wiring path for a run with a
		// git service. that the review phase uses the store is tested in pkg/processor and pkg/processor/phase.
		assert.NotNil(t, runner)
	})

	t.Run("codex_only_mode_creates_runner_without_panic", func(t *testing.T) {
		tmpDir := t.TempDir()
		oldWd, wdErr := os.Getwd()
		require.NoError(t, wdErr)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { _ = os.Chdir(oldWd) })

		cfg := &config.Config{CodexEnabled: false} // explicitly disabled in config
		o := opts{MaxIterations: 50}

		colors := testColors()
		holder := &status.PhaseHolder{}
		log, err := progress.NewLogger(progress.Config{PlanFile: "", Mode: "codex", Branch: "test", NoColor: true}, colors, holder)
		require.NoError(t, err)
		defer log.Close()

		// tests that codex-only mode code path runs without panic
		req := executePlanRequest{Mode: processor.ModeCodexOnly, Config: cfg, DefaultBranch: "main"}
		runner := createRunner(req, o, log, holder)
		assert.NotNil(t, runner)
	})

	t.Run("max_external_iterations_cli_overrides_config", func(t *testing.T) {
		tmpDir := t.TempDir()
		oldWd, wdErr := os.Getwd()
		require.NoError(t, wdErr)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { _ = os.Chdir(oldWd) })

		cfg := &config.Config{MaxExternalIterations: 10}       // config says 10
		o := opts{MaxIterations: 50, MaxExternalIterations: 5} // CLI says 5

		colors := testColors()
		holder := &status.PhaseHolder{}
		log, err := progress.NewLogger(progress.Config{Mode: "full", Branch: "test", NoColor: true}, colors, holder)
		require.NoError(t, err)
		defer log.Close()

		// verify the resolution logic: CLI=5 should win over config=10
		// the resolve logic: maxExtIter = config(10), then CLI > 0 so maxExtIter = 5
		req := executePlanRequest{Mode: processor.ModeFull, Config: cfg, DefaultBranch: "main"}
		runner := createRunner(req, o, log, holder)
		assert.NotNil(t, runner)
		// can't inspect Runner.cfg directly, but the wiring code is exercised
		// behavioral verification is in runner_test.go (TestRunner_MaxExternalIterations_ExplicitLimit)
	})

	t.Run("review_patience_cli_overrides_config", func(t *testing.T) {
		tmpDir := t.TempDir()
		oldWd, wdErr := os.Getwd()
		require.NoError(t, wdErr)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { _ = os.Chdir(oldWd) })

		cfg := &config.Config{ReviewPatience: 5}        // config says 5
		o := opts{MaxIterations: 50, ReviewPatience: 3} // CLI says 3

		colors := testColors()
		holder := &status.PhaseHolder{}
		log, err := progress.NewLogger(progress.Config{Mode: "full", Branch: "test", NoColor: true}, colors, holder)
		require.NoError(t, err)
		defer log.Close()

		// verify the resolution logic: CLI=3 should win over config=5
		req := executePlanRequest{Mode: processor.ModeFull, Config: cfg, DefaultBranch: "main"}
		runner := createRunner(req, o, log, holder)
		assert.NotNil(t, runner)
		// behavioral verification is in runner_test.go
	})
}

// createRunner wires the phases store beside the progress file, so a finished phase is recorded and a
// restarted run can skip it. the runner deps are not readable from here, so the test runs a review-only
// pipeline against a stub claude that ends every review at once, and reads the phases file back.
func TestCreateRunner_RecordsFinishedPhases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub claude is a shell script")
	}
	dir := setupTestRepo(t)
	t.Chdir(dir)
	stub := filepath.Join(t.TempDir(), "claude-stub.sh")
	script := "#!/bin/sh\ncat >/dev/null\n" +
		`echo '{"type":"content_block_delta","delta":{"type":"text_delta","text":"<<<RALPHEX:REVIEW_DONE>>>"}}'` + "\n"
	require.NoError(t, os.WriteFile(stub, []byte(script), 0o700)) //nolint:gosec // test stub must be executable

	gitSvc, err := git.NewService(dir, testColors().Info())
	require.NoError(t, err)
	holder := &status.PhaseHolder{}
	log, err := progress.NewLogger(progress.Config{Mode: "review", Branch: "master", NoColor: true}, testColors(), holder)
	require.NoError(t, err)
	defer log.Close()

	req := executePlanRequest{
		Mode: processor.ModeReview, Config: &config.Config{ClaudeCommand: stub}, DefaultBranch: "master", BaseRef: "master", GitSvc: gitSvc,
	}
	runner := createRunner(req, opts{MaxIterations: 5}, log, holder)
	require.NoError(t, runner.Run(t.Context()))

	phases, ok, err := sessionrec.NewPhasesStore(log.Path()).Read()
	require.NoError(t, err)
	require.True(t, ok, "createRunner must wire the phases store")
	names := make([]string, 0, len(phases.Entries))
	for _, entry := range phases.Entries {
		names = append(names, entry.Name)
	}
	assert.Equal(t, []string{"first-review", "review-loop"}, names)
}

func TestResolveDefaultBranch(t *testing.T) {
	tests := []struct {
		name         string
		cliRef       string
		configBranch string
		autoDetect   string
		expected     string
	}{
		{name: "cli_flag_wins", cliRef: "abc1234", configBranch: "develop", autoDetect: "main", expected: "abc1234"},
		{name: "config_when_no_flag", cliRef: "", configBranch: "develop", autoDetect: "main", expected: "develop"},
		{name: "auto_detect_when_nothing_set", cliRef: "", configBranch: "", autoDetect: "main", expected: "main"},
		{name: "cli_flag_commit_hash", cliRef: "deadbeef", configBranch: "", autoDetect: "master", expected: "deadbeef"},
		{name: "all_empty", cliRef: "", configBranch: "", autoDetect: "", expected: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := resolveDefaultBranch(tc.cliRef, tc.configBranch, tc.autoDetect)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestResolveMaxIterations(t *testing.T) {
	tests := []struct {
		name     string
		cliValue int
		cfg      *config.Config
		expected int
	}{
		{name: "cli_explicitly_set", cliValue: 25, cfg: &config.Config{MaxIterations: 100, MaxIterationsSet: true}, expected: 25},
		{name: "cli_explicitly_50", cliValue: 50, cfg: &config.Config{MaxIterations: 30, MaxIterationsSet: true}, expected: 50},
		{name: "config_when_cli_not_set", cliValue: 0, cfg: &config.Config{MaxIterations: 100, MaxIterationsSet: true}, expected: 100},
		{name: "default_when_nothing_set", cliValue: 0, cfg: &config.Config{}, expected: 50},
		{name: "cli_value_no_config", cliValue: 10, cfg: &config.Config{}, expected: 10},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := resolveMaxIterations(tc.cliValue, tc.cfg)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestSkipFinalizeFlag(t *testing.T) {
	t.Run("skip_finalize_disables_in_runner", func(t *testing.T) {
		tmpDir := t.TempDir()
		oldWd, wdErr := os.Getwd()
		require.NoError(t, wdErr)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { _ = os.Chdir(oldWd) })

		cfg := &config.Config{FinalizeEnabled: true}
		o := opts{SkipFinalize: true, MaxIterations: 50}

		// apply the same override as run() does
		if o.SkipFinalize {
			cfg.FinalizeEnabled = false
		}

		colors := testColors()
		holder := &status.PhaseHolder{}
		log, err := progress.NewLogger(progress.Config{Mode: "full", Branch: "test", NoColor: true}, colors, holder)
		require.NoError(t, err)
		defer log.Close()

		// verify createRunner receives the overridden config
		req := executePlanRequest{Mode: processor.ModeFull, Config: cfg, DefaultBranch: "main"}
		runner := createRunner(req, o, log, holder)
		assert.NotNil(t, runner)
		assert.False(t, cfg.FinalizeEnabled, "skip-finalize should override config")
	})

	t.Run("no_skip_finalize_preserves_config", func(t *testing.T) {
		cfg := &config.Config{FinalizeEnabled: true}
		o := opts{SkipFinalize: false}
		if o.SkipFinalize {
			cfg.FinalizeEnabled = false
		}
		assert.True(t, cfg.FinalizeEnabled, "config should be preserved when skip-finalize not set")
	})
}

func TestPreserveAnthropicAPIKeyFlag(t *testing.T) {
	t.Run("flag enables when config disabled", func(t *testing.T) {
		cfg := &config.Config{PreserveAnthropicAPIKey: false}
		o := parseTestOpts(t, "--preserve-anthropic-api-key")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.True(t, cfg.PreserveAnthropicAPIKey, "CLI flag should enable preserve in config")
	})

	t.Run("absent flag preserves config true", func(t *testing.T) {
		cfg := &config.Config{PreserveAnthropicAPIKey: true}
		o := parseTestOpts(t)

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.True(t, cfg.PreserveAnthropicAPIKey, "config-set true should be preserved when flag absent")
	})

	t.Run("absent flag preserves config false", func(t *testing.T) {
		cfg := &config.Config{PreserveAnthropicAPIKey: false}
		o := parseTestOpts(t)

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.False(t, cfg.PreserveAnthropicAPIKey)
	})
}

func TestProviderOverrideFlags(t *testing.T) {
	t.Run("claude_command_overrides_config", func(t *testing.T) {
		cfg := &config.Config{ClaudeCommand: "configured-claude"}
		// avoid leading '/' in the value: go-flags treats '/...' as a flag on Windows
		// (cmd-style flag prefix) and rejects it as a missing argument.
		o := parseTestOpts(t, "--claude-command", "tmp/run-claude")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Equal(t, "tmp/run-claude", cfg.ClaudeCommand)
	})

	t.Run("claude_args_overrides_config", func(t *testing.T) {
		cfg := &config.Config{ClaudeArgs: "--configured"}
		o := parseTestOpts(t, "--claude-args=--wrapper --stream")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Equal(t, "--wrapper --stream", cfg.ClaudeArgs)
	})

	t.Run("empty_claude_args_clears_config", func(t *testing.T) {
		cfg := &config.Config{ClaudeArgs: "--configured --args"}
		o := parseTestOpts(t, "--claude-args=")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Empty(t, cfg.ClaudeArgs)
		assert.True(t, cfg.ClaudeArgsSet)
	})

	t.Run("external_review_tool_overrides_config", func(t *testing.T) {
		cfg := &config.Config{ExternalReviewTool: "codex"}
		o := parseTestOpts(t, "--external-review-tool", "custom")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Equal(t, "custom", cfg.ExternalReviewTool)
	})

	t.Run("custom_review_script_overrides_config", func(t *testing.T) {
		cfg := &config.Config{CustomReviewScript: "/configured/review.sh"}
		// avoid leading '/' in the value: go-flags treats '/...' as a flag on Windows.
		o := parseTestOpts(t, "--custom-review-script", "tmp/review.sh")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Equal(t, "tmp/review.sh", cfg.CustomReviewScript)
	})

	t.Run("external_review_tool_cli_override_does_not_mutate_codex_enabled", func(t *testing.T) {
		// CLI explicitness is plumbed to the runner via ExternalReviewToolSet,
		// so applyCLIOverrides no longer needs to flip CodexEnabled.
		cfg := &config.Config{
			CodexEnabled:       false,
			CodexEnabledSet:    true,
			ExternalReviewTool: "none",
		}
		o := parseTestOpts(t, "--external-review-tool", "custom")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Equal(t, "custom", cfg.ExternalReviewTool)
		assert.False(t, cfg.CodexEnabled)
		assert.True(t, cfg.CodexEnabledSet)
	})

	t.Run("external_review_tool_none_keeps_review_disabled", func(t *testing.T) {
		cfg := &config.Config{CodexEnabled: false, CodexEnabledSet: true, ExternalReviewTool: "codex"}
		o := parseTestOpts(t, "--external-review-tool", "none")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Equal(t, "none", cfg.ExternalReviewTool)
		assert.False(t, cfg.CodexEnabled)
		assert.True(t, cfg.CodexEnabledSet)
	})
}

func TestRunAppliesClaudeCommandOverrideBeforeDependencyCheck(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := filepath.Join(tmpDir, "config")
	require.NoError(t, os.MkdirAll(cfgDir, 0o750))

	missingCommand := "missing-ralphex-claude-command"
	configData := []byte("claude_command = " + missingCommand + "\n")
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config"), configData, 0o600))

	// on Windows exec.LookPath only recognizes files with extensions in PATHEXT
	// (.exe/.cmd/.bat/...), so a shell-script shebang isn't enough — write a .cmd.
	fakeClaude := filepath.Join(tmpDir, "fake-claude")
	if runtime.GOOS == "windows" {
		fakeClaude += ".cmd"
		writeExecutable(t, fakeClaude, "@echo off\r\nexit /b 0\r\n")
	} else {
		writeExecutable(t, fakeClaude, "#!/bin/sh\nexit 0\n")
	}

	workDir := filepath.Join(tmpDir, "work")
	require.NoError(t, os.MkdirAll(workDir, 0o750))
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(workDir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	o := parseTestOpts(t, "--config-dir", cfgDir, "--claude-command", fakeClaude)

	err = run(t.Context(), o)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "must run from repository root")
	assert.NotContains(t, err.Error(), missingCommand)
}

func TestWaitFlag(t *testing.T) {
	t.Run("wait_cli_overrides_config", func(t *testing.T) {
		cfg := &config.Config{WaitOnLimit: 10 * time.Minute, WaitOnLimitSet: true}
		o := opts{Wait: 2 * time.Hour}
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 2*time.Hour, cfg.WaitOnLimit)
		assert.True(t, cfg.WaitOnLimitSet)
	})

	t.Run("wait_zero_preserves_config", func(t *testing.T) {
		cfg := &config.Config{WaitOnLimit: 30 * time.Minute, WaitOnLimitSet: true}
		o := opts{Wait: 0} // not set
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 30*time.Minute, cfg.WaitOnLimit, "config value should be preserved when CLI not set")
		assert.True(t, cfg.WaitOnLimitSet)
	})

	t.Run("wait_cli_sets_unset_config", func(t *testing.T) {
		cfg := &config.Config{} // wait_on_limit not set
		o := opts{Wait: 1 * time.Hour}
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 1*time.Hour, cfg.WaitOnLimit)
		assert.True(t, cfg.WaitOnLimitSet)
	})
}

func TestSessionTimeoutFlag(t *testing.T) {
	t.Run("cli_overrides_config", func(t *testing.T) {
		cfg := &config.Config{SessionTimeout: 10 * time.Minute, SessionTimeoutSet: true}
		o := opts{SessionTimeout: 2 * time.Hour}
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 2*time.Hour, cfg.SessionTimeout)
		assert.True(t, cfg.SessionTimeoutSet)
	})

	t.Run("zero_preserves_config", func(t *testing.T) {
		cfg := &config.Config{SessionTimeout: 30 * time.Minute, SessionTimeoutSet: true}
		o := opts{SessionTimeout: 0} // not set
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 30*time.Minute, cfg.SessionTimeout, "config value should be preserved when CLI not set")
		assert.True(t, cfg.SessionTimeoutSet)
	})

	t.Run("cli_sets_unset_config", func(t *testing.T) {
		cfg := &config.Config{} // session_timeout not set
		o := opts{SessionTimeout: 1 * time.Hour}
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 1*time.Hour, cfg.SessionTimeout)
		assert.True(t, cfg.SessionTimeoutSet)
	})
}

func TestIdleTimeoutFlag(t *testing.T) {
	t.Run("cli_overrides_config", func(t *testing.T) {
		cfg := &config.Config{IdleTimeout: 10 * time.Minute, IdleTimeoutSet: true}
		o := opts{IdleTimeout: 5 * time.Minute}
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 5*time.Minute, cfg.IdleTimeout)
		assert.True(t, cfg.IdleTimeoutSet)
	})

	t.Run("zero_preserves_config", func(t *testing.T) {
		cfg := &config.Config{IdleTimeout: 10 * time.Minute, IdleTimeoutSet: true}
		o := opts{IdleTimeout: 0} // not set
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 10*time.Minute, cfg.IdleTimeout, "config value should be preserved when CLI not set")
		assert.True(t, cfg.IdleTimeoutSet)
	})

	t.Run("cli_sets_unset_config", func(t *testing.T) {
		cfg := &config.Config{} // idle_timeout not set
		o := opts{IdleTimeout: 5 * time.Minute}
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, 5*time.Minute, cfg.IdleTimeout)
		assert.True(t, cfg.IdleTimeoutSet)
	})
}

func TestExplicitZeroOverridesConfig(t *testing.T) {
	// verify that --flag 0 on the command line overrides a non-zero config value.
	// uses markFlagsSet with a real go-flags parser to populate the *Set bools.
	makeOpts := func(flagName string) opts {
		var o opts
		p := flags.NewParser(&o, flags.Default)
		_, err := p.ParseArgs([]string{"--" + flagName, "0"})
		require.NoError(t, err)
		o.markFlagsSet(p)
		return o
	}

	t.Run("idle_timeout_zero_overrides_config", func(t *testing.T) {
		cfg := &config.Config{IdleTimeout: 5 * time.Minute, IdleTimeoutSet: true}
		o := makeOpts("idle-timeout")
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, time.Duration(0), cfg.IdleTimeout)
		assert.True(t, cfg.IdleTimeoutSet)
	})

	t.Run("session_timeout_zero_overrides_config", func(t *testing.T) {
		cfg := &config.Config{SessionTimeout: 30 * time.Minute, SessionTimeoutSet: true}
		o := makeOpts("session-timeout")
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, time.Duration(0), cfg.SessionTimeout)
		assert.True(t, cfg.SessionTimeoutSet)
	})

	t.Run("wait_zero_overrides_config", func(t *testing.T) {
		cfg := &config.Config{WaitOnLimit: 1 * time.Hour, WaitOnLimitSet: true}
		o := makeOpts("wait")
		require.NoError(t, applyCLIOverrides(o, cfg))
		assert.Equal(t, time.Duration(0), cfg.WaitOnLimit)
		assert.True(t, cfg.WaitOnLimitSet)
	})
}

func TestGetCurrentBranch(t *testing.T) {
	t.Run("returns_branch_name", func(t *testing.T) {
		dir := setupTestRepo(t)
		gitSvc, err := git.NewService(dir, testColors().Info())
		require.NoError(t, err)

		branch := getCurrentBranch(gitSvc)
		assert.Equal(t, "master", branch)
	})

	t.Run("returns_unknown_on_error", func(t *testing.T) {
		// create a repo but then break it by removing .git
		dir := setupTestRepo(t)
		gitSvc, err := git.NewService(dir, testColors().Info())
		require.NoError(t, err)

		// close and remove git dir to simulate error
		require.NoError(t, os.RemoveAll(filepath.Join(dir, ".git")))

		// getCurrentBranch should return "unknown" on error
		branch := getCurrentBranch(gitSvc)
		assert.Equal(t, "unknown", branch)
	})
}

func TestValidateFlags(t *testing.T) {
	tests := []struct {
		name    string
		opts    opts
		wantErr bool
		errMsg  string
	}{
		{name: "no_flags_is_valid", opts: opts{}, wantErr: false},
		{name: "plan_flag_only_is_valid", opts: opts{PlanDescription: "add feature"}, wantErr: false},
		{name: "plan_file_only_is_valid", opts: opts{PlanFile: "docs/plans/test.md"}, wantErr: false},
		{name: "both_plan_and_planfile_conflicts", opts: opts{PlanDescription: "add feature", PlanFile: "docs/plans/test.md"}, wantErr: true, errMsg: "conflicts"},
		{name: "negative_wait_is_invalid", opts: opts{Wait: -30 * time.Minute}, wantErr: true, errMsg: "non-negative"},
		{name: "positive_wait_is_valid", opts: opts{Wait: time.Hour}, wantErr: false},
		{name: "zero_wait_is_valid", opts: opts{Wait: 0}, wantErr: false},
		{name: "negative_session_timeout_is_invalid", opts: opts{SessionTimeout: -10 * time.Minute}, wantErr: true, errMsg: "non-negative"},
		{name: "positive_session_timeout_is_valid", opts: opts{SessionTimeout: 30 * time.Minute}, wantErr: false},
		{name: "zero_session_timeout_is_valid", opts: opts{SessionTimeout: 0}, wantErr: false},
		{name: "negative_idle_timeout_is_invalid", opts: opts{IdleTimeout: -5 * time.Minute}, wantErr: true, errMsg: "non-negative"},
		{name: "positive_idle_timeout_is_valid", opts: opts{IdleTimeout: 5 * time.Minute}, wantErr: false},
		{name: "zero_idle_timeout_is_valid", opts: opts{IdleTimeout: 0}, wantErr: false},
		{name: "codex_alone_is_valid", opts: opts{Codex: true}, wantErr: false},
		{name: "codex_with_pass_claude_md_is_valid", opts: opts{Codex: true, PassClaudeMd: true}, wantErr: false},
		// the --codex / --external-only / --codex-only / --external-review-tool / --pass-claude-md
		// mutex checks moved to applyCodexOverrides so config-file executor=codex is also enforced;
		// validateFlags accepts those combos at CLI parse time and the post-merge gate rejects them.
		{name: "codex_with_external_only_accepted_at_cli_stage", opts: opts{Codex: true, ExternalOnly: true}, wantErr: false},
		{name: "codex_with_codex_only_accepted_at_cli_stage", opts: opts{Codex: true, CodexOnly: true}, wantErr: false},
		{name: "pass_claude_md_without_codex_is_valid_at_cli_stage", opts: opts{PassClaudeMd: true}, wantErr: false},
		{name: "plan_review_alone_is_valid", opts: opts{PlanReview: true}, wantErr: false},
		{name: "plan_review_with_plan_file_is_valid", opts: opts{PlanReview: true, PlanFile: "docs/plans/x.md"}, wantErr: false},
		{name: "plan_review_conflicts_with_plan", opts: opts{PlanReview: true, PlanDescription: "x"}, wantErr: true, errMsg: "--plan-review flag conflicts with --plan"},
		{name: "plan_review_conflicts_with_review", opts: opts{PlanReview: true, Review: true}, wantErr: true, errMsg: "conflicts with --review"},
		{name: "plan_review_conflicts_with_external_only", opts: opts{PlanReview: true, ExternalOnly: true}, wantErr: true, errMsg: "conflicts with --external-only"},
		{name: "plan_review_conflicts_with_codex_only", opts: opts{PlanReview: true, CodexOnly: true}, wantErr: true, errMsg: "conflicts with --codex-only"},
		{name: "plan_review_conflicts_with_tasks_only", opts: opts{PlanReview: true, TasksOnly: true}, wantErr: true, errMsg: "conflicts with --tasks-only"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateFlags(tc.opts)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.errMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestApplyCodexOverrides_PostMergeMutexChecks(t *testing.T) {
	// the --codex / --external-only / --codex-only / --external-review-tool / --pass-claude-md
	// mutex gate runs in applyCodexOverrides after config merge, so the same CLI flag
	// is rejected whether the codex executor comes from --codex on the CLI or from
	// executor=codex in the config file.
	t.Run("cli_codex_plus_external_only_rejected", func(t *testing.T) {
		cfg := &config.Config{}
		o := parseTestOpts(t, "--codex", "--external-only")
		var warnBuf bytes.Buffer
		err := applyCodexOverrides(o, cfg, &warnBuf)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--external-only is incompatible with codex executor")
	})

	t.Run("config_executor_codex_plus_cli_external_only_rejected", func(t *testing.T) {
		// MAJOR finding 1: executor=codex from config + --external-only on CLI must be rejected.
		cfg := &config.Config{Executor: config.ExecutorCodex}
		o := parseTestOpts(t, "--external-only")
		var warnBuf bytes.Buffer
		err := applyCodexOverrides(o, cfg, &warnBuf)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--external-only is incompatible with codex executor")
	})

	t.Run("config_executor_codex_plus_cli_codex_only_rejected", func(t *testing.T) {
		cfg := &config.Config{Executor: config.ExecutorCodex}
		o := parseTestOpts(t, "--codex-only")
		var warnBuf bytes.Buffer
		err := applyCodexOverrides(o, cfg, &warnBuf)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--codex-only is incompatible with codex executor")
	})

	t.Run("cli_codex_plus_external_review_tool_codex_rejected", func(t *testing.T) {
		cfg := &config.Config{}
		o := parseTestOpts(t, "--codex", "--external-review-tool", "codex")
		var warnBuf bytes.Buffer
		err := applyCodexOverrides(o, cfg, &warnBuf)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--external-review-tool is incompatible with codex executor")
	})

	t.Run("cli_codex_plus_external_review_tool_custom_rejected", func(t *testing.T) {
		cfg := &config.Config{}
		o := parseTestOpts(t, "--codex", "--external-review-tool", "custom")
		var warnBuf bytes.Buffer
		err := applyCodexOverrides(o, cfg, &warnBuf)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--external-review-tool is incompatible with codex executor")
	})

	t.Run("config_executor_codex_plus_cli_external_review_tool_custom_rejected", func(t *testing.T) {
		cfg := &config.Config{Executor: config.ExecutorCodex}
		o := parseTestOpts(t, "--external-review-tool", "custom")
		var warnBuf bytes.Buffer
		err := applyCodexOverrides(o, cfg, &warnBuf)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--external-review-tool is incompatible with codex executor")
	})

	t.Run("cli_codex_plus_external_review_tool_none_allowed", func(t *testing.T) {
		cfg := &config.Config{}
		o := parseTestOpts(t, "--codex", "--external-review-tool", "none")
		var warnBuf bytes.Buffer
		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))
		assert.Equal(t, "none", cfg.ExternalReviewTool)
	})

	t.Run("config_executor_codex_plus_cli_external_review_tool_none_allowed", func(t *testing.T) {
		cfg := &config.Config{Executor: config.ExecutorCodex}
		o := parseTestOpts(t, "--external-review-tool", "none")
		var warnBuf bytes.Buffer
		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))
		assert.Equal(t, "none", cfg.ExternalReviewTool)
	})

	t.Run("non_codex_executor_does_not_reject_external_only", func(t *testing.T) {
		// when executor is not codex, --external-only is fine; the codex mutex gate
		// must not over-reach.
		cfg := &config.Config{}
		o := parseTestOpts(t, "--external-only")
		var warnBuf bytes.Buffer
		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))
	})
}

func TestCodexFlag_ApplyCLIOverrides(t *testing.T) {
	t.Run("codex_flag_sets_executor_and_forces_external_review_none", func(t *testing.T) {
		cfg := &config.Config{ExternalReviewTool: "codex"}
		o := parseTestOpts(t, "--codex")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Equal(t, config.ExecutorCodex, cfg.Executor)
		assert.Equal(t, "none", cfg.ExternalReviewTool)
	})

	t.Run("pass_claude_md_flag_sets_pass_claude_md", func(t *testing.T) {
		cfg := &config.Config{}
		o := parseTestOpts(t, "--codex", "--pass-claude-md")

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.True(t, cfg.PassClaudeMd)
	})

	t.Run("absent_codex_flag_does_not_touch_executor", func(t *testing.T) {
		cfg := &config.Config{Executor: "", ExternalReviewTool: "codex"}
		o := parseTestOpts(t)

		require.NoError(t, applyCLIOverrides(o, cfg))

		assert.Empty(t, cfg.Executor)
		assert.Equal(t, "codex", cfg.ExternalReviewTool)
	})

	t.Run("config_executor_codex_user_set_external_review_tool_warns", func(t *testing.T) {
		// user explicitly set external_review_tool in their config — warn that it's being
		// overridden to "none" because of executor=codex.
		cfg := &config.Config{Executor: config.ExecutorCodex, ExternalReviewTool: "codex", ExternalReviewToolSet: true}
		o := parseTestOpts(t)
		var warnBuf bytes.Buffer

		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))

		assert.Equal(t, "none", cfg.ExternalReviewTool)
		assert.Contains(t, warnBuf.String(), "executor=codex")
		assert.Contains(t, warnBuf.String(), "overridden to")
	})

	t.Run("config_executor_codex_embedded_default_does_not_warn", func(t *testing.T) {
		// user did NOT set external_review_tool — the value is just the embedded default.
		// no warning should fire (this was the spurious-warning bug on vanilla --codex runs).
		cfg := &config.Config{Executor: config.ExecutorCodex, ExternalReviewTool: "codex", ExternalReviewToolSet: false}
		o := parseTestOpts(t)
		var warnBuf bytes.Buffer

		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))

		assert.Equal(t, "none", cfg.ExternalReviewTool)
		assert.Empty(t, warnBuf.String(), "no warning expected when external_review_tool is from embedded default")
	})

	t.Run("config_executor_codex_with_external_review_none_no_warning", func(t *testing.T) {
		cfg := &config.Config{Executor: config.ExecutorCodex, ExternalReviewTool: "none", ExternalReviewToolSet: true}
		o := parseTestOpts(t)
		var warnBuf bytes.Buffer

		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))

		assert.Equal(t, "none", cfg.ExternalReviewTool)
		assert.Empty(t, warnBuf.String())
	})

	t.Run("cli_external_review_tool_explicit_does_not_emit_warning", func(t *testing.T) {
		// validateFlags now accepts --codex with --external-review-tool=none at the CLI
		// stage (see TestValidateFlags), so applyCodexOverrides runs after it. this guards
		// the no-warning branch: a user explicitly setting the flag to "none" should not
		// see the codex-override warning.
		cfg := &config.Config{Executor: config.ExecutorCodex, ExternalReviewTool: "none"}
		o := parseTestOpts(t, "--external-review-tool", "none")
		var warnBuf bytes.Buffer

		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))

		assert.Equal(t, "none", cfg.ExternalReviewTool)
		assert.Empty(t, warnBuf.String())
	})

	t.Run("config_executor_codex_plus_cli_pass_claude_md_succeeds", func(t *testing.T) {
		// post-merge gate: --pass-claude-md is acceptable when executor=codex
		// comes from config file, even without --codex on the CLI.
		cfg := &config.Config{Executor: config.ExecutorCodex, ExternalReviewTool: "none"}
		o := parseTestOpts(t, "--pass-claude-md")
		var warnBuf bytes.Buffer

		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))

		assert.True(t, cfg.PassClaudeMd)
		assert.Equal(t, config.ExecutorCodex, cfg.Executor)
		assert.Empty(t, warnBuf.String())
	})

	t.Run("cli_pass_claude_md_without_any_codex_fails_post_merge", func(t *testing.T) {
		// post-merge gate: --pass-claude-md without codex executor (neither CLI nor config)
		// is rejected with a clear error message.
		cfg := &config.Config{Executor: "", ExternalReviewTool: "none"}
		o := parseTestOpts(t, "--pass-claude-md")
		var warnBuf bytes.Buffer

		err := applyCodexOverrides(o, cfg, &warnBuf)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--pass-claude-md requires --codex")
		assert.Contains(t, err.Error(), "executor = codex in config")
	})

	t.Run("cli_codex_plus_pass_claude_md_succeeds_post_merge", func(t *testing.T) {
		// redundant but valid: both flags on CLI.
		cfg := &config.Config{Executor: "", ExternalReviewTool: "none"}
		o := parseTestOpts(t, "--codex", "--pass-claude-md")
		var warnBuf bytes.Buffer

		require.NoError(t, applyCodexOverrides(o, cfg, &warnBuf))

		assert.True(t, cfg.PassClaudeMd)
		assert.Equal(t, config.ExecutorCodex, cfg.Executor)
	})
}

func TestResolveModelSpecs(t *testing.T) {
	t.Run("resolve_spec_prefers_cli", func(t *testing.T) {
		assert.Equal(t, "cli-model:high", resolveSpec("cli-model:high", "cfg-model:low"))
		assert.Equal(t, "cfg-model:low", resolveSpec("", "cfg-model:low"))
	})

	t.Run("plan_spec_precedence", func(t *testing.T) {
		cfg := &config.Config{PlanModel: "cfg-plan:medium", TaskModel: "cfg-task:low"}

		assert.Equal(t, "cli-plan:high", resolvePlanSpec(opts{PlanModel: "cli-plan:high", TaskModel: "cli-task:xhigh"}, cfg))
		assert.Equal(t, "cfg-plan:medium", resolvePlanSpec(opts{TaskModel: "cli-task:xhigh"}, cfg))
		assert.Equal(t, "cli-task:xhigh", resolvePlanSpec(opts{TaskModel: "cli-task:xhigh"}, &config.Config{TaskModel: "cfg-task:low"}))
		assert.Equal(t, "cfg-task:low", resolvePlanSpec(opts{}, &config.Config{TaskModel: "cfg-task:low"}))
	})

	t.Run("review_spec_precedence", func(t *testing.T) {
		cfg := &config.Config{ReviewModel: "cfg-review:medium", TaskModel: "cfg-task:low"}

		assert.Equal(t, "cli-review:high", resolveReviewSpec(opts{ReviewModel: "cli-review:high", TaskModel: "cli-task:xhigh"}, cfg))
		assert.Equal(t, "cfg-review:medium", resolveReviewSpec(opts{TaskModel: "cli-task:xhigh"}, cfg))
		assert.Equal(t, "cli-task:xhigh", resolveReviewSpec(opts{TaskModel: "cli-task:xhigh"}, &config.Config{TaskModel: "cfg-task:low"}))
		assert.Equal(t, "cfg-task:low", resolveReviewSpec(opts{}, &config.Config{TaskModel: "cfg-task:low"}))
	})
}

func TestRunHeaderParams(t *testing.T) {
	t.Run("nil config returns empty params", func(t *testing.T) {
		got := runHeaderParams(opts{}, nil, processor.ModeFull)
		assert.Equal(t, progress.RunParams{}, got)
	})

	t.Run("nothing set returns empty params", func(t *testing.T) {
		got := runHeaderParams(parseTestOpts(t), &config.Config{}, processor.ModeFull)
		assert.Equal(t, progress.RunParams{}, got)
	})

	t.Run("cli task and review models", func(t *testing.T) {
		got := runHeaderParams(parseTestOpts(t, "--task-model", "opus:high", "--review-model", "sonnet:low"), &config.Config{}, processor.ModeFull)
		assert.Equal(t, progress.RunParams{TaskModel: "opus:high", ReviewModel: "sonnet:low"}, got)
	})

	t.Run("cli flags override config values", func(t *testing.T) {
		cfg := &config.Config{TaskModel: "sonnet", ReviewModel: "haiku"}
		got := runHeaderParams(parseTestOpts(t, "--task-model", "opus"), cfg, processor.ModeFull)
		assert.Equal(t, progress.RunParams{TaskModel: "opus", ReviewModel: "haiku"}, got)
	})

	t.Run("review model fallback to task is not recorded", func(t *testing.T) {
		got := runHeaderParams(parseTestOpts(t, "--task-model", "opus"), &config.Config{}, processor.ModeFull)
		assert.Equal(t, progress.RunParams{TaskModel: "opus"}, got, "review inherits task implicitly, no separate header line")
	})

	t.Run("codex executor recorded", func(t *testing.T) {
		cfg := &config.Config{Executor: config.ExecutorCodex}
		got := runHeaderParams(parseTestOpts(t, "--codex"), cfg, processor.ModeFull)
		assert.Equal(t, progress.RunParams{Executor: "codex"}, got)
	})

	t.Run("plan mode records effective plan model", func(t *testing.T) {
		got := runHeaderParams(parseTestOpts(t, "--plan-model", "opus:high"), &config.Config{}, processor.ModePlan)
		assert.Equal(t, progress.RunParams{PlanModel: "opus:high"}, got)
	})

	t.Run("plan mode falls back to task model", func(t *testing.T) {
		got := runHeaderParams(parseTestOpts(t, "--task-model", "opus"), &config.Config{}, processor.ModePlan)
		assert.Equal(t, progress.RunParams{PlanModel: "opus"}, got, "plan_model falls back to task_model by design")
	})
}

func TestCodexModelBanner(t *testing.T) {
	t.Run("task_model_sets_task_and_review", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexModelBanner(parseTestOpts(t, "--codex", "--task-model", "gpt-5.6"), cfg)

		assert.Equal(t, "gpt-5.6", got.taskModel)
		assert.Equal(t, "xhigh", got.taskEffort, "effort inherits config when spec has no effort part")
		assert.Equal(t, "gpt-5.6", got.reviewModel, "review falls back to task when no --review-model")
		assert.Equal(t, "xhigh", got.reviewEffort)
		assert.False(t, got.maxDropped)
	})

	t.Run("task_model_with_effort", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexModelBanner(parseTestOpts(t, "--codex", "--task-model", "gpt-5.6:high"), cfg)

		assert.Equal(t, "gpt-5.6", got.taskModel)
		assert.Equal(t, "high", got.taskEffort)
		assert.Equal(t, "gpt-5.6", got.reviewModel)
		assert.Equal(t, "high", got.reviewEffort)
	})

	t.Run("effort_only_task_spec", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexModelBanner(parseTestOpts(t, "--codex", "--task-model", ":medium"), cfg)

		assert.Equal(t, "gpt-5.5", got.taskModel, "model inherits config for effort-only spec")
		assert.Equal(t, "medium", got.taskEffort)
	})

	t.Run("separate_review_model_differs_from_task", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexModelBanner(parseTestOpts(t, "--codex", "--task-model", "gpt-5.6:high", "--review-model", "gpt-5.5:low"), cfg)

		assert.Equal(t, "gpt-5.6", got.taskModel)
		assert.Equal(t, "high", got.taskEffort)
		assert.Equal(t, "gpt-5.5", got.reviewModel)
		assert.Equal(t, "low", got.reviewEffort)
	})

	t.Run("review_model_only_leaves_task_at_config_default", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexModelBanner(parseTestOpts(t, "--codex", "--review-model", "gpt-5.6:low"), cfg)

		assert.Equal(t, "gpt-5.5", got.taskModel, "task untouched by --review-model")
		assert.Equal(t, "xhigh", got.taskEffort)
		assert.Equal(t, "gpt-5.6", got.reviewModel)
		assert.Equal(t, "low", got.reviewEffort)
	})

	t.Run("max_effort_sets_max_dropped", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexModelBanner(parseTestOpts(t, "--codex", "--task-model", "gpt-5.6:max"), cfg)

		assert.Equal(t, "gpt-5.6", got.taskModel, "model still applied")
		assert.Equal(t, "xhigh", got.taskEffort, "max effort not applied")
		assert.True(t, got.maxDropped)
	})

	t.Run("max_in_review_model_sets_max_dropped", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexModelBanner(parseTestOpts(t, "--codex", "--task-model", "gpt-5.6:high", "--review-model", ":max"), cfg)

		assert.Equal(t, "high", got.taskEffort)
		assert.Equal(t, "xhigh", got.reviewEffort, "max effort not applied to review")
		assert.True(t, got.maxDropped)
	})

	t.Run("no_flags_uses_codex_config_defaults", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexModelBanner(parseTestOpts(t, "--codex"), cfg)

		assert.Equal(t, "gpt-5.5", got.taskModel)
		assert.Equal(t, "xhigh", got.taskEffort)
		assert.Equal(t, "gpt-5.5", got.reviewModel)
		assert.Equal(t, "xhigh", got.reviewEffort)
		assert.False(t, got.maxDropped)
	})

	t.Run("config_task_model_used_without_cli_flag", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh", TaskModel: "gpt-5.6:low"}
		got := codexModelBanner(parseTestOpts(t, "--codex"), cfg)

		assert.Equal(t, "gpt-5.6", got.taskModel)
		assert.Equal(t, "low", got.taskEffort)
	})

	t.Run("config_review_model_used_without_cli_flag", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh", ReviewModel: "gpt-5.6:low"}
		got := codexModelBanner(parseTestOpts(t, "--codex"), cfg)

		assert.Equal(t, "gpt-5.5", got.taskModel, "task untouched by review_model")
		assert.Equal(t, "gpt-5.6", got.reviewModel)
		assert.Equal(t, "low", got.reviewEffort)
	})

	t.Run("cli_task_model_overrides_config", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh", TaskModel: "gpt-5.6:low"}
		got := codexModelBanner(parseTestOpts(t, "--codex", "--task-model", "gpt-5.7:high"), cfg)

		assert.Equal(t, "gpt-5.7", got.taskModel)
		assert.Equal(t, "high", got.taskEffort)
	})
}

func TestCodexPlanBanner(t *testing.T) {
	t.Run("plan_model_sets_plan_executor", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh", PlanModel: "gpt-5.6:high", TaskModel: "gpt-5.5:low"}
		got := codexPlanBanner(parseTestOpts(t, "--codex"), cfg, processor.ModePlan)

		assert.Equal(t, "gpt-5.6", got.taskModel)
		assert.Equal(t, "high", got.taskEffort)
		assert.Equal(t, got.taskModel, got.reviewModel)
		assert.Equal(t, got.taskEffort, got.reviewEffort)
		assert.False(t, got.maxDropped)
	})

	t.Run("plan_model_falls_back_to_task_model", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh", TaskModel: "gpt-5.6:low"}
		got := codexPlanBanner(parseTestOpts(t, "--codex"), cfg, processor.ModePlan)

		assert.Equal(t, "gpt-5.6", got.taskModel)
		assert.Equal(t, "low", got.taskEffort)
	})

	t.Run("plan_model_falls_back_to_cli_task_model", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexPlanBanner(parseTestOpts(t, "--codex", "--task-model", "gpt-5.7:high"), cfg, processor.ModePlan)

		assert.Equal(t, "gpt-5.7", got.taskModel)
		assert.Equal(t, "high", got.taskEffort)
	})

	t.Run("cli_plan_model_overrides_config_and_task_model", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh", PlanModel: "gpt-5.6:high", TaskModel: "gpt-5.5:low"}
		got := codexPlanBanner(parseTestOpts(t, "--codex", "--plan-model", "gpt-5.7:medium"), cfg, processor.ModePlan)

		assert.Equal(t, "gpt-5.7", got.taskModel)
		assert.Equal(t, "medium", got.taskEffort)
	})

	t.Run("max_effort_sets_max_dropped", func(t *testing.T) {
		cfg := &config.Config{CodexModel: "gpt-5.5", CodexReasoningEffort: "xhigh"}
		got := codexPlanBanner(parseTestOpts(t, "--codex", "--plan-model", "gpt-5.6:max"), cfg, processor.ModePlan)

		assert.Equal(t, "gpt-5.6", got.taskModel)
		assert.Equal(t, "xhigh", got.taskEffort)
		assert.True(t, got.maxDropped)
	})
}

func TestPrintStartupInfo(t *testing.T) {
	colors := testColors()

	t.Run("prints_plan_info_for_full_mode", func(t *testing.T) {
		info := startupInfo{
			PlanFile:      "/path/to/plan.md",
			Branch:        "feature-branch",
			Mode:          processor.ModeFull,
			MaxIterations: 50,
			ProgressPath:  "progress.txt",
		}
		// this doesn't return anything, just verify it doesn't panic
		printStartupInfo(info, colors)
	})

	t.Run("prints_no_plan_for_review_mode", func(t *testing.T) {
		info := startupInfo{
			PlanFile:      "",
			Branch:        "test-branch",
			Mode:          processor.ModeReview,
			MaxIterations: 50,
			ProgressPath:  "progress-review.txt",
		}
		// verify it doesn't panic with empty plan
		printStartupInfo(info, colors)
	})

	t.Run("shows auth passthrough line when preserve enabled", func(t *testing.T) {
		info := startupInfo{
			PlanFile:                "/path/to/plan.md",
			Branch:                  "feature-branch",
			Mode:                    processor.ModeFull,
			MaxIterations:           50,
			ProgressPath:            "progress.txt",
			PreserveAnthropicAPIKey: true,
		}
		out := captureStdout(t, func() {
			printStartupInfo(info, colors)
		})
		assert.Contains(t, out, "ANTHROPIC_API_KEY passthrough enabled",
			"banner must surface API key passthrough so users notice wrong-context runs")
	})

	t.Run("hides auth line when preserve disabled", func(t *testing.T) {
		info := startupInfo{
			PlanFile:                "/path/to/plan.md",
			Branch:                  "feature-branch",
			Mode:                    processor.ModeFull,
			MaxIterations:           50,
			ProgressPath:            "progress.txt",
			PreserveAnthropicAPIKey: false,
		}
		out := captureStdout(t, func() {
			printStartupInfo(info, colors)
		})
		assert.NotContains(t, out, "passthrough", "no auth line when default-strip behavior")
	})

	t.Run("shows auth passthrough line in plan mode when preserve enabled", func(t *testing.T) {
		// plan mode has its own early-return branch in printStartupInfo; the auth
		// line must surface there too because passthrough is the only safety
		// signal once the run is on the wrong account.
		info := startupInfo{
			PlanDescription:         "add health endpoint",
			Branch:                  "plan-branch",
			Mode:                    processor.ModePlan,
			MaxIterations:           50,
			ProgressPath:            "progress.txt",
			PreserveAnthropicAPIKey: true,
		}
		out := captureStdout(t, func() {
			printStartupInfo(info, colors)
		})
		assert.Contains(t, out, "ANTHROPIC_API_KEY passthrough enabled",
			"plan mode banner must surface API key passthrough")
	})

	t.Run("shows codex executor line when enabled", func(t *testing.T) {
		info := startupInfo{
			PlanFile:      "/path/to/plan.md",
			Branch:        "feature-branch",
			Mode:          processor.ModeFull,
			MaxIterations: 50,
			ProgressPath:  "progress.txt",
			Executor:      config.ExecutorCodex,
		}
		out := captureStdout(t, func() {
			printStartupInfo(info, colors)
		})
		assert.Contains(t, out, "executor: codex (external review skipped)")
	})

	t.Run("shows claude md passthrough line when enabled", func(t *testing.T) {
		info := startupInfo{
			PlanFile:      "/path/to/plan.md",
			Branch:        "feature-branch",
			Mode:          processor.ModeFull,
			MaxIterations: 50,
			ProgressPath:  "progress.txt",
			Executor:      config.ExecutorCodex,
			PassClaudeMd:  true,
		}
		out := captureStdout(t, func() {
			printStartupInfo(info, colors)
		})
		assert.Contains(t, out, "claude.md: project CLAUDE.md passthrough enabled")
	})

	t.Run("hides executor line for default claude", func(t *testing.T) {
		info := startupInfo{
			PlanFile:      "/path/to/plan.md",
			Branch:        "feature-branch",
			Mode:          processor.ModeFull,
			MaxIterations: 50,
			ProgressPath:  "progress.txt",
		}
		out := captureStdout(t, func() {
			printStartupInfo(info, colors)
		})
		assert.NotContains(t, out, "executor:")
	})

	t.Run("shows codex detail lines when config fields are set", func(t *testing.T) {
		info := startupInfo{
			PlanFile:      "/path/to/plan.md",
			Branch:        "feature-branch",
			Mode:          processor.ModeFull,
			MaxIterations: 50,
			ProgressPath:  "progress.txt",
			Executor:      config.ExecutorCodex,
			CodexModel:    "gpt-5.5",
			CodexSandbox:  "danger-full-access",
			CodexEffort:   "xhigh",
		}
		out := captureStdout(t, func() {
			printStartupInfo(info, colors)
		})
		assert.Contains(t, out, "model: gpt-5.5")
		assert.Contains(t, out, "sandbox: danger-full-access")
		assert.Contains(t, out, "reasoning effort: xhigh")
	})

	t.Run("omits empty codex detail lines so codex resolves them itself", func(t *testing.T) {
		// empty CodexModel/CodexEffort mean ralphex did not override them — the
		// banner must stay silent so codex's own resolved header surfaces them.
		info := startupInfo{
			PlanFile:      "/path/to/plan.md",
			Branch:        "feature-branch",
			Mode:          processor.ModeFull,
			MaxIterations: 50,
			ProgressPath:  "progress.txt",
			Executor:      config.ExecutorCodex,
			CodexSandbox:  "read-only",
		}
		out := captureStdout(t, func() {
			printStartupInfo(info, colors)
		})
		assert.NotContains(t, out, "model:")
		assert.NotContains(t, out, "reasoning effort:")
		assert.Contains(t, out, "sandbox: read-only", "sandbox is always resolved, so it is always shown")
	})

	t.Run("shows review model and effort lines when they differ from task", func(t *testing.T) {
		info := startupInfo{
			PlanFile: "/path/to/plan.md", Branch: "feature-branch", Mode: processor.ModeFull, MaxIterations: 50,
			ProgressPath: "progress.txt", Executor: config.ExecutorCodex, CodexSandbox: "danger-full-access",
			CodexModel: "gpt-5.6", CodexEffort: "high", CodexReviewModel: "gpt-5.5", CodexReviewEffort: "low",
		}
		out := captureStdout(t, func() { printStartupInfo(info, colors) })
		assert.Contains(t, out, "model: gpt-5.6")
		assert.Contains(t, out, "reasoning effort: high")
		assert.Contains(t, out, "review model: gpt-5.5")
		assert.Contains(t, out, "review reasoning effort: low")
	})

	t.Run("omits review lines when review matches task", func(t *testing.T) {
		info := startupInfo{
			PlanFile: "/path/to/plan.md", Branch: "feature-branch", Mode: processor.ModeFull, MaxIterations: 50,
			ProgressPath: "progress.txt", Executor: config.ExecutorCodex, CodexSandbox: "danger-full-access",
			CodexModel: "gpt-5.5", CodexEffort: "xhigh", CodexReviewModel: "gpt-5.5", CodexReviewEffort: "xhigh",
		}
		out := captureStdout(t, func() { printStartupInfo(info, colors) })
		assert.NotContains(t, out, "review model:")
		assert.NotContains(t, out, "review reasoning effort:")
	})

	t.Run("shows only review effort line when review model matches but effort differs", func(t *testing.T) {
		info := startupInfo{
			PlanFile: "/path/to/plan.md", Branch: "feature-branch", Mode: processor.ModeFull, MaxIterations: 50,
			ProgressPath: "progress.txt", Executor: config.ExecutorCodex, CodexSandbox: "danger-full-access",
			CodexModel: "gpt-5.5", CodexEffort: "high", CodexReviewModel: "gpt-5.5", CodexReviewEffort: "low",
		}
		out := captureStdout(t, func() { printStartupInfo(info, colors) })
		assert.NotContains(t, out, "review model:", "review model line omitted when model matches task")
		assert.Contains(t, out, "review reasoning effort: low")
	})

	t.Run("shows only review model line when model differs but effort matches", func(t *testing.T) {
		info := startupInfo{
			PlanFile: "/path/to/plan.md", Branch: "feature-branch", Mode: processor.ModeFull, MaxIterations: 50,
			ProgressPath: "progress.txt", Executor: config.ExecutorCodex, CodexSandbox: "danger-full-access",
			CodexModel: "gpt-5.6", CodexEffort: "xhigh", CodexReviewModel: "gpt-5.5", CodexReviewEffort: "xhigh",
		}
		out := captureStdout(t, func() { printStartupInfo(info, colors) })
		assert.Contains(t, out, "review model: gpt-5.5")
		assert.NotContains(t, out, "review reasoning effort:", "review effort line omitted when effort matches task")
	})

	t.Run("labels empty review value that differs from a set task value", func(t *testing.T) {
		// review effort empty (inherits ~/.codex/config.toml) but task effort set:
		// the line must render explicitly so the banner does not imply review reuses task.
		info := startupInfo{
			PlanFile: "/path/to/plan.md", Branch: "feature-branch", Mode: processor.ModeFull, MaxIterations: 50,
			ProgressPath: "progress.txt", Executor: config.ExecutorCodex, CodexSandbox: "danger-full-access",
			CodexModel: "gpt-5.6", CodexEffort: "high", CodexReviewModel: "gpt-5.6", CodexReviewEffort: "",
		}
		out := captureStdout(t, func() { printStartupInfo(info, colors) })
		assert.Contains(t, out, "review reasoning effort: (inherits ~/.codex/config.toml)")
		assert.NotContains(t, out, "review model:", "review model line omitted when model matches task")
	})
}

func TestToRelPath(t *testing.T) {
	// toRelPath uses filepath.Rel with resolved symlinks, so we need real paths.
	// use t.TempDir, chdir into it, then build absolute paths using Getwd
	// (same way plan.Select uses filepath.Abs which calls Getwd).
	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmpDir))
	t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

	// use Getwd to get the resolved cwd (same as filepath.Abs would)
	cwd, err := os.Getwd()
	require.NoError(t, err)

	t.Run("converts_absolute_to_relative", func(t *testing.T) {
		absPath := filepath.Join(cwd, "docs", "plans", "feature.md")
		result := toRelPath(absPath)
		assert.Equal(t, filepath.Join("docs", "plans", "feature.md"), result)
		assert.False(t, filepath.IsAbs(result), "path should be relative, got: %s", result)
	})

	t.Run("converts_absolute_completed_path", func(t *testing.T) {
		absPath := filepath.Join(cwd, "docs", "plans", "completed", "feature.md")
		result := toRelPath(absPath)
		assert.Equal(t, filepath.Join("docs", "plans", "completed", "feature.md"), result)
		assert.False(t, filepath.IsAbs(result), "path should be relative, got: %s", result)
	})

	t.Run("keeps_relative_path_as_is", func(t *testing.T) {
		result := toRelPath("docs/plans/feature.md")
		assert.Equal(t, "docs/plans/feature.md", result)
	})

	t.Run("handles_path_outside_cwd", func(t *testing.T) {
		result := toRelPath("/some/other/project/plan.md")
		assert.NotEmpty(t, result)
	})
}

// noopLogger returns a no-op git.Logger for tests using moq-generated mock.
func noopLogger() *gitmocks.LoggerMock {
	return &gitmocks.LoggerMock{
		PrintfFunc: func(string, ...any) (int, error) { return 0, nil },
	}
}

func TestEnsureRepoHasCommits(t *testing.T) {
	t.Run("returns nil for repo with commits", func(t *testing.T) {
		dir := setupTestRepo(t)
		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		var stdout bytes.Buffer
		err = ensureRepoHasCommits(t.Context(), gitSvc, strings.NewReader(""), &stdout)
		assert.NoError(t, err)
	})

	t.Run("creates commit when user answers yes", func(t *testing.T) {
		dir := initEmptyRepo(t)

		// create a file so there's something to commit
		err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Test\n"), 0o600)
		require.NoError(t, err)

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		// verify no commits before
		hasCommits, err := gitSvc.HasCommits()
		require.NoError(t, err)
		assert.False(t, hasCommits)

		var stdout bytes.Buffer
		err = ensureRepoHasCommits(t.Context(), gitSvc, strings.NewReader("y\n"), &stdout)
		require.NoError(t, err)

		// verify commit was created
		hasCommits, err = gitSvc.HasCommits()
		require.NoError(t, err)
		assert.True(t, hasCommits)

		// verify output
		assert.Contains(t, stdout.String(), "repository has no commits")
		assert.Contains(t, stdout.String(), "created initial commit")
	})

	t.Run("returns error when user answers no", func(t *testing.T) {
		dir := initEmptyRepo(t)

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		var stdout bytes.Buffer
		err = ensureRepoHasCommits(t.Context(), gitSvc, strings.NewReader("n\n"), &stdout)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no commits - please create initial commit manually")
	})

	t.Run("returns error on EOF", func(t *testing.T) {
		dir := initEmptyRepo(t)

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		var stdout bytes.Buffer
		err = ensureRepoHasCommits(t.Context(), gitSvc, strings.NewReader(""), &stdout)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no commits - please create initial commit manually")
	})

	t.Run("returns error when no files to commit", func(t *testing.T) {
		dir := initEmptyRepo(t)

		// no files created - empty repo

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		var stdout bytes.Buffer
		err = ensureRepoHasCommits(t.Context(), gitSvc, strings.NewReader("y\n"), &stdout)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "create initial commit")
	})

	t.Run("returns error when context canceled", func(t *testing.T) {
		dir := initEmptyRepo(t)

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(t.Context())
		cancel() // cancel immediately

		var stdout bytes.Buffer
		err = ensureRepoHasCommits(ctx, gitSvc, strings.NewReader("y\n"), &stdout)
		require.Error(t, err)
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestTasksOnlyModeBranchCreation(t *testing.T) {
	t.Run("tasks_only_creates_branch_for_plan", func(t *testing.T) {
		skipIfClaudeNotAvailable(t)
		configDir := t.TempDir() // isolate from global config

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create plans dir and plan file, then commit them
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "test-plan.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# Test Plan\n\n## Tasks\n\n- [ ] task 1\n"), 0o600))

		// commit the plan file so branch creation doesn't fail due to uncommitted changes
		runGit(t, dir, "add", "docs/plans/test-plan.md")
		runGit(t, dir, "commit", "-m", "add test plan")

		// run with tasks-only mode in background
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		done := make(chan struct{})
		go func() {
			defer close(done)
			o := opts{TasksOnly: true, PlanFile: planPath, MaxIterations: 1, ConfigDir: configDir}
			_ = run(ctx, o)
		}()

		// verify branch was created (branch name derived from plan filename)
		require.Eventually(t, func() bool {
			gitSvc, err := git.NewService(dir, testColors().Info())
			if err != nil {
				return false
			}
			branch, err := gitSvc.CurrentBranch()
			return err == nil && branch == "test-plan"
		}, 3*time.Second, 100*time.Millisecond, "tasks-only mode should create branch for plan")

		cancel()
		<-done
	})

	t.Run("review_mode_does_not_create_branch", func(t *testing.T) {
		skipIfClaudeNotAvailable(t)
		configDir := t.TempDir() // isolate from global config

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create plans dir and plan file, then commit them
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "review-plan.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# Review Plan\n"), 0o600))

		runGit(t, dir, "add", "docs/plans/review-plan.md")
		runGit(t, dir, "commit", "-m", "add review plan")

		// run with review mode, cancel immediately and wait for exit
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		o := opts{Review: true, PlanFile: planPath, MaxIterations: 1, ConfigDir: configDir}
		_ = run(ctx, o)

		// verify branch was NOT created (still on master) 24d70519 (fix: isolate TestTasksOnlyModeBranchCreation from global config)
		gitSvc, err := git.NewService(dir, testColors().Info())
		require.NoError(t, err)
		branch, err := gitSvc.CurrentBranch()
		require.NoError(t, err)
		assert.Equal(t, "master", branch, "review mode should not create branch")
	})

	t.Run("codex_only_mode_does_not_create_branch", func(t *testing.T) {
		skipIfClaudeNotAvailable(t)
		configDir := t.TempDir() // isolate from global config

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create plans dir and plan file, then commit them
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "codex-plan.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# Codex Plan\n"), 0o600))

		runGit(t, dir, "add", "docs/plans/codex-plan.md")
		runGit(t, dir, "commit", "-m", "add codex plan")

		// run with codex-only mode, cancel immediately and wait for exit
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		o := opts{CodexOnly: true, PlanFile: planPath, MaxIterations: 1, ConfigDir: configDir}
		_ = run(ctx, o)

		// verify branch was NOT created (still on master) 24d70519 (fix: isolate TestTasksOnlyModeBranchCreation from global config)
		gitSvc, err := git.NewService(dir, testColors().Info())
		require.NoError(t, err)
		branch, err := gitSvc.CurrentBranch()
		require.NoError(t, err)
		assert.Equal(t, "master", branch, "codex-only mode should not create branch")
	})

	t.Run("external_only_mode_does_not_create_branch", func(t *testing.T) {
		skipIfClaudeNotAvailable(t)
		configDir := t.TempDir() // isolate from global config

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		err = os.Chdir(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create plans dir and plan file, then commit them
		require.NoError(t, os.MkdirAll("docs/plans", 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "external-plan.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# External Plan\n"), 0o600))

		runGit(t, dir, "add", "docs/plans/external-plan.md")
		runGit(t, dir, "commit", "-m", "add external plan")

		// run with external-only mode, cancel immediately and wait for exit
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		o := opts{ExternalOnly: true, PlanFile: planPath, MaxIterations: 1, ConfigDir: configDir}
		_ = run(ctx, o)

		// verify branch was NOT created (still on master) 24d70519 (fix: isolate TestTasksOnlyModeBranchCreation from global config)
		gitSvc, err := git.NewService(dir, testColors().Info())
		require.NoError(t, err)
		branch, err := gitSvc.CurrentBranch()
		require.NoError(t, err)
		assert.Equal(t, "master", branch, "external-only mode should not create branch")
	})
}

func TestModeRequiresBranch(t *testing.T) {
	// tests the modeRequiresBranch helper function used for both branch creation and plan-move
	tests := []struct {
		mode     processor.Mode
		expected bool
	}{
		{processor.ModeFull, true},
		{processor.ModeTasksOnly, true},
		{processor.ModeReview, false},
		{processor.ModeCodexOnly, false},
		{processor.ModePlan, false},
	}

	for _, tc := range tests {
		t.Run(string(tc.mode), func(t *testing.T) {
			result := modeRequiresBranch(tc.mode)
			assert.Equal(t, tc.expected, result, "mode %s should return %v", tc.mode, tc.expected)
		})
	}
}

func TestArchivePlan(t *testing.T) {
	// #439: a rejected archive commit wrote to stderr, leaving nothing in the run's own record.
	setup := func(t *testing.T, hook string) (executePlanRequest, *progress.Logger) {
		t.Helper()
		dir := setupTestRepo(t)
		// per-repo hooks are ignored when a global core.hooksPath is set, which is common
		runGit(t, dir, "config", "core.hooksPath", ".git/hooks")

		plansDir := filepath.Join(dir, "docs", "plans")
		require.NoError(t, os.MkdirAll(plansDir, 0o750))
		planFile := filepath.Join(plansDir, "feature.md")
		require.NoError(t, os.WriteFile(planFile, []byte("# Plan\n"), 0o600))
		runGit(t, dir, "add", "docs/plans/feature.md")
		runGit(t, dir, "commit", "-m", "add plan")

		// after the fixture commit, so only the archive commit meets the hook
		if hook != "" {
			writeExecutable(t, filepath.Join(dir, ".git", "hooks", "commit-msg"), hook)
		}

		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(dir))
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		colors := testColors()
		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)
		log, err := progress.NewLogger(progress.Config{
			PlanFile: planFile, Mode: "full", Branch: "master", NoColor: true,
		}, colors, &status.PhaseHolder{})
		require.NoError(t, err)
		t.Cleanup(func() { _ = log.Close() })

		req := executePlanRequest{
			PlanFile: planFile, Mode: processor.ModeFull, Colors: colors, GitSvc: gitSvc,
			Config: &config.Config{MovePlanOnCompletion: true},
		}
		return req, log
	}

	t.Run("rejected_commit_warns_into_progress_file", func(t *testing.T) {
		req, log := setup(t, "#!/bin/sh\necho 'Invalid commit message format.' >&2\nexit 1\n")

		archived, err := archivePlan(req, log)
		require.Error(t, err)
		assert.Empty(t, archived)

		progressFile, readErr := os.ReadFile(log.Path())
		require.NoError(t, readErr)
		assert.Contains(t, string(progressFile), "WARN: failed to move plan to completed")
	})

	t.Run("rejected_commit_warns_through_broadcast_logger", func(t *testing.T) {
		req, log := setup(t, "#!/bin/sh\necho 'Invalid commit message format.' >&2\nexit 1\n")

		session := web.NewSession("archive-warn", log.Path())
		defer session.Close()
		bl := web.NewBroadcastLogger(log, session, &status.PhaseHolder{})

		archived, err := archivePlan(req, bl)
		require.Error(t, err)
		assert.Empty(t, archived)

		progressFile, readErr := os.ReadFile(log.Path())
		require.NoError(t, readErr)
		assert.Contains(t, string(progressFile), "WARN: failed to move plan to completed")

		var warns []web.Event
		for _, e := range replayedSessionEvents(t, session) {
			if e.Type == web.EventTypeWarn {
				warns = append(warns, e)
			}
		}
		require.Len(t, warns, 1)
		assert.Contains(t, warns[0].Text, "WARN: failed to move plan to completed")
	})

	t.Run("successful_move_writes_no_warning", func(t *testing.T) {
		req, log := setup(t, "")

		archived, err := archivePlan(req, log)
		require.NoError(t, err)
		assert.NotEmpty(t, archived)
		assert.FileExists(t, filepath.Join(filepath.Dir(req.PlanFile), "completed", "feature.md"))

		progressFile, readErr := os.ReadFile(log.Path())
		require.NoError(t, readErr)
		assert.NotContains(t, string(progressFile), "WARN:")
	})

	t.Run("move_disabled_is_a_no_op", func(t *testing.T) {
		req, log := setup(t, "")
		req.Config = &config.Config{MovePlanOnCompletion: false}

		archived, err := archivePlan(req, log)
		require.NoError(t, err)
		assert.Empty(t, archived)
		assert.FileExists(t, req.PlanFile)
	})
}

func replayedSessionEvents(t *testing.T, session *web.Session) []web.Event {
	t.Helper()
	ts := httptest.NewServer(session.SSE)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL, http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	var events []web.Event
	for ev, readErr := range sse.Read(resp.Body, nil) {
		if readErr != nil {
			break
		}
		if ev.Data == "" {
			continue
		}
		var e web.Event
		require.NoError(t, json.Unmarshal([]byte(ev.Data), &e))
		events = append(events, e)
	}
	return events
}

func TestShouldMovePlan(t *testing.T) {
	// tests the shouldMovePlan predicate used to guard the plan move call.
	// all three conditions must be true: non-empty plan file, mode requires branch, and config opts in.
	tests := []struct {
		name     string
		req      executePlanRequest
		expected bool
	}{
		{
			name: "empty_plan_file",
			req: executePlanRequest{
				PlanFile: "",
				Mode:     processor.ModeFull,
				Config:   &config.Config{MovePlanOnCompletion: true},
			},
			expected: false,
		},
		{
			name: "mode_does_not_require_branch",
			req: executePlanRequest{
				PlanFile: "docs/plans/x.md",
				Mode:     processor.ModeReview,
				Config:   &config.Config{MovePlanOnCompletion: true},
			},
			expected: false,
		},
		{
			name: "move_plan_on_completion_false",
			req: executePlanRequest{
				PlanFile: "docs/plans/x.md",
				Mode:     processor.ModeFull,
				Config:   &config.Config{MovePlanOnCompletion: false},
			},
			expected: false,
		},
		{
			name: "all_conditions_true_full_mode",
			req: executePlanRequest{
				PlanFile: "docs/plans/x.md",
				Mode:     processor.ModeFull,
				Config:   &config.Config{MovePlanOnCompletion: true},
			},
			expected: true,
		},
		{
			name: "all_conditions_true_tasks_only",
			req: executePlanRequest{
				PlanFile: "docs/plans/x.md",
				Mode:     processor.ModeTasksOnly,
				Config:   &config.Config{MovePlanOnCompletion: true},
			},
			expected: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := shouldMovePlan(tc.req)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestStderrLog(t *testing.T) {
	// verify stderrLog has Print method with correct signature
	var log stderrLog
	log.Print("test %s %d", "message", 42)
}

func TestNotificationServiceCreation(t *testing.T) {
	t.Run("nil_service_when_no_channels", func(t *testing.T) {
		// run() creates notify service from config.NotifyParams.
		// with default config (no channels), notifySvc should be nil.
		// this is tested indirectly - existing tests call run() which now creates notifySvc.
		// nil service is nil-safe on Send(), so existing tests pass without changes.
		svc, err := notify.New(notify.Params{}, stderrLog{})
		require.NoError(t, err)
		assert.Nil(t, svc)
	})

	t.Run("error_on_misconfigured_channel", func(t *testing.T) {
		// missing required fields should return error (fail fast at startup)
		svc, err := notify.New(notify.Params{
			Channels: []string{"telegram"},
			// missing TelegramToken and TelegramChat
		}, stderrLog{})
		require.Error(t, err)
		assert.Nil(t, svc)
		assert.Contains(t, err.Error(), "telegram")
	})

	t.Run("nil_service_send_is_noop", func(t *testing.T) {
		// verify nil-safe Send doesn't panic
		var svc *notify.Service
		svc.Send(t.Context(), notify.Result{Status: "success"})
	})
}

func TestExecutePlanRequestHasNotifySvc(t *testing.T) {
	// verify the struct has NotifySvc field and it works with nil
	req := executePlanRequest{
		NotifySvc: nil,
	}
	assert.Nil(t, req.NotifySvc)

	// verify nil-safe call through the struct
	req.NotifySvc.Send(t.Context(), notify.Result{Status: "success"})
}

// writeExecutable writes content to path and makes it executable.
func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	err := os.WriteFile(path, []byte(content), 0o700) //nolint:gosec // test helper needs executable scripts
	require.NoError(t, err)
}

// runGit executes a git command in the given directory and fails the test on error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, out)
}

// setupTestRepo creates a test git repository with an initial commit.
func setupTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	runGit(t, dir, "init")
	runGit(t, dir, "checkout", "-B", "master")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "test")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	// pin line endings so a developer's global core.autocrlf cannot rewrite fixture content
	runGit(t, dir, "config", "core.autocrlf", "false")
	// a global core.hooksPath otherwise decides which hooks every commit in this repo runs
	runGit(t, dir, "config", "core.hooksPath", filepath.Join(dir, ".git", "hooks"))

	readme := filepath.Join(dir, "README.md")
	err := os.WriteFile(readme, []byte("# Test\n"), 0o600)
	require.NoError(t, err)

	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-m", "initial commit")

	return dir
}

// initEmptyRepo creates a git repo with no commits (for testing ensureRepoHasCommits).
func initEmptyRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "checkout", "-B", "master")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "test")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	// pin line endings so a developer's global core.autocrlf cannot rewrite fixture content
	runGit(t, dir, "config", "core.autocrlf", "false")
	return dir
}

func TestConfigDirCustomPath(t *testing.T) {
	t.Run("custom_config_dir_installs_defaults", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgDir := filepath.Join(tmpDir, "custom-config")

		cfg, err := config.Load(cfgDir)
		require.NoError(t, err)
		assert.NotNil(t, cfg)

		// verify defaults were installed to the custom directory
		assert.FileExists(t, filepath.Join(cfgDir, "config"))
		assert.DirExists(t, filepath.Join(cfgDir, "prompts"))
		assert.DirExists(t, filepath.Join(cfgDir, "agents"))
	})

	t.Run("reset_with_custom_dir", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgDir := filepath.Join(tmpDir, "reset-config")

		// first load to install defaults
		_, err := config.Load(cfgDir)
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(cfgDir, "config"))

		// reset with "y" answers to all prompts
		stdin := strings.NewReader("y\ny\ny\n")
		var stdout bytes.Buffer
		_, err = config.Reset(cfgDir, stdin, &stdout)
		require.NoError(t, err)
		// freshly installed defaults are skipped (already match), verify reset ran against custom dir
		assert.Contains(t, stdout.String(), cfgDir)
		assert.FileExists(t, filepath.Join(cfgDir, "config"))
		assert.DirExists(t, filepath.Join(cfgDir, "prompts"))
		assert.DirExists(t, filepath.Join(cfgDir, "agents"))
	})

	t.Run("run_reset_with_custom_dir", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgDir := filepath.Join(tmpDir, "run-reset-config")

		// first load to install defaults
		_, err := config.Load(cfgDir)
		require.NoError(t, err)

		// exercise runReset directly with mock stdin/stdout
		stdin := strings.NewReader("y\ny\ny\n")
		var stdout bytes.Buffer
		err = runReset(cfgDir, stdin, &stdout)
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(cfgDir, "config"))
		assert.DirExists(t, filepath.Join(cfgDir, "prompts"))
		assert.DirExists(t, filepath.Join(cfgDir, "agents"))
	})
}

func TestDumpDefaults(t *testing.T) {
	t.Run("extracts_files_to_target_dir", func(t *testing.T) {
		tmpDir := filepath.Join(t.TempDir(), "defaults")
		err := dumpDefaults(tmpDir)
		require.NoError(t, err)

		// verify config exists
		assert.FileExists(t, filepath.Join(tmpDir, "config"))

		// verify specific prompt file exists
		assert.FileExists(t, filepath.Join(tmpDir, "prompts", "task.txt"))

		// verify specific agent file exists
		assert.FileExists(t, filepath.Join(tmpDir, "agents", "quality.txt"))
	})

	t.Run("config_has_raw_content", func(t *testing.T) {
		tmpDir := filepath.Join(t.TempDir(), "defaults")
		require.NoError(t, dumpDefaults(tmpDir))

		data, err := os.ReadFile(filepath.Join(tmpDir, "config")) //nolint:gosec // test
		require.NoError(t, err)
		assert.Contains(t, string(data), "claude_command")
		// raw content should have uncommented lines
		hasUncommented := false
		for line := range strings.SplitSeq(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				hasUncommented = true
				break
			}
		}
		assert.True(t, hasUncommented, "config should have raw (uncommented) content")
	})

	t.Run("error_on_invalid_path", func(t *testing.T) {
		tmpDir := t.TempDir()
		blockingFile := filepath.Join(tmpDir, "blocker")
		require.NoError(t, os.WriteFile(blockingFile, []byte("file"), 0o600))

		err := dumpDefaults(filepath.Join(blockingFile, "sub"))
		require.Error(t, err)
	})
}

func TestHandleEarlyFlags(t *testing.T) {
	t.Run("no_flags_continues", func(t *testing.T) {
		done, err := handleEarlyFlags(opts{})
		require.NoError(t, err)
		assert.False(t, done)
	})

	t.Run("dump_defaults_exits", func(t *testing.T) {
		tmpDir := filepath.Join(t.TempDir(), "defaults")
		done, err := handleEarlyFlags(opts{DumpDefaults: tmpDir})
		require.NoError(t, err)
		assert.True(t, done)
		assert.FileExists(t, filepath.Join(tmpDir, "config"))
	})

	t.Run("dump_defaults_error", func(t *testing.T) {
		tmpDir := t.TempDir()
		blocker := filepath.Join(tmpDir, "blocker")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))

		done, err := handleEarlyFlags(opts{DumpDefaults: filepath.Join(blocker, "sub")})
		require.Error(t, err)
		assert.True(t, done)
	})

	t.Run("init_error", func(t *testing.T) {
		tmpDir := t.TempDir()

		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

		// create .git so repo root check passes
		require.NoError(t, os.Mkdir(filepath.Join(tmpDir, ".git"), 0o700))

		// make .ralphex point to a file so MkdirAll fails
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, ".ralphex"), []byte("x"), 0o600))

		done, err := handleEarlyFlags(opts{Init: true})
		require.Error(t, err)
		assert.True(t, done)
	})

	t.Run("init_creates_local_config", func(t *testing.T) {
		tmpDir := t.TempDir()
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

		// create .git so repo root check passes
		require.NoError(t, os.Mkdir(filepath.Join(tmpDir, ".git"), 0o700))

		done, err := handleEarlyFlags(opts{Init: true})
		require.NoError(t, err)
		assert.True(t, done)
		assert.DirExists(t, filepath.Join(tmpDir, ".ralphex"))
		assert.FileExists(t, filepath.Join(tmpDir, ".ralphex", "config"))
		assert.DirExists(t, filepath.Join(tmpDir, ".ralphex", "prompts"))
		assert.DirExists(t, filepath.Join(tmpDir, ".ralphex", "agents"))
	})

	t.Run("init_fails_outside_repo_root", func(t *testing.T) {
		tmpDir := t.TempDir()
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

		// no .git or .hg - should fail
		done, err := handleEarlyFlags(opts{Init: true})
		require.Error(t, err)
		assert.True(t, done)
		assert.Contains(t, err.Error(), "must run from repository root")
	})

	t.Run("init_works_with_hg_repo", func(t *testing.T) {
		tmpDir := t.TempDir()
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

		// create .hg instead of .git
		require.NoError(t, os.Mkdir(filepath.Join(tmpDir, ".hg"), 0o700))

		done, err := handleEarlyFlags(opts{Init: true})
		require.NoError(t, err)
		assert.True(t, done)
		assert.DirExists(t, filepath.Join(tmpDir, ".ralphex"))
	})

	t.Run("init_works_with_custom_vcs_backend", func(t *testing.T) {
		// simulate custom VCS backend with a script that returns cwd as repo root.
		// no .git or .hg directory — validation goes through validateRepoRoot.
		tmpDir := t.TempDir()
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

		// create a fake VCS script that outputs tmpDir as repo root
		var fakeVCS string
		if runtime.GOOS == "windows" {
			fakeVCS = filepath.Join(t.TempDir(), "fake-vcs.cmd")
		} else {
			fakeVCS = filepath.Join(t.TempDir(), "fake-vcs.sh")
		}

		// resolve symlinks for consistent comparison (macOS /var -> /private/var)
		resolvedTmpDir, resolveErr := filepath.EvalSymlinks(tmpDir)
		require.NoError(t, resolveErr)
		if runtime.GOOS == "windows" {
			writeExecutable(t, fakeVCS, "@echo off\necho "+resolvedTmpDir+"\n")
		} else {
			writeExecutable(t, fakeVCS, "#!/bin/sh\necho "+resolvedTmpDir+"\n")
		}

		cfgDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config"),
			[]byte("vcs_command = "+fakeVCS), 0o600))

		done, err := handleEarlyFlags(opts{Init: true, ConfigDir: cfgDir})
		require.NoError(t, err)
		assert.True(t, done)
		assert.DirExists(t, filepath.Join(tmpDir, ".ralphex"))
	})

	t.Run("init_ignores_custom_vcs_warning", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Chdir(tmpDir)
		root, err := filepath.EvalSymlinks(tmpDir)
		require.NoError(t, err)

		fakeVCS := filepath.Join(t.TempDir(), "fake-vcs.sh")
		writeExecutable(t, fakeVCS, "#!/bin/sh\necho 'warning: slow disk' >&2\necho "+root+"\n")
		cfgDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config"), []byte("vcs_command = "+fakeVCS), 0o600))

		done, err := handleEarlyFlags(opts{Init: true, ConfigDir: cfgDir})
		require.NoError(t, err)
		assert.True(t, done)
		assert.DirExists(t, filepath.Join(tmpDir, ".ralphex"))
	})

	t.Run("init_fails_with_custom_vcs_in_arbitrary_dir", func(t *testing.T) {
		// custom VCS backend configured but command fails — must reject
		tmpDir := t.TempDir()
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

		// create a fake VCS script that exits with error (not a repo)
		fakeVCS := filepath.Join(t.TempDir(), "fake-vcs.sh")
		writeExecutable(t, fakeVCS, "#!/bin/sh\necho 'not a repo' >&2\nexit 1\n")

		cfgDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config"),
			[]byte("vcs_command = "+fakeVCS), 0o600))

		done, err := handleEarlyFlags(opts{Init: true, ConfigDir: cfgDir})
		assert.True(t, done)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must run from repository root")
		assert.Contains(t, err.Error(), "not a repo")
	})

	t.Run("init_fails_with_custom_vcs_empty_root", func(t *testing.T) {
		// custom VCS returns empty string — must reject
		tmpDir := t.TempDir()
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(tmpDir))
		t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

		// create a fake VCS script that outputs empty string
		fakeVCS := filepath.Join(t.TempDir(), "fake-vcs.sh")
		writeExecutable(t, fakeVCS, "#!/bin/sh\necho\n")

		cfgDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config"),
			[]byte("vcs_command = "+fakeVCS), 0o600))

		done, err := handleEarlyFlags(opts{Init: true, ConfigDir: cfgDir})
		assert.True(t, done)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must run from repository root")
	})

	t.Run("init_fails_with_custom_vcs_in_subdirectory", func(t *testing.T) {
		// custom VCS returns parent as root, but cwd is a subdirectory — must reject
		tmpDir := t.TempDir()
		subDir := filepath.Join(tmpDir, "sub")
		require.NoError(t, os.Mkdir(subDir, 0o700))
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(subDir))
		t.Cleanup(func() { require.NoError(t, os.Chdir(origDir)) })

		// create a fake VCS script that returns parent dir as root
		fakeVCS := filepath.Join(t.TempDir(), "fake-vcs.sh")
		resolvedTmpDir, resolveErr := filepath.EvalSymlinks(tmpDir)
		require.NoError(t, resolveErr)
		writeExecutable(t, fakeVCS, "#!/bin/sh\necho "+resolvedTmpDir+"\n")

		cfgDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config"),
			[]byte("vcs_command = "+fakeVCS), 0o600))

		done, err := handleEarlyFlags(opts{Init: true, ConfigDir: cfgDir})
		assert.True(t, done)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must run from repository root")
	})
}

func TestIsResetOnly(t *testing.T) {
	t.Run("reset_only", func(t *testing.T) {
		assert.True(t, isResetOnly(opts{Reset: true}))
	})

	t.Run("reset_with_plan_file", func(t *testing.T) {
		assert.False(t, isResetOnly(opts{Reset: true, PlanFile: "plan.md"}))
	})

	t.Run("reset_with_dump_defaults", func(t *testing.T) {
		assert.False(t, isResetOnly(opts{Reset: true, DumpDefaults: "/tmp/dir"}))
	})

	t.Run("reset_with_review", func(t *testing.T) {
		assert.False(t, isResetOnly(opts{Reset: true, Review: true}))
	})

	t.Run("reset_with_init", func(t *testing.T) {
		assert.False(t, isResetOnly(opts{Reset: true, Init: true}))
	})

	t.Run("reset_with_plan_review", func(t *testing.T) {
		assert.False(t, isResetOnly(opts{Reset: true, PlanReview: true}))
	})

	t.Run("reset_with_story", func(t *testing.T) {
		assert.False(t, isResetOnly(opts{Reset: true, Story: "2"}))
	})

	t.Run("reset_with_design", func(t *testing.T) {
		assert.False(t, isResetOnly(opts{Reset: true, Design: "add exports"}))
	})
}

func TestResolveVersion(t *testing.T) {
	t.Run("ldflags_set", func(t *testing.T) {
		orig := revision
		t.Cleanup(func() { revision = orig })
		revision = "v1.2.3-abc1234"
		assert.Equal(t, "v1.2.3-abc1234", resolveVersion())
	})

	t.Run("fallback_to_build_info", func(t *testing.T) {
		orig := revision
		t.Cleanup(func() { revision = orig })
		revision = "unknown"
		// in test context, debug.ReadBuildInfo returns (devel) module version
		// but VCS info should be available from the git repo
		v := resolveVersion()
		assert.NotEmpty(t, v)
	})
}

func TestRunWithWorktree(t *testing.T) {
	t.Run("creates_worktree_and_restores_cwd", func(t *testing.T) {
		skipIfClaudeNotAvailable(t)

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(dir))
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// resolve dir through symlinks (macOS /var → /private/var)
		resolvedDir, err := filepath.EvalSymlinks(dir)
		require.NoError(t, err)

		// create and commit plan file
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "plans"), 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "wt-test.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# WT Test\n\n- [ ] task 1\n"), 0o600))
		runGit(t, dir, "add", "docs/plans/wt-test.md")
		runGit(t, dir, "commit", "-m", "add wt test plan")

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		colors := testColors()
		cfg := &config.Config{WorktreeEnabled: true}
		wtCleanup := &worktreeCleanupFn{}

		// cancel context immediately to stop executePlan fast
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err = runWithWorktree(ctx, opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
			PlanFile: planPath, Mode: processor.ModeFull, GitSvc: gitSvc, Config: cfg,
			Colors: colors, DefaultBranch: "master", WtCleanup: wtCleanup,
		})
		// should fail with context canceled from the runner
		require.Error(t, err)

		// verify CWD restored to original (compare resolved paths due to macOS symlinks)
		cwd, cwdErr := os.Getwd()
		require.NoError(t, cwdErr)
		assert.Equal(t, resolvedDir, cwd, "cwd should be restored after runWithWorktree")

		// verify worktree directory cleaned up
		wtPath := filepath.Join(dir, ".ralphex", "worktrees", "wt-test")
		assert.NoDirExists(t, wtPath, "worktree should be removed after runWithWorktree")

		// verify branch was preserved (worktree creates the branch)
		assert.True(t, branchExists(t, dir, "wt-test"), "branch should be preserved after worktree removal")
	})

	t.Run("populates_worktree_cleanup_ptr", func(t *testing.T) {
		skipIfClaudeNotAvailable(t)

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(dir))
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create and commit plan file
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "plans"), 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "wt-ptr.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# WT Ptr\n\n- [ ] task 1\n"), 0o600))
		runGit(t, dir, "add", "docs/plans/wt-ptr.md")
		runGit(t, dir, "commit", "-m", "add wt ptr plan")

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		colors := testColors()
		cfg := &config.Config{WorktreeEnabled: true}

		called := false
		wtCleanup := &worktreeCleanupFn{fn: func() { called = true }}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_ = runWithWorktree(ctx, opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
			PlanFile: planPath, Mode: processor.ModeFull, GitSvc: gitSvc, Config: cfg,
			Colors: colors, DefaultBranch: "master", WtCleanup: wtCleanup,
		})

		// the cleanup fn should have been overwritten by runWithWorktree
		assert.False(t, called, "original cleanup should not have been called (replaced by runWithWorktree)")
	})

	t.Run("worktree_creates_branch", func(t *testing.T) {
		skipIfClaudeNotAvailable(t)

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(dir))
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		// create and commit plan file
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "plans"), 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "wt-branch.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# WT Branch\n\n- [ ] task 1\n"), 0o600))
		runGit(t, dir, "add", "docs/plans/wt-branch.md")
		runGit(t, dir, "commit", "-m", "add wt branch plan")

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)

		colors := testColors()
		cfg := &config.Config{WorktreeEnabled: true}
		wtCleanup := &worktreeCleanupFn{}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_ = runWithWorktree(ctx, opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
			PlanFile: planPath, Mode: processor.ModeFull, GitSvc: gitSvc, Config: cfg,
			Colors: colors, DefaultBranch: "master", WtCleanup: wtCleanup,
		})

		// branch should be preserved after worktree cleanup
		assert.True(t, branchExists(t, dir, "wt-branch"), "branch should exist after worktree removal")
	})
}

func TestWorktreeMode_SkippedForNonBranchModes(t *testing.T) {
	// worktree mode guard: cfg.WorktreeEnabled && planFile != "" && modeRequiresBranch(mode)
	// for modes that don't require a branch, worktree should not be activated.
	// this is tested via modeRequiresBranch which already has coverage.
	// here we verify the guard condition explicitly.

	t.Run("worktree_skipped_for_review_mode", func(t *testing.T) {
		skipIfClaudeNotAvailable(t)

		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(dir))
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		require.NoError(t, os.MkdirAll("docs/plans", 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "wt-skip.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# WT Skip\n"), 0o600))
		runGit(t, dir, "add", "docs/plans/wt-skip.md")
		runGit(t, dir, "commit", "-m", "add wt skip plan")

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		o := opts{Worktree: true, Review: true, PlanFile: planPath, MaxIterations: 1, NoColor: true, ConfigDir: t.TempDir()}
		_ = run(ctx, o)

		// no worktree directory should exist
		wtPath := filepath.Join(dir, ".ralphex", "worktrees", "wt-skip")
		assert.NoDirExists(t, wtPath, "review mode should not create worktree")

		// should stay on master
		gitSvc, gitErr := git.NewService(dir, noopLogger())
		require.NoError(t, gitErr)
		branch, brErr := gitSvc.CurrentBranch()
		require.NoError(t, brErr)
		assert.Equal(t, "master", branch, "review mode should stay on master")
	})
}

func TestRunWithWorktree_UntrackedPlan(t *testing.T) {
	skipIfClaudeNotAvailable(t)

	dir := setupTestRepo(t)
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	resolvedDir, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	// create plan file but do NOT commit it (untracked)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "plans"), 0o750))
	planPath := filepath.Join(dir, "docs", "plans", "wt-untracked.md")
	require.NoError(t, os.WriteFile(planPath, []byte("# WT Untracked\n\n- [ ] task 1\n"), 0o600))

	gitSvc, err := git.NewService(dir, noopLogger())
	require.NoError(t, err)

	colors := testColors()
	cfg := &config.Config{WorktreeEnabled: true}
	wtCleanup := &worktreeCleanupFn{}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err = runWithWorktree(ctx, opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
		PlanFile: planPath, Mode: processor.ModeFull, GitSvc: gitSvc, Config: cfg,
		Colors: colors, DefaultBranch: "master", WtCleanup: wtCleanup,
	})
	// should fail with context canceled from the runner, but plan should be committed on branch
	require.Error(t, err)

	// verify CWD restored
	cwd, cwdErr := os.Getwd()
	require.NoError(t, cwdErr)
	assert.Equal(t, resolvedDir, cwd, "cwd should be restored after runWithWorktree")

	// verify branch was created and plan was committed there
	assert.True(t, branchExists(t, dir, "wt-untracked"), "branch should exist")

	// verify worktree cleaned up
	wtPath := filepath.Join(dir, ".ralphex", "worktrees", "wt-untracked")
	assert.NoDirExists(t, wtPath, "worktree should be removed")
}

// pins #440: the dashboard reads the header path, so it must name the copy the run ticks
func TestRunWithWorktree_RecordsWorktreePlanInHeader(t *testing.T) {
	dir := setupTestRepo(t)
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "plans"), 0o750))
	planPath := filepath.Join(dir, "docs", "plans", "wt-header.md")
	require.NoError(t, os.WriteFile(planPath, []byte("# WT Header\n\n- [ ] task 1\n"), 0o600))
	runGit(t, dir, "add", "docs/plans/wt-header.md")
	runGit(t, dir, "commit", "-m", "add wt header plan")

	gitSvc, err := git.NewService(dir, noopLogger())
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err = runWithWorktree(ctx, opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
		PlanFile: planPath, Mode: processor.ModeFull, GitSvc: gitSvc, Config: &config.Config{WorktreeEnabled: true},
		Colors: testColors(), DefaultBranch: "master", WtCleanup: &worktreeCleanupFn{},
	})
	require.Error(t, err, "runner fails on the canceled context, but the header is already written")

	content, readErr := os.ReadFile(filepath.Join(dir, ".ralphex", "progress", "progress-wt-header.txt")) //nolint:gosec // test
	require.NoError(t, readErr)

	wantWt := filepath.Join(gitSvc.Root(), ".ralphex", "worktrees", "wt-header", "docs", "plans", "wt-header.md")
	assert.Contains(t, string(content), "Worktree plan: "+wantWt+"\n")
	assert.Contains(t, string(content), "Plan: "+planPath+"\n", "the main-checkout path stays recorded as the fallback")
}

func TestWorktreePlanFile(t *testing.T) {
	tests := []struct {
		name     string
		planFile string
		repoRoot string
		wtPath   string
		want     string
	}{
		{
			name: "maps plan into the worktree", planFile: "/repo/docs/plans/a.md", repoRoot: "/repo",
			wtPath: "/repo/.ralphex/worktrees/a", want: "/repo/.ralphex/worktrees/a/docs/plans/a.md",
		},
		{name: "relative plan path yields empty", planFile: "docs/plans/a.md", repoRoot: "/repo", wtPath: "/repo/.ralphex/worktrees/a"},
		{
			name: "plan outside the repo root still maps by relative walk", planFile: "/other/a.md", repoRoot: "/repo",
			wtPath: "/repo/.ralphex/worktrees/a", want: "/repo/.ralphex/worktrees/other/a.md",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := worktreePlanFile(nativePath(tc.planFile), nativePath(tc.repoRoot), nativePath(tc.wtPath))
			assert.Equal(t, nativePath(tc.want), got)
		})
	}
}

// nativePath rewrites a posix-style table path into the running platform's form. worktreePlanFile
// works on filepath.IsAbs and filepath.Rel, and "/repo/..." is not absolute on windows, so the
// cases have to carry a volume there. relative paths only get their separators swapped.
func nativePath(p string) string {
	if p == "" {
		return ""
	}
	if runtime.GOOS == "windows" && strings.HasPrefix(p, "/") {
		return "C:" + filepath.FromSlash(p)
	}
	return filepath.FromSlash(p)
}

func TestRunWithWorktree_CreateWorktreeError(t *testing.T) {
	dir := setupTestRepo(t)
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	// create plan file and commit it
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "plans"), 0o750))
	planPath := filepath.Join(dir, "docs", "plans", "wt-fail.md")
	require.NoError(t, os.WriteFile(planPath, []byte("# WT Fail\n"), 0o600))
	runGit(t, dir, "add", "docs/plans/wt-fail.md")
	runGit(t, dir, "commit", "-m", "add wt fail plan")

	gitSvc, err := git.NewService(dir, noopLogger())
	require.NoError(t, err)

	// pre-create worktree dir to force "already exists" error
	wtPath := filepath.Join(dir, ".ralphex", "worktrees", "wt-fail")
	require.NoError(t, os.MkdirAll(wtPath, 0o750))

	colors := testColors()
	cfg := &config.Config{WorktreeEnabled: true}
	wtCleanup := &worktreeCleanupFn{}

	err = runWithWorktree(t.Context(), opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
		PlanFile: planPath, Mode: processor.ModeFull, GitSvc: gitSvc, Config: cfg,
		Colors: colors, DefaultBranch: "master", WtCleanup: wtCleanup,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create worktree")
}

// chdirTemp changes to a temporary directory and restores the original on cleanup.
func chdirTemp(t *testing.T) {
	t.Helper()
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(t.TempDir()))
	t.Cleanup(func() { _ = os.Chdir(origDir) })
}

func TestSetupProgressLogger(t *testing.T) {
	t.Run("creates_new_logger_when_not_provided", func(t *testing.T) {
		chdirTemp(t)

		colors := testColors()
		req := executePlanRequest{PlanFile: "test-plan.md", Mode: processor.ModeFull, Colors: colors}
		plr, err := setupProgressLogger(opts{NoColor: true}, req, "test-branch")
		require.NoError(t, err)
		defer plr.closeLog()

		assert.NotNil(t, plr.holder)
		assert.NotNil(t, plr.baseLog)
		assert.NotNil(t, plr.closeLog)
		assert.NotEmpty(t, plr.baseLog.Path())
	})

	t.Run("uses_provided_logger_and_holder", func(t *testing.T) {
		chdirTemp(t)

		colors := testColors()
		existingHolder := &status.PhaseHolder{}
		existingLog, err := progress.NewLogger(progress.Config{
			PlanFile: "pre-created.md", Mode: "full", Branch: "main", NoColor: true,
		}, colors, existingHolder)
		require.NoError(t, err)
		defer func() { _ = existingLog.Close() }()

		req := executePlanRequest{
			PlanFile:    "test-plan.md",
			Mode:        processor.ModeFull,
			Colors:      colors,
			ProgressLog: existingLog,
			PhaseHolder: existingHolder,
		}
		plr, err := setupProgressLogger(opts{NoColor: true}, req, "test-branch")
		require.NoError(t, err)

		assert.Equal(t, existingHolder, plr.holder, "should reuse provided holder")
		assert.Equal(t, existingLog, plr.baseLog, "should reuse provided logger")

		// closeLog should be a no-op (externally-owned logger)
		plr.closeLog()
	})

	t.Run("creates_holder_when_not_provided", func(t *testing.T) {
		chdirTemp(t)

		colors := testColors()
		req := executePlanRequest{PlanFile: "holder-test.md", Mode: processor.ModeReview, Colors: colors}
		plr, err := setupProgressLogger(opts{NoColor: true}, req, "main")
		require.NoError(t, err)
		defer plr.closeLog()

		assert.NotNil(t, plr.holder, "should create new holder when not provided")
	})

	t.Run("close_is_idempotent", func(t *testing.T) {
		chdirTemp(t)

		colors := testColors()
		req := executePlanRequest{PlanFile: "idempotent.md", Mode: processor.ModeFull, Colors: colors}
		plr, err := setupProgressLogger(opts{NoColor: true}, req, "main")
		require.NoError(t, err)

		// calling closeLog multiple times should not panic
		plr.closeLog()
		plr.closeLog()
	})
}

func TestSendNotification(t *testing.T) {
	t.Run("nil_service_is_noop", func(t *testing.T) {
		req := executePlanRequest{Mode: processor.ModeFull, PlanFile: "test.md"}
		// should not panic with nil NotifySvc
		sendNotification(req, "main", "5s", git.DiffStats{}, nil)
		sendNotification(req, "main", "5s", git.DiffStats{}, errors.New("test error"))
	})
}

func TestBuildNotifyResult(t *testing.T) {
	t.Run("success_result", func(t *testing.T) {
		req := executePlanRequest{Mode: processor.ModeFull, PlanFile: "plan.md"}
		stats := git.DiffStats{Files: 3, Additions: 100, Deletions: 20}
		result := buildNotifyResult(req, "feature-branch", "1m30s", stats, nil)

		assert.Equal(t, "success", result.Status)
		assert.Equal(t, "full", result.Mode)
		assert.Equal(t, "plan.md", result.PlanFile)
		assert.Equal(t, "feature-branch", result.Branch)
		assert.Equal(t, "1m30s", result.Duration)
		assert.Equal(t, 3, result.Files)
		assert.Equal(t, 100, result.Additions)
		assert.Equal(t, 20, result.Deletions)
		assert.Empty(t, result.Error)
	})

	t.Run("failure_result", func(t *testing.T) {
		req := executePlanRequest{Mode: processor.ModeReview, PlanFile: "review.md"}
		result := buildNotifyResult(req, "main", "45s", git.DiffStats{}, errors.New("runner failed"))

		assert.Equal(t, "failure", result.Status)
		assert.Equal(t, "review", result.Mode)
		assert.Equal(t, "review.md", result.PlanFile)
		assert.Equal(t, "main", result.Branch)
		assert.Equal(t, "45s", result.Duration)
		assert.Equal(t, "runner failed", result.Error)
		assert.Zero(t, result.Files)
		assert.Zero(t, result.Additions)
		assert.Zero(t, result.Deletions)
	})
}

func TestDisplayStats(t *testing.T) {
	t.Run("with_diff_stats", func(t *testing.T) {
		chdirTemp(t)

		colors := testColors()
		holder := &status.PhaseHolder{}
		baseLog, err := progress.NewLogger(progress.Config{
			PlanFile: "stats-test.md", Mode: "full", Branch: "main", NoColor: true,
		}, colors, holder)
		require.NoError(t, err)
		defer func() { _ = baseLog.Close() }()

		req := executePlanRequest{PlanFile: "docs/plans/feature.md", Colors: colors}
		stats := git.DiffStats{Files: 5, Additions: 200, Deletions: 50}
		displayStats(req, baseLog, baseLog, stats, "2m15s", "feature-branch", "", nil)
	})

	t.Run("without_diff_stats", func(t *testing.T) {
		chdirTemp(t)

		colors := testColors()
		holder := &status.PhaseHolder{}
		baseLog, err := progress.NewLogger(progress.Config{
			PlanFile: "no-stats.md", Mode: "full", Branch: "main", NoColor: true,
		}, colors, holder)
		require.NoError(t, err)
		defer func() { _ = baseLog.Close() }()

		req := executePlanRequest{Colors: colors}
		displayStats(req, baseLog, baseLog, git.DiffStats{}, "30s", "main", "", nil)
	})

	t.Run("diff_stats_reach_broadcast_session", func(t *testing.T) {
		chdirTemp(t)

		colors := testColors()
		holder := &status.PhaseHolder{}
		baseLog, err := progress.NewLogger(progress.Config{
			PlanFile: "broadcast-stats.md", Mode: "full", Branch: "main", NoColor: true,
		}, colors, holder)
		require.NoError(t, err)
		defer func() { _ = baseLog.Close() }()

		session := web.NewSession("broadcast-stats", baseLog.Path())
		defer session.Close()
		bl := web.NewBroadcastLogger(baseLog, session, holder)

		req := executePlanRequest{Colors: colors}
		displayStats(req, baseLog, bl, git.DiffStats{Files: 2, Additions: 3, Deletions: 1}, "1s", "main", "", nil)

		require.Equal(t, &web.DiffStats{Files: 2, Additions: 3, Deletions: 1}, session.GetDiffStats())

		progressFile, readErr := os.ReadFile(baseLog.Path())
		require.NoError(t, readErr)
		assert.Contains(t, string(progressFile), "DIFFSTATS: files=2 additions=3 deletions=1")
	})

	// #450: a worktree archive exists only in the branch, so the path alone names a file that
	// stops resolving the moment cleanup deletes the worktree and chdirs back to the main checkout
	t.Run("worktree_archive_path_names_its_branch", func(t *testing.T) {
		chdirTemp(t)
		wtRoot, err := os.Getwd()
		require.NoError(t, err)

		colors := testColors()
		holder := &status.PhaseHolder{}
		baseLog, err := progress.NewLogger(progress.Config{
			PlanFile: "main-plan.md", Mode: "full", Branch: "main", NoColor: true,
		}, colors, holder)
		require.NoError(t, err)
		defer func() { _ = baseLog.Close() }()

		req := executePlanRequest{
			PlanFile:   filepath.Join(wtRoot, "docs", "plans", "feature.md"),
			Colors:     colors,
			WtPreserve: &atomic.Bool{},
		}
		archived := filepath.Join(wtRoot, "docs", "plans", "completed", "feature.md")
		output := captureStdout(t, func() {
			displayStats(req, baseLog, baseLog, git.DiffStats{Files: 1, Additions: 10, Deletions: 5}, "10s", "feature-wt", archived, nil)
		})
		assert.Contains(t, output,
			"  plan: "+filepath.Join("docs", "plans", "completed", "feature.md")+" (committed on branch feature-wt)\n")
	})

	t.Run("normal_mode_archive_path_carries_no_branch_note", func(t *testing.T) {
		chdirTemp(t)

		colors := testColors()
		holder := &status.PhaseHolder{}
		baseLog, err := progress.NewLogger(progress.Config{
			PlanFile: "main-plan.md", Mode: "full", Branch: "main", NoColor: true,
		}, colors, holder)
		require.NoError(t, err)
		defer func() { _ = baseLog.Close() }()

		req := executePlanRequest{PlanFile: filepath.Join("docs", "plans", "feature.md"), Colors: colors}
		archived := filepath.Join("docs", "plans", "completed", "feature.md")
		output := captureStdout(t, func() {
			displayStats(req, baseLog, baseLog, git.DiffStats{}, "10s", "feature", archived, nil)
		})
		assert.Contains(t, output, "  plan: "+filepath.Join("docs", "plans", "completed", "feature.md")+"\n")
		assert.NotContains(t, output, "committed on branch")
	})

	// plan-path display must reflect the actual location of the plan file:
	// completed/ path only when the move succeeded, original path when the move was
	// skipped or failed. The caller (executePlan) passes archivedPlan only after
	// a successful MovePlanToCompleted call, so this test drives it directly.
	// a failed archive must also say so in the summary - #439: the warning scrolls past and the run reports success.
	t.Run("plan_path_reflects_archived_plan", func(t *testing.T) {
		tests := []struct {
			name         string
			req          executePlanRequest
			archivedPlan string
			planMoveErr  error
			wantPath     string
			wantNote     bool
		}{
			{
				name: "moved_shows_completed_path",
				req: executePlanRequest{
					PlanFile: "docs/plans/feature.md",
					Mode:     processor.ModeFull,
					Config:   &config.Config{MovePlanOnCompletion: true},
				},
				archivedPlan: filepath.Join("docs", "plans", "completed", "feature.md"),
				wantPath:     filepath.Join("docs", "plans", "completed", "feature.md"),
			},
			{
				name: "not_moved_shows_original_path",
				req: executePlanRequest{
					PlanFile: "docs/plans/feature.md",
					Mode:     processor.ModeFull,
					Config:   &config.Config{MovePlanOnCompletion: false},
				},
				wantPath: "docs/plans/feature.md",
			},
			{
				name: "move_failed_shows_original_path_and_note",
				req: executePlanRequest{
					PlanFile: "docs/plans/feature.md",
					Mode:     processor.ModeFull,
					Config:   &config.Config{MovePlanOnCompletion: true},
				},
				planMoveErr: errors.New("commit plan move: hook rejected"),
				wantPath:    "docs/plans/feature.md",
				wantNote:    true,
			},
			{
				name: "review_mode_not_moved_shows_original_path",
				req: executePlanRequest{
					PlanFile: "docs/plans/feature.md",
					Mode:     processor.ModeReview,
					Config:   &config.Config{MovePlanOnCompletion: true},
				},
				wantPath: "docs/plans/feature.md",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				chdirTemp(t)
				colors := testColors()
				holder := &status.PhaseHolder{}
				baseLog, err := progress.NewLogger(progress.Config{
					PlanFile: "x.md", Mode: "full", Branch: "main", NoColor: true,
				}, colors, holder)
				require.NoError(t, err)
				defer func() { _ = baseLog.Close() }()

				req := tc.req
				req.Colors = colors

				output := captureStdout(t, func() {
					displayStats(req, baseLog, baseLog, git.DiffStats{}, "1s", "main", tc.archivedPlan, tc.planMoveErr)
				})
				assert.Contains(t, output, "  plan: "+tc.wantPath+"\n")
				if tc.wantNote {
					assert.Contains(t, output, "plan archive did not complete: commit plan move: hook rejected")
					assert.Contains(t, output, "git status")
					return
				}
				assert.NotContains(t, output, "plan archive did not complete")
			})
		}
	})
}

func TestDisplayMeta(t *testing.T) {
	tests := []struct {
		name, planFile, branch, progressPath string
		indent                               int
		wantContains                         []string
		wantNotContains                      []string
	}{
		{name: "no_indent_with_plan", indent: 0, planFile: "docs/plans/feature.md", branch: "feature-branch",
			progressPath: ".ralphex/progress/progress-feature.txt",
			wantContains: []string{"plan: docs/plans/feature.md", "branch: feature-branch", "progress log: .ralphex/progress/progress-feature.txt"}},
		{name: "indented_with_plan", indent: 2, planFile: "docs/plans/feature.md", branch: "main",
			progressPath: ".ralphex/progress/progress-feature.txt",
			wantContains: []string{"  plan: docs/plans/feature.md", "  branch: main", "  progress log: .ralphex/progress/progress-feature.txt"}},
		{name: "no_plan_file", indent: 0, planFile: "", branch: "develop",
			progressPath:    ".ralphex/progress/progress.txt",
			wantContains:    []string{"branch: develop", "progress log: .ralphex/progress/progress.txt"},
			wantNotContains: []string{"plan:"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			colors := testColors()
			var buf bytes.Buffer
			origOutput := color.Output
			color.Output = &buf
			t.Cleanup(func() { color.Output = origOutput })

			displayMeta(colors, tc.indent, tc.planFile, "", tc.branch, tc.progressPath)

			out := buf.String()
			for _, want := range tc.wantContains {
				assert.Contains(t, out, want)
			}
			for _, notWant := range tc.wantNotContains {
				assert.NotContains(t, out, notWant)
			}
		})
	}
}

func TestKeepDashboardAlive(t *testing.T) {
	t.Run("noop_when_serve_disabled", func(t *testing.T) {
		colors := testColors()
		req := executePlanRequest{Colors: colors}
		closeCalled := false
		closeLog := func() { closeCalled = true }

		keepDashboardAlive(t.Context(), opts{Serve: false}, req, closeLog)
		assert.False(t, closeCalled, "closeLog should not be called when serve is disabled")
	})

	t.Run("blocks_until_context_canceled", func(t *testing.T) {
		colors := testColors()
		req := executePlanRequest{Colors: colors}
		closeCalled := false
		closeLog := func() { closeCalled = true }

		ctx, cancel := context.WithCancel(t.Context())
		cancel() // cancel immediately

		keepDashboardAlive(ctx, opts{Serve: true, Port: 9999, Host: "127.0.0.1"}, req, closeLog)
		assert.True(t, closeCalled, "closeLog should be called when serve is enabled")
	})
}

func TestMakePauseHandler_EnterResumes(t *testing.T) {
	stdin := bytes.NewReader([]byte("\n"))
	var stdout bytes.Buffer
	handler := makePauseHandler(stdin, &stdout)
	result := handler(context.Background())
	assert.True(t, result, "handler should return true on Enter")
	assert.Contains(t, stdout.String(), "session interrupted")
}

func TestMakePauseHandler_ContextCancelAborts(t *testing.T) {
	// stdin that blocks forever (never returns)
	r, w := io.Pipe()
	defer w.Close()
	defer r.Close()
	var stdout bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately
	handler := makePauseHandler(r, &stdout)
	result := handler(ctx)
	assert.False(t, result, "handler should return false on context cancel")
}

func TestMakePauseHandler_EOFAborts(t *testing.T) {
	// empty reader returns EOF immediately, treated as abort (safe default for Docker/piped stdin)
	stdin := bytes.NewReader(nil)
	var stdout bytes.Buffer
	handler := makePauseHandler(stdin, &stdout)
	result := handler(context.Background())
	assert.False(t, result, "handler should return false on EOF (stdin closed = abort)")
}

func TestRunCleanupBounded(t *testing.T) {
	tests := []struct {
		name        string
		nilCleanup  bool
		stuck       bool
		maxDuration time.Duration
	}{
		{name: "nil cleanup returns immediately", nilCleanup: true, maxDuration: 50 * time.Millisecond},
		{name: "fast cleanup runs to completion", maxDuration: 50 * time.Millisecond},
		{name: "stuck cleanup returns after timeout instead of blocking forever", stuck: true, maxDuration: 500 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unblock := make(chan struct{})
			ran := make(chan struct{})
			defer close(unblock) // release a stuck cleanup goroutine at test end

			var cleanup func()
			switch {
			case tt.nilCleanup:
				cleanup = nil
			case tt.stuck:
				cleanup = func() { <-unblock } // models a hung Once.Do (git worktree remove stuck)
			default:
				cleanup = func() { close(ran) }
			}

			start := time.Now()
			runCleanupBounded(cleanup, 100*time.Millisecond)
			elapsed := time.Since(start)

			assert.Less(t, elapsed, tt.maxDuration, "runCleanupBounded must not block past its timeout")
			if !tt.nilCleanup && !tt.stuck {
				select {
				case <-ran:
				default:
					t.Fatal("cleanup should have run to completion")
				}
			}
		})
	}
}

// branchExists checks if a branch exists in the given git repository.
func branchExists(t *testing.T, dir, branch string) bool {
	t.Helper()
	cmd := exec.Command("git", "branch", "--list", branch)
	cmd.Dir = dir
	out, err := cmd.Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out)) != ""
}

// gitOut runs a git command in dir and returns its trimmed stdout.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	require.NoError(t, err, "git %v failed", args)
	return strings.TrimSpace(string(out))
}

// worktreeRun is the state archivePlan sees at the end of a worktree run: the plan ticked and
// committed on the feature branch, the main checkout still on the default branch.
type worktreeRun struct {
	mainDir    string
	wtPath     string
	mainGitSvc *git.Service
	wtGitSvc   *git.Service
	planRel    string
	wtPlanPath string
	preserve   *atomic.Bool
}

// setupWorktreeRun builds a main repo with a plan and the worktree production would create,
// then ticks and commits the plan on the feature branch as the task phase does. tracked
// controls whether the plan was committed on the default branch before the run.
func setupWorktreeRun(t *testing.T, tracked bool) worktreeRun {
	t.Helper()
	dir := setupTestRepo(t)
	planRel := filepath.Join("docs", "plans", "feature.md")
	planPath := filepath.Join(dir, planRel)
	require.NoError(t, os.MkdirAll(filepath.Dir(planPath), 0o750))
	require.NoError(t, os.WriteFile(planPath, []byte("# Feature\n\n### Task 1: do it\n\n- [ ] step\n"), 0o600))
	if tracked {
		runGit(t, dir, "add", planRel)
		runGit(t, dir, "commit", "-m", "add plan")
	}

	mainSvc, err := git.NewService(dir, noopLogger())
	require.NoError(t, err)
	wtPath, needsCommit, err := mainSvc.CreateWorktreeForPlan(planPath, "master", "")
	require.NoError(t, err)

	wtSvc, err := git.NewService(wtPath, noopLogger())
	require.NoError(t, err)
	if needsCommit {
		require.NoError(t, wtSvc.CommitPlanFile(planPath, mainSvc.Root()))
	}

	wtPlanPath := filepath.Join(wtPath, planRel)
	require.NoError(t, os.WriteFile(wtPlanPath, []byte("# Feature\n\n### Task 1: do it\n\n- [x] step\n"), 0o600))
	runGit(t, wtPath, "add", planRel)
	runGit(t, wtPath, "commit", "-m", "task 1 done")

	return worktreeRun{
		mainDir: dir, wtPath: wtPath, mainGitSvc: mainSvc, wtGitSvc: wtSvc,
		planRel: planRel, wtPlanPath: wtPlanPath, preserve: &atomic.Bool{},
	}
}

// archiveRequest mirrors the request runWithWorktree builds, so a reintroduced main-repo
// preference in archivePlan fails here rather than only in production.
func (r worktreeRun) archiveRequest(colors *progress.Colors) executePlanRequest {
	return executePlanRequest{
		PlanFile:   r.wtPlanPath,
		Mode:       processor.ModeFull,
		GitSvc:     r.wtGitSvc,
		Config:     &config.Config{MovePlanOnCompletion: true},
		Colors:     colors,
		WtPreserve: r.preserve,
	}
}

// #450: a worktree run archived the plan in the user's main checkout, on the default branch,
// and archived the untouched copy rather than the ticked one.
func TestArchivePlanWorktree(t *testing.T) {
	newLog := func(t *testing.T) *progress.Logger {
		t.Helper()
		chdirTemp(t)
		log, err := progress.NewLogger(progress.Config{
			PlanFile: "feature.md", Mode: "full", Branch: "feature", NoColor: true,
		}, testColors(), &status.PhaseHolder{})
		require.NoError(t, err)
		t.Cleanup(func() { _ = log.Close() })
		return log
	}

	for _, tracked := range []bool{true, false} {
		name := "untracked_plan_on_default_branch"
		if tracked {
			name = "tracked_plan_on_default_branch"
		}
		t.Run(name, func(t *testing.T) {
			run := setupWorktreeRun(t, tracked)
			log := newLog(t)
			mainHead := gitOut(t, run.mainDir, "rev-parse", "HEAD")
			mainStatus := gitOut(t, run.mainDir, "status", "--porcelain")

			archived, err := archivePlan(run.archiveRequest(testColors()), log)
			require.NoError(t, err)
			completedRel := filepath.Join("docs", "plans", "completed", "feature.md")
			assert.Equal(t, filepath.Join(run.wtPath, completedRel), archived)
			content := gitOut(t, run.wtPath, "show", "HEAD:"+filepath.ToSlash(completedRel))
			assert.Contains(t, content, "- [x] step", "feature branch must carry the ticked plan")

			tree := strings.Split(gitOut(t, run.wtPath, "ls-tree", "-r", "HEAD", "--name-only"), "\n")
			assert.NotContains(t, tree, filepath.ToSlash(run.planRel), "source must not survive on the feature branch")
			assert.Contains(t, tree, filepath.ToSlash(completedRel))

			assert.Equal(t, mainHead, gitOut(t, run.mainDir, "rev-parse", "HEAD"), "default branch must not gain a commit")
			assert.Equal(t, mainStatus, gitOut(t, run.mainDir, "status", "--porcelain"), "main checkout must be untouched")
			assert.NoFileExists(t, filepath.Join(run.mainDir, completedRel))

			if !tracked {
				body, readErr := os.ReadFile(filepath.Join(run.mainDir, run.planRel))
				require.NoError(t, readErr)
				assert.Contains(t, string(body), "- [ ] step", "the untracked main copy is the user's file and stays put")
			}

			cleanupWorktree(run.mainGitSvc, run.mainDir, run.wtPath, run.preserve)
			assert.NoDirExists(t, run.wtPath)
			assert.True(t, branchExists(t, run.mainDir, "feature"), "branch must survive worktree removal")
		})
	}

	// #439: a commit-msg hook can reject the archive commit, leaving the rename staged
	t.Run("rejected_commit_keeps_worktree", func(t *testing.T) {
		run := setupWorktreeRun(t, true)
		log := newLog(t)
		featureHead := gitOut(t, run.wtPath, "rev-parse", "HEAD")
		mainStatus := gitOut(t, run.mainDir, "status", "--porcelain")

		hooks := filepath.Join(run.mainDir, ".git", "hooks")
		require.NoError(t, os.MkdirAll(hooks, 0o750))
		writeExecutable(t, filepath.Join(hooks, "commit-msg"), "#!/bin/sh\nexit 1\n")

		archived, err := archivePlan(run.archiveRequest(testColors()), log)
		require.Error(t, err)
		assert.Empty(t, archived)
		assert.True(t, run.preserve.Load(), "a rejected archive must mark the worktree for retention")

		assert.Equal(t, featureHead, gitOut(t, run.wtPath, "rev-parse", "HEAD"), "feature branch must not advance")
		assert.Contains(t, gitOut(t, run.wtPath, "status", "--porcelain"), "docs/plans/completed/feature.md",
			"the staged rename must still be there to recover")
		assert.Equal(t, mainStatus, gitOut(t, run.mainDir, "status", "--porcelain"))

		cleanupWorktree(run.mainGitSvc, run.mainDir, run.wtPath, run.preserve)
		assert.DirExists(t, run.wtPath, "cleanup must not discard the staged rename")
	})

	// the worktree holds the only archived copy when the task stopped tracking the plan
	t.Run("move_without_commit_keeps_worktree", func(t *testing.T) {
		run := setupWorktreeRun(t, true)
		log := newLog(t)
		require.NoError(t, os.WriteFile(filepath.Join(run.wtPath, ".gitignore"), []byte("docs/plans/\n"), 0o600))
		runGit(t, run.wtPath, "rm", "--cached", run.planRel)
		runGit(t, run.wtPath, "add", ".gitignore")
		runGit(t, run.wtPath, "commit", "-m", "stop tracking plans")

		req := run.archiveRequest(testColors())
		archived, err := archivePlan(req, log)
		require.NoError(t, err)
		assert.NotEmpty(t, archived)
		assert.True(t, run.preserve.Load())

		output := captureStdout(t, func() {
			displayStats(req, log, log, git.DiffStats{}, "1s", "feature", archived, err)
		})
		assert.NotContains(t, output, "committed on branch")
		assert.NotContains(t, output, "plan archive did not complete")
		assert.Contains(t, output, "worktree kept at "+run.wtGitSvc.Root())

		stderrFile, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
		require.NoError(t, err)
		defer stderrFile.Close()
		origStderr := os.Stderr
		os.Stderr = stderrFile
		defer func() { os.Stderr = origStderr }()
		cleanupWorktree(run.mainGitSvc, run.mainDir, run.wtPath, run.preserve)

		assert.FileExists(t, filepath.Join(run.wtPath, "docs", "plans", "completed", "feature.md"))
		advice, err := os.ReadFile(stderrFile.Name())
		require.NoError(t, err)
		assert.Contains(t, string(advice), "git -C "+run.wtPath+" status --ignored and copy anything you need",
			"a plain git status does not show the ignored plan")
	})

	t.Run("already_archived_plan_releases_worktree", func(t *testing.T) {
		run := setupWorktreeRun(t, true)
		log := newLog(t)
		require.NoError(t, os.MkdirAll(filepath.Join(run.wtPath, "docs", "plans", "completed"), 0o750))
		runGit(t, run.wtPath, "mv", run.planRel, "docs/plans/completed/feature.md")
		runGit(t, run.wtPath, "commit", "-m", "archive plan")

		archived, err := archivePlan(run.archiveRequest(testColors()), log)
		require.NoError(t, err)
		assert.NotEmpty(t, archived)
		assert.False(t, run.preserve.Load())
	})

	t.Run("uncommitted_move_by_the_run_keeps_worktree", func(t *testing.T) {
		run := setupWorktreeRun(t, true)
		log := newLog(t)
		archivedPath := filepath.Join(run.wtPath, "docs", "plans", "completed", "feature.md")
		require.NoError(t, os.MkdirAll(filepath.Dir(archivedPath), 0o750))
		require.NoError(t, os.Rename(run.wtPlanPath, archivedPath))
		require.NoError(t, os.WriteFile(archivedPath, []byte("- [x] step\n- [x] last step\n"), 0o600))

		req := run.archiveRequest(testColors())
		archived, err := archivePlan(req, log)
		require.NoError(t, err)
		output := captureStdout(t, func() {
			displayStats(req, log, log, git.DiffStats{}, "1s", "feature", archived, err)
		})
		assert.NotContains(t, output, "committed on branch")
		assert.Contains(t, output, "worktree kept at "+run.wtGitSvc.Root())

		cleanupWorktree(run.mainGitSvc, run.mainDir, run.wtPath, run.preserve)
		content, err := os.ReadFile(filepath.Join(run.wtPath, "docs", "plans", "completed", "feature.md"))
		require.NoError(t, err)
		assert.Contains(t, string(content), "- [x] last step")
	})

	// archiving is best effort: a rejected commit must not turn a finished run into a failure
	t.Run("rejected_commit_keeps_run_green", func(t *testing.T) {
		run := setupWorktreeRun(t, true)

		// on Windows exec.LookPath only recognizes files with extensions in PATHEXT
		// (.exe/.cmd/.bat/...), so a shell-script shebang is not enough - write a .cmd.
		// the event needs no caret escaping: its < and > sit inside double quotes,
		// where cmd.exe already treats them literally.
		const doneEvent = `{"type":"assistant","message":{"content":` +
			`[{"type":"text","text":"<<<RALPHEX:ALL_TASKS_DONE>>>"}]}}`
		fake := filepath.Join(t.TempDir(), "fake-claude")
		if runtime.GOOS == "windows" {
			fake += ".cmd"
			writeExecutable(t, fake, "@echo off\r\necho "+doneEvent+"\r\n")
		} else {
			writeExecutable(t, fake, "#!/bin/sh\necho '"+doneEvent+"'\n")
		}

		hooks := filepath.Join(run.mainDir, ".git", "hooks")
		require.NoError(t, os.MkdirAll(hooks, 0o750))
		writeExecutable(t, filepath.Join(hooks, "commit-msg"), "#!/bin/sh\nexit 1\n")

		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(run.wtPath))
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		req := run.archiveRequest(testColors())
		req.Mode = processor.ModeTasksOnly
		req.Config.ClaudeCommand = fake
		req.DefaultBranch, req.BaseRef = "master", "master"

		output := captureStdout(t, func() {
			err = executePlan(t.Context(), opts{MaxIterations: 1, NoColor: true}, req)
		})
		require.NoError(t, err, "a failed archive must leave the run successful")
		assert.True(t, run.preserve.Load())
		assert.Contains(t, output, "worktree kept at "+run.wtGitSvc.Root())
		assert.Contains(t, output, "git -C "+run.wtGitSvc.Root()+" status --ignored")

		cleanupWorktree(run.mainGitSvc, run.mainDir, run.wtPath, run.preserve)
		assert.DirExists(t, run.wtPath)
	})
}

func TestPlanReviewFlags(t *testing.T) {
	o := parseTestOpts(t, "--plan-review", "docs/plans/x.md")
	assert.True(t, o.PlanReview)
	assert.Equal(t, "docs/plans/x.md", o.PlanFile)
	assert.Equal(t, processor.ModePlanReview, determineMode(o))
}

// planModeFixture is a repo with one plan file, the CWD set to the repo root, and a loaded config.
type planModeFixture struct {
	dir      string
	planFile string
	req      executePlanRequest
}

func setupPlanModeFixture(t *testing.T) planModeFixture {
	t.Helper()
	dir := setupTestRepo(t)
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	plansDir := filepath.Join(dir, "docs", "plans")
	require.NoError(t, os.MkdirAll(plansDir, 0o750))
	planFile := filepath.Join(plansDir, "feature.md")
	require.NoError(t, os.WriteFile(planFile, []byte("# Feature\n\n## Overview\nadd a feature\n\n### Task 1: do it\n- [ ] item\n"), 0o600))

	cfg, err := config.Load(t.TempDir())
	require.NoError(t, err)
	cfg.PlansDir = filepath.Join("docs", "plans")

	gitSvc, err := git.NewService(".", testColors().Info())
	require.NoError(t, err)

	return planModeFixture{
		dir:      dir,
		planFile: planFile,
		req: executePlanRequest{
			Mode:          processor.ModePlanReview,
			GitSvc:        gitSvc,
			Config:        cfg,
			Colors:        testColors(),
			DefaultBranch: "master",
			BaseRef:       "master",
		},
	}
}

// stubContinue replaces the continue question and the implementation step for one test.
// it returns a pointer to the plan path passed to the implementation step ("" when not called).
func stubContinue(t *testing.T, answer bool) *string {
	t.Helper()
	origConfirm, origImpl := confirmContinue, runImplementation
	t.Cleanup(func() { confirmContinue, runImplementation = origConfirm, origImpl })

	var got string
	confirmContinue = func(context.Context) bool { return answer }
	runImplementation = func(_ context.Context, _ opts, _ executePlanRequest, planFile string) error {
		got = planFile
		return nil
	}
	return &got
}

// stubReviewerAnswer replaces the input collector for one test. the plan review question gets
// reviewer as the answer and the findings question gets "None". it returns a pointer to the
// options offered by the reviewer question (nil when the question was not asked).
func stubReviewerAnswer(t *testing.T, reviewer string) *[]string {
	t.Helper()
	orig := newInputCollector
	t.Cleanup(func() { newInputCollector = orig })

	var offered []string
	newInputCollector = func(bool) processor.InputCollector {
		return &mocks.InputCollectorMock{
			AskQuestionFunc: func(_ context.Context, question string, options []string) (string, error) {
				if question == "Review the plan before implementation?" {
					offered = options
					return reviewer, nil
				}
				return "None", nil
			},
		}
	}
	return &offered
}

func TestPlanProcessorConfig(t *testing.T) {
	tests := []struct {
		name           string
		codexEnabled   bool
		toolFlagSet    bool
		wantCodex      bool
		wantToolFlagIn bool
	}{
		{name: "codex enabled", codexEnabled: true, wantCodex: true},
		{name: "codex disabled", codexEnabled: false, wantCodex: false},
		{name: "external tool flag set", codexEnabled: true, toolFlagSet: true, wantCodex: true, wantToolFlagIn: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := executePlanRequest{
				Config:  &config.Config{CodexEnabled: tc.codexEnabled, PlanModel: "opus", IterationDelayMs: 7},
				BaseRef: "develop",
			}
			o := opts{NoColor: true, Debug: true, externalReviewToolSet: tc.toolFlagSet}

			for _, mode := range []processor.Mode{processor.ModePlan, processor.ModePlanReview} {
				cfg := planProcessorConfig(o, req, processor.Config{Mode: mode, PlanFile: "p.md", MaxIterations: 3})

				assert.Equal(t, mode, cfg.Mode)
				assert.Equal(t, "p.md", cfg.PlanFile)
				assert.Equal(t, 3, cfg.MaxIterations)
				assert.Equal(t, tc.wantCodex, cfg.CodexEnabled, "external reviewer availability depends on CodexEnabled")
				assert.Equal(t, tc.wantToolFlagIn, cfg.ExternalReviewToolSet)
				assert.Equal(t, "opus", cfg.TaskModel)
				assert.Equal(t, "develop", cfg.DefaultBranch)
				assert.Equal(t, 7, cfg.IterationDelayMs)
				assert.True(t, cfg.Debug)
				assert.True(t, cfg.NoColor)
				assert.Same(t, req.Config, cfg.AppConfig)
			}
		})
	}
}

func TestRunHeaderParams_PlanReview(t *testing.T) {
	cfg := &config.Config{PlanModel: "opus:high", TaskModel: "sonnet"}

	p := runHeaderParams(opts{}, cfg, processor.ModePlanReview)

	assert.Equal(t, "opus:high", p.PlanModel)
	assert.Empty(t, p.TaskModel)
}

func TestRunPlanReviewMode(t *testing.T) {
	t.Run("explicit plan file, no branch or worktree, continue no", func(t *testing.T) {
		fx := setupPlanModeFixture(t)
		stubReviewerAnswer(t, "Skip review")
		impl := stubContinue(t, false)

		err := runPlanReviewMode(t.Context(), opts{PlanFile: fx.planFile, NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
		require.NoError(t, err)

		assert.Empty(t, *impl, "answering no must not start implementation")
		branch, err := fx.req.GitSvc.CurrentBranch()
		require.NoError(t, err)
		assert.Equal(t, "master", branch, "plan-review mode must not create a branch")
		assert.NoDirExists(t, filepath.Join(fx.dir, ".ralphex", "worktrees"))
		assert.FileExists(t, filepath.Join(fx.dir, ".ralphex", "progress", "progress-feature-plan-review.txt"))
	})

	t.Run("ensures local gitignore", func(t *testing.T) {
		fx := setupPlanModeFixture(t)
		stubReviewerAnswer(t, "Skip review")
		stubContinue(t, false)

		err := runPlanReviewMode(t.Context(), opts{PlanFile: fx.planFile, NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
		require.NoError(t, err)

		out, err := exec.Command("git", "-C", fx.dir, "check-ignore", ".ralphex/progress/x.txt").CombinedOutput()
		require.NoError(t, err, "progress dir must be ignored: %s", out)
	})

	t.Run("selector picks the only plan", func(t *testing.T) {
		fx := setupPlanModeFixture(t)
		stubReviewerAnswer(t, "Skip review")
		impl := stubContinue(t, true)

		err := runPlanReviewMode(t.Context(), opts{NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
		require.NoError(t, err)

		resolvedPlan, err := filepath.EvalSymlinks(fx.planFile)
		require.NoError(t, err)
		resolvedGot, err := filepath.EvalSymlinks(*impl)
		require.NoError(t, err)
		assert.Equal(t, resolvedPlan, resolvedGot, "continue yes must pass the selected plan to the shared helper")
	})

	t.Run("continue yes calls shared helper with plan path", func(t *testing.T) {
		fx := setupPlanModeFixture(t)
		stubReviewerAnswer(t, "Skip review")
		impl := stubContinue(t, true)

		err := runPlanReviewMode(t.Context(), opts{PlanFile: fx.planFile, NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
		require.NoError(t, err)

		assert.NotEmpty(t, *impl)
		assert.True(t, filepath.IsAbs(*impl))
	})

	t.Run("missing plan file is an error", func(t *testing.T) {
		fx := setupPlanModeFixture(t)
		stubReviewerAnswer(t, "Skip review")
		impl := stubContinue(t, true)

		err := runPlanReviewMode(t.Context(), opts{PlanFile: filepath.Join(fx.dir, "nope.md"), NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))

		require.Error(t, err)
		assert.Contains(t, err.Error(), "select plan")
		assert.Empty(t, *impl)
	})

	t.Run("run error is wrapped and the progress log is marked failed", func(t *testing.T) {
		fx := setupPlanModeFixture(t)
		stubReviewerAnswer(t, "Skip review")
		impl := stubContinue(t, true)
		// a directory in place of the plan file makes the runner fail reading the plan overview
		badPlan := filepath.Join(fx.dir, "docs", "plans", "dirplan.md")
		require.NoError(t, os.MkdirAll(badPlan, 0o750))

		err := runPlanReviewMode(t.Context(), opts{PlanFile: badPlan, NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))

		require.Error(t, err)
		assert.Contains(t, err.Error(), "plan review")
		assert.Empty(t, *impl)
		data, readErr := os.ReadFile(filepath.Join(fx.dir, ".ralphex", "progress", "progress-dirplan-plan-review.txt"))
		require.NoError(t, readErr)
		assert.Contains(t, string(data), "Failed:")
	})
}

// writeFakeCodexReview writes a fake codex command that records each call and prints NO ISSUES FOUND.
func writeFakeCodexReview(t *testing.T, marker string) string {
	t.Helper()
	fake := filepath.Join(t.TempDir(), "fake-codex")
	writeExecutable(t, fake, "#!/bin/sh\necho called >> '"+marker+"'\necho 'NO ISSUES FOUND'\n")
	return fake
}

func TestRunPlanReviewMode_ExternalReviewer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake codex")
	}
	fx := setupPlanModeFixture(t)
	offered := stubReviewerAnswer(t, "External reviewer")
	marker := filepath.Join(t.TempDir(), "codex-calls")
	fx.req.Config.CodexEnabled = true
	fx.req.Config.CodexCommand = writeFakeCodexReview(t, marker)
	stubContinue(t, false)

	err := runPlanReviewMode(t.Context(), opts{PlanFile: fx.planFile, NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	require.NoError(t, err)

	// the external reviewer is only available when CodexEnabled reaches the processor
	assert.FileExists(t, marker, "the chosen external reviewer must run the codex command")
	assert.Equal(t, []string{"External reviewer", "Same agent", "Skip review"}, *offered, "External reviewer is listed first")

	// the progress file keeps the round section and the review result
	data, readErr := os.ReadFile(filepath.Join(fx.dir, ".ralphex", "progress", "progress-feature-plan-review.txt"))
	require.NoError(t, readErr)
	assert.Contains(t, string(data), "plan review round 1")
	assert.Contains(t, string(data), "plan review found no issues")
}

func TestRunPlanReviewMode_ProgressKeepsWarningAndRawOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake codex")
	}
	fx := setupPlanModeFixture(t)
	stubReviewerAnswer(t, "External reviewer")
	fx.req.Config.CodexEnabled = true
	fake := filepath.Join(t.TempDir(), "fake-codex")
	writeExecutable(t, fake, "#!/bin/sh\necho 'the plan looks odd but has no list'\n")
	fx.req.Config.CodexCommand = fake
	stubContinue(t, false)

	err := runPlanReviewMode(t.Context(), opts{PlanFile: fx.planFile, NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	require.NoError(t, err)

	data, readErr := os.ReadFile(filepath.Join(fx.dir, ".ralphex", "progress", "progress-feature-plan-review.txt"))
	require.NoError(t, readErr)
	assert.Contains(t, string(data), "no findings in the expected format")
	assert.Contains(t, string(data), "the plan looks odd but has no list")
}

func TestRunPlanReviewMode_CodexExecutorHidesExternalReviewer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake codex")
	}
	fx := setupPlanModeFixture(t)
	offered := stubReviewerAnswer(t, "External reviewer")
	marker := filepath.Join(t.TempDir(), "codex-calls")
	fx.req.Config.Executor = config.ExecutorCodex
	fx.req.Config.CodexEnabled = true
	fx.req.Config.CodexCommand = writeFakeCodexReview(t, marker)
	stubContinue(t, false)

	err := runPlanReviewMode(t.Context(), opts{PlanFile: fx.planFile, NoColor: true}, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	require.NoError(t, err)

	assert.NoFileExists(t, marker, "the external reviewer is not available under the codex executor")
	assert.Equal(t, []string{"Same agent", "Skip review"}, *offered, "the codex executor must not offer External reviewer")
}

func TestRunPlanMode_ExternalReviewerAndContinue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupPlanModeFixture(t)
	stubReviewerAnswer(t, "External reviewer")
	fx.req.Mode = processor.ModePlan
	marker := filepath.Join(t.TempDir(), "codex-calls")
	fx.req.Config.CodexEnabled = true
	fx.req.Config.CodexCommand = writeFakeCodexReview(t, marker)

	// fake claude planner: writes a new plan file, then reports PLAN_READY
	newPlan := filepath.Join(fx.dir, "docs", "plans", "created.md")
	const readyEvent = `{"type":"assistant","message":{"content":` +
		`[{"type":"text","text":"<<<RALPHEX:PLAN_READY>>>"}]}}`
	fakeClaude := filepath.Join(t.TempDir(), "fake-claude")
	writeExecutable(t, fakeClaude, "#!/bin/sh\ncat > /dev/null\nprintf '# Created\\n\\n## Overview\\nx\\n' > '"+newPlan+"'\necho '"+readyEvent+"'\n")
	fx.req.Config.ClaudeCommand = fakeClaude
	impl := stubContinue(t, true)

	err := runPlanMode(t.Context(), opts{PlanDescription: "make a thing", NoColor: true, MaxIterations: 2}, fx.req,
		plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	require.NoError(t, err)

	assert.FileExists(t, marker, "external reviewer must be offered and run in plan mode")
	assert.NotEmpty(t, *impl, "continue yes must use the shared implementation helper")
	assert.Equal(t, "created.md", filepath.Base(*impl))

	// the progress file of plan mode keeps the review output too
	files, globErr := filepath.Glob(filepath.Join(fx.dir, ".ralphex", "progress", "progress-plan-*.txt"))
	require.NoError(t, globErr)
	require.NotEmpty(t, files)
	data, readErr := os.ReadFile(files[0])
	require.NoError(t, readErr)
	assert.Contains(t, string(data), "plan review found no issues")
}

// a plan run whose session dies keeps the session record beside its progress file, and the next run
// with the same description resumes that session. the fake is named claude, so the executor can resume.
func TestRunPlanMode_RestartResumesPlanSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupPlanModeFixture(t)
	stubReviewerAnswer(t, "Skip review")
	impl := stubContinue(t, false)
	fx.req.Mode = processor.ModePlan

	// fake claude: every call records its session flags. the first call dies, the second writes a
	// plan file and reports PLAN_READY
	newPlan := filepath.Join(fx.dir, "docs", "plans", "created.md")
	flagsFile := filepath.Join(t.TempDir(), "session-flags")
	died := filepath.Join(t.TempDir(), "died")
	const readyEvent = `{"type":"assistant","message":{"content":` +
		`[{"type":"text","text":"<<<RALPHEX:PLAN_READY>>>"}]}}`
	fakeClaude := filepath.Join(t.TempDir(), "claude")
	writeExecutable(t, fakeClaude, "#!/bin/sh\ncat > /dev/null\n"+
		"while [ $# -gt 0 ]; do case \"$1\" in --session-id|--resume) echo \"$1 $2\" >> '"+flagsFile+"';; esac; shift; done\n"+
		"if [ ! -f '"+died+"' ]; then touch '"+died+"'; exit 1; fi\n"+
		"printf '# Created\\n\\n## Overview\\nx\\n' > '"+newPlan+"'\necho '"+readyEvent+"'\n")
	fx.req.Config.ClaudeCommand = fakeClaude
	o := opts{PlanDescription: "make a thing", NoColor: true, MaxIterations: 2}
	selector := plan.NewSelector(fx.req.Config.PlansDir, testColors())

	require.Error(t, runPlanMode(t.Context(), o, fx.req, selector))

	progressFiles, err := filepath.Glob(filepath.Join(fx.dir, ".ralphex", "progress", "progress-plan-*.txt"))
	require.NoError(t, err)
	require.Len(t, progressFiles, 1)
	store := sessionrec.NewStore(progressFiles[0])
	rec, ok, err := store.Read()
	require.NoError(t, err)
	require.True(t, ok, "the interrupted plan session keeps its record")
	assert.Equal(t, status.PhasePlan, rec.Phase)
	assert.Equal(t, "iteration", rec.Step)

	require.NoError(t, runPlanMode(t.Context(), o, fx.req, selector))

	assert.Empty(t, *impl, "continue no must not start the implementation")
	data, err := os.ReadFile(flagsFile) //nolint:gosec // test reads its own temp file
	require.NoError(t, err)
	assert.Equal(t, []string{"--session-id " + rec.SessionID, "--resume " + rec.SessionID},
		strings.Split(strings.TrimSpace(string(data)), "\n"))
	_, ok, err = store.Read()
	require.NoError(t, err)
	assert.False(t, ok, "PLAN_READY deletes the record")
	logData, err := os.ReadFile(progressFiles[0])
	require.NoError(t, err)
	assert.Contains(t, string(logData), "resuming the interrupted plan session of the previous run")
	assert.NotContains(t, string(logData), rec.SessionID, "the progress log never holds a session id")
}

// Ctrl+C at the continue question keeps the plan state, so a restart asks again for the written plan.
func TestRunPlanMode_InterruptedContinueQuestionKeepsPlanState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	const readyEvent = `{"type":"assistant","message":{"content":` +
		`[{"type":"text","text":"<<<RALPHEX:PLAN_READY>>>"}]}}`
	fx := setupPlanModeFixture(t)
	fx.req.Mode = processor.ModePlan
	newPlan := filepath.Join(fx.dir, "docs", "plans", "created.md")
	callsFile := filepath.Join(t.TempDir(), "calls")
	fakeClaude := filepath.Join(t.TempDir(), "claude")
	writeExecutable(t, fakeClaude, "#!/bin/sh\ncat > /dev/null\necho call >> '"+callsFile+"'\nsleep 0.1\n"+
		"printf '# Created\\n\\n## Overview\\nx\\n' > '"+newPlan+"'\necho '"+readyEvent+"'\n")
	fx.req.Config.ClaudeCommand = fakeClaude
	stubReviewerAnswer(t, "Skip review")
	impl := stubContinue(t, true)
	o := opts{PlanDescription: "make a thing", NoColor: true, MaxIterations: 2}
	selector := plan.NewSelector(fx.req.Config.PlansDir, testColors())

	// Ctrl+C at the continue question cancels the context and the question returns "no"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answerYes := confirmContinue
	confirmContinue = func(context.Context) bool {
		cancel()
		return false
	}
	require.NoError(t, runPlanMode(ctx, o, fx.req, selector))
	require.Empty(t, *impl)

	confirmContinue = answerYes
	require.NoError(t, runPlanMode(t.Context(), o, fx.req, selector))

	assert.Equal(t, "created.md", filepath.Base(*impl), "the restart asks again for the written plan")
	data, err := os.ReadFile(callsFile) //nolint:gosec // test reads its own temp file
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(data), "call"), "the restart starts no planner session")
}

// a plan that the earlier process wrote reaches the plan review and then the continue question,
// whether that process died before or after PLAN_READY.
func TestRunPlanMode_RestartUsesWrittenPlan(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	const readyEvent = `{"type":"assistant","message":{"content":` +
		`[{"type":"text","text":"<<<RALPHEX:PLAN_READY>>>"}]}}`
	tests := []struct {
		name         string
		diesAtReview bool // the first run ends at the review question, after PLAN_READY
		wantCalls    int  // planner sessions of both runs
	}{
		{name: "died before PLAN_READY", wantCalls: 2},
		{name: "died after PLAN_READY", diesAtReview: true, wantCalls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupPlanModeFixture(t)
			fx.req.Mode = processor.ModePlan
			newPlan := filepath.Join(fx.dir, "docs", "plans", "created.md")
			callsFile := filepath.Join(t.TempDir(), "calls")
			// the first call writes the plan. it then reports PLAN_READY or dies. later calls only report
			firstEnd := "exit 1"
			if tc.diesAtReview {
				firstEnd = "echo '" + readyEvent + "'; exit 0"
			}
			fakeClaude := filepath.Join(t.TempDir(), "claude")
			writeExecutable(t, fakeClaude, "#!/bin/sh\ncat > /dev/null\n"+
				"if [ ! -f '"+callsFile+"' ]; then echo call >> '"+callsFile+"'; sleep 0.1; "+
				"printf '# Created\\n\\n## Overview\\nx\\n' > '"+newPlan+"'; "+firstEnd+"; fi\n"+
				"echo call >> '"+callsFile+"'\necho '"+readyEvent+"'\n")
			fx.req.Config.ClaudeCommand = fakeClaude

			origCollector := newInputCollector
			t.Cleanup(func() { newInputCollector = origCollector })
			reviewOffers := 0
			newInputCollector = func(bool) processor.InputCollector {
				return &mocks.InputCollectorMock{
					AskQuestionFunc: func(context.Context, string, []string) (string, error) {
						reviewOffers++
						if tc.diesAtReview && reviewOffers == 1 {
							return "", errors.New("terminal closed")
						}
						return "Skip review", nil
					},
				}
			}
			impl := stubContinue(t, true)
			o := opts{PlanDescription: "make a thing", NoColor: true, MaxIterations: 2}
			selector := plan.NewSelector(fx.req.Config.PlansDir, testColors())

			require.Error(t, runPlanMode(t.Context(), o, fx.req, selector))
			require.Empty(t, *impl)
			require.NoError(t, runPlanMode(t.Context(), o, fx.req, selector))

			wantOffers := 1
			if tc.diesAtReview {
				wantOffers = 2
			}
			assert.Equal(t, wantOffers, reviewOffers, "the restart offers the plan review")
			assert.Equal(t, "created.md", filepath.Base(*impl), "the restart asks to continue with the written plan")
			data, err := os.ReadFile(callsFile) //nolint:gosec // test reads its own temp file
			require.NoError(t, err)
			assert.Len(t, strings.Fields(string(data)), tc.wantCalls)
		})
	}
}

// --plan-review keeps no session record, also with a command that can resume
func TestRunPlanReviewMode_KeepsNoSessionRecord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupPlanModeFixture(t)
	stubReviewerAnswer(t, "Same agent")
	stubContinue(t, false)
	const noIssues = `{"type":"assistant","message":{"content":[{"type":"text","text":"NO ISSUES FOUND"}]}}`
	fakeClaude := filepath.Join(t.TempDir(), "claude")
	writeExecutable(t, fakeClaude, "#!/bin/sh\ncat > /dev/null\necho '"+noIssues+"'\n")
	fx.req.Config.ClaudeCommand = fakeClaude

	err := runPlanReviewMode(t.Context(), opts{PlanFile: fx.planFile, NoColor: true}, fx.req,
		plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	require.NoError(t, err)

	records, globErr := filepath.Glob(filepath.Join(fx.dir, ".ralphex", "progress", "session-*"))
	require.NoError(t, globErr)
	assert.Empty(t, records)
}

func TestRunRoutesPlanReviewMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake codex")
	}
	skipIfClaudeNotAvailable(t)
	fx := setupPlanModeFixture(t)
	stubReviewerAnswer(t, "External reviewer")
	impl := stubContinue(t, false)
	marker := filepath.Join(t.TempDir(), "codex-calls")
	configDir := t.TempDir()
	cfgText := "codex_command = " + writeFakeCodexReview(t, marker) + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "config"), []byte(cfgText), 0o600))

	o := opts{PlanReview: true, PlanFile: fx.planFile, NoColor: true, ConfigDir: configDir}
	err := run(t.Context(), o)
	require.NoError(t, err)

	assert.Empty(t, *impl)
	assert.FileExists(t, marker, "run must route --plan-review to the review with the external reviewer available")
	assert.FileExists(t, filepath.Join(fx.dir, ".ralphex", "progress", "progress-feature-plan-review.txt"))
	branch, err := fx.req.GitSvc.CurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, "master", branch, "plan-review mode must not create a branch")
}

func TestPrintStartupInfo_PlanReview(t *testing.T) {
	out := captureStdout(t, func() {
		printStartupInfo(startupInfo{
			PlanFile: "docs/plans/feature.md", Branch: "master", Mode: processor.ModePlanReview,
			MaxIterations: 5, ProgressPath: "progress-feature-plan-review.txt",
		}, testColors())
	})

	assert.Contains(t, out, "starting plan review")
	assert.Contains(t, out, "feature.md")
}

func TestContinueWithImplementation(t *testing.T) {
	setup := func(t *testing.T) (string, string, *git.Service) {
		t.Helper()
		dir := setupTestRepo(t)
		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(dir))
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "plans"), 0o750))
		planPath := filepath.Join(dir, "docs", "plans", "cont-plan.md")
		require.NoError(t, os.WriteFile(planPath, []byte("# Cont\n"), 0o600))
		runGit(t, dir, "add", "docs/plans/cont-plan.md")
		runGit(t, dir, "commit", "-m", "add plan")

		gitSvc, err := git.NewService(dir, noopLogger())
		require.NoError(t, err)
		return dir, planPath, gitSvc
	}

	t.Run("worktree_mode_returns_worktree_error", func(t *testing.T) {
		dir, planPath, gitSvc := setup(t)
		// pre-create worktree dir to force an "already exists" error
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".ralphex", "worktrees", "cont-plan"), 0o750))

		err := continueWithImplementation(t.Context(), opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
			GitSvc: gitSvc, Config: &config.Config{WorktreeEnabled: true}, Colors: testColors(),
			DefaultBranch: "master", WtCleanup: &worktreeCleanupFn{},
		}, planPath)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "create worktree")
	})

	t.Run("branch_mode_returns_branch_error", func(t *testing.T) {
		dir, planPath, gitSvc := setup(t)
		// a dirty tracked file makes branch creation fail in in-place mode
		require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("# dirty\n"), 0o600))

		err := continueWithImplementation(t.Context(), opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
			GitSvc: gitSvc, Config: &config.Config{}, Colors: testColors(), DefaultBranch: "master",
		}, planPath)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "create branch for plan")
	})

	t.Run("branch_mode_keeps_branch_override", func(t *testing.T) {
		dir, planPath, gitSvc := setup(t)
		require.NoError(t, gitSvc.EnsureLocalGitignore())
		require.NoError(t, os.WriteFile(planPath, []byte("# Cont\n\n### Task 1: x\n- [ ] y\n"), 0o600))
		runGit(t, dir, "commit", "-am", "add task")

		// a canceled context stops the execution right after the git setup, before any model session
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := continueWithImplementation(ctx, opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
			GitSvc: gitSvc, Config: &config.Config{}, Colors: testColors(), DefaultBranch: "master",
			BranchOverride: "story-x",
		}, planPath)
		require.ErrorIs(t, err, context.Canceled)

		// a later "ralphex <plan> --branch=story-x" run must find the restart files of this run
		assert.FileExists(t, filepath.Join(dir, ".ralphex", "progress", "progress-story-x.txt"))
		assert.NoFileExists(t, filepath.Join(dir, ".ralphex", "progress", "progress-cont-plan.txt"))
	})
}

func TestStoryFlags(t *testing.T) {
	o := parseTestOpts(t, "--story=2", "docs/designs/x.md")
	assert.Equal(t, "2", o.Story)
	assert.Equal(t, "docs/designs/x.md", o.PlanFile)
	assert.Equal(t, processor.ModePlan, determineMode(o))
	require.NoError(t, validateFlags(o))

	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "empty value", args: []string{"--story="}, wantErr: "--story needs a story id"},
		{name: "blank value", args: []string{"--story= "}, wantErr: "--story needs a story id"},
		{name: "plan", args: []string{"--story=2", "--plan=x"}, wantErr: "--story flag conflicts with --plan;"},
		{name: "plan and epic", args: []string{"--story=2", "--plan=x", "e.md"}, wantErr: "--story flag conflicts with --plan;"},
		{name: "plan review", args: []string{"--story=2", "--plan-review"}, wantErr: "conflicts with --plan-review"},
		{name: "review", args: []string{"--story=2", "--review"}, wantErr: "conflicts with --review"},
		{name: "external only", args: []string{"--story=2", "--external-only"}, wantErr: "conflicts with --external-only"},
		{name: "codex only", args: []string{"--story=2", "--codex-only"}, wantErr: "conflicts with --codex-only"},
		{name: "tasks only", args: []string{"--story=2", "--tasks-only"}, wantErr: "conflicts with --tasks-only"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, validateFlags(parseTestOpts(t, tc.args...)), tc.wantErr)
		})
	}

	t.Run("story is not watch-only mode", func(t *testing.T) {
		assert.False(t, isWatchOnlyMode(opts{Serve: true, Watch: []string{"."}, Story: "2"}, nil))
		assert.True(t, isWatchOnlyMode(opts{Serve: true, Watch: []string{"."}}, nil))
	})
}

// storyFixture is a plan mode fixture in plan creation mode with one valid, uncommitted epic.
type storyFixture struct {
	planModeFixture
	epicFile string // absolute path of the epic in docs/designs
	epicText string
}

func setupStoryFixture(t *testing.T) storyFixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "pkg", "design", "testdata", "epic.md"))
	require.NoError(t, err)

	fx := storyFixture{planModeFixture: setupPlanModeFixture(t), epicText: string(data)}
	fx.req.Mode = processor.ModePlan
	fx.epicFile = filepath.Join(fx.req.GitSvc.Root(), "docs", "designs", "20260101-export.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(fx.epicFile), 0o750))
	require.NoError(t, os.WriteFile(fx.epicFile, data, 0o600))
	return fx
}

// fakePlanner points the config at a claude fake that saves its prompt and arguments, writes a plan
// file and reports PLAN_READY. it returns the paths of the saved prompt and arguments.
func (fx storyFixture) fakePlanner(t *testing.T) (command, promptFile, argsFile string) {
	t.Helper()
	const readyEvent = `{"type":"assistant","message":{"content":` +
		`[{"type":"text","text":"<<<RALPHEX:PLAN_READY>>>"}]}}`
	dir := t.TempDir()
	command, promptFile, argsFile = filepath.Join(dir, "fake-claude"), filepath.Join(dir, "prompt"), filepath.Join(dir, "args")
	newPlan := filepath.Join(fx.dir, "docs", "plans", "created.md")
	writeExecutable(t, command, "#!/bin/sh\ncat > '"+promptFile+"'\necho \"$@\" > '"+argsFile+"'\n"+
		"printf '# Created\\n\\n## Overview\\nx\\n' > '"+newPlan+"'\necho '"+readyEvent+"'\n")
	fx.req.Config.ClaudeCommand = command
	return command, promptFile, argsFile
}

// stubImplementationRequest answers yes to the continue question and records the request and the plan
// of the implementation step.
func stubImplementationRequest(t *testing.T) *executePlanRequest {
	t.Helper()
	stubContinue(t, true)
	got := &executePlanRequest{}
	runImplementation = func(_ context.Context, _ opts, req executePlanRequest, planFile string) error {
		*got = req
		got.PlanFile = planFile
		return nil
	}
	return got
}

func TestRunStoryMode_StopsBeforeModelSession(t *testing.T) {
	tests := []struct {
		name    string
		story   string
		epic    func(string) string // changes the valid epic
		file    string              // epic argument, relative to the repo root
		wantErr []string
	}{
		{
			name: "check problems", story: "2",
			epic: func(s string) string { return strings.Replace(s, "## Non-goals", "## Other", 1) },
			wantErr: []string{
				"epic docs/designs/20260101-export.md is not ready, fix these problems and run the command again:\n- ",
				"Non-goals",
			},
		},
		{
			name: "unknown id", story: "9",
			wantErr: []string{`has no story "9", pass one of these ids with --story: 1, 2, 3`},
		},
		{
			name: "missing epic file", story: "2", file: "docs/designs/none.md",
			wantErr: []string{"select epic: epic file not found: docs/designs/none.md"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupStoryFixture(t)
			if tc.epic != nil {
				require.NoError(t, os.WriteFile(fx.epicFile, []byte(tc.epic(fx.epicText)), 0o600))
			}
			var asked bool
			orig := newInputCollector
			t.Cleanup(func() { newInputCollector = orig })
			newInputCollector = func(bool) processor.InputCollector {
				asked = true // created right before the first executor call
				return &mocks.InputCollectorMock{}
			}

			err := runStoryMode(t.Context(), opts{Story: tc.story, PlanFile: tc.file, NoColor: true}, fx.req,
				plan.NewSelector(fx.req.Config.PlansDir, testColors()))
			require.Error(t, err)
			for _, want := range tc.wantErr {
				assert.Contains(t, err.Error(), want)
			}
			assert.False(t, asked, "plan creation must not start")
			assert.NoDirExists(t, filepath.Join(fx.dir, ".ralphex", "progress"))
		})
	}
}

func TestRunStoryMode_PlansTheStory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	tests := []struct {
		name string
		file string // epic argument; empty uses the selector
	}{
		{name: "selector without a file"},
		{name: "relative epic path", file: filepath.Join("docs", "designs", "20260101-export.md")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupStoryFixture(t)
			stubReviewerAnswer(t, "Skip review")
			impl := stubImplementationRequest(t)
			_, promptFile, _ := fx.fakePlanner(t)

			var err error
			out := captureStdout(t, func() {
				err = runStoryMode(t.Context(), opts{Story: "2", PlanFile: tc.file, NoColor: true, MaxIterations: 2}, fx.req,
					plan.NewSelector(fx.req.Config.PlansDir, testColors()))
			})
			require.NoError(t, err)

			assert.Contains(t, out, "story 2: CSV export")
			assert.Contains(t, out, "depends on: 1")
			prompt, err := os.ReadFile(promptFile) //nolint:gosec // test reads its own temp file
			require.NoError(t, err)
			for _, want := range []string{
				"one story of the epic docs/designs/20260101-export.md",
				"Scope: Write the CSV exporter:",
				"Depends on: 1 (merged before this story starts).",
				"Done when: `export --format=csv` writes a file that a spreadsheet opens.",
			} {
				assert.Contains(t, string(prompt), want)
			}
			assert.FileExists(t, filepath.Join(fx.dir, ".ralphex", "progress", "progress-story-20260101-export-2.txt"))
			assert.Equal(t, fx.epicFile, impl.EpicFile, "the epic path must be absolute")
			assert.Equal(t, "created.md", filepath.Base(impl.PlanFile))
		})
	}
}

func TestRunStoryMode_EpicOutsideRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupStoryFixture(t)
	require.NoError(t, os.Remove(fx.epicFile))
	outside := filepath.Join(t.TempDir(), "outside.md")
	require.NoError(t, os.WriteFile(outside, []byte(fx.epicText), 0o600))
	stubReviewerAnswer(t, "Skip review")
	impl := stubImplementationRequest(t)
	_, promptFile, _ := fx.fakePlanner(t)

	err := runStoryMode(t.Context(), opts{Story: "1", PlanFile: outside, NoColor: true, MaxIterations: 2}, fx.req,
		plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	require.NoError(t, err)

	prompt, err := os.ReadFile(promptFile) //nolint:gosec // test reads its own temp file
	require.NoError(t, err)
	assert.Contains(t, string(prompt), "one story of the epic "+outside)
	assert.Empty(t, impl.EpicFile, "no git call may get an epic outside the repository")
	assert.NotEmpty(t, impl.PlanFile)
}

func TestRepoRelPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	root := filepath.Join(base, "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o750))
	inside, outside := filepath.Join(root, "docs", "epic.md"), filepath.Join(base, "outside.md")
	require.NoError(t, os.WriteFile(inside, []byte("# Epic"), 0o600))
	require.NoError(t, os.WriteFile(outside, []byte("# Epic"), 0o600))
	require.NoError(t, os.Symlink(root, filepath.Join(base, "repo-link")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "docs", "out-link.md")))
	require.NoError(t, os.Symlink(inside, filepath.Join(root, "docs", "in-link.md")))

	tests := []struct {
		name, path, want string
		inside           bool
	}{
		{name: "inside", path: inside, want: "docs/epic.md", inside: true},
		{name: "through a linked repository directory", path: filepath.Join(base, "repo-link", "docs", "epic.md"),
			want: "docs/epic.md", inside: true},
		{name: "link to a file of the repository", path: filepath.Join(root, "docs", "in-link.md"),
			want: "docs/epic.md", inside: true},
		{name: "link that points out", path: filepath.Join(root, "docs", "out-link.md")},
		{name: "outside", path: outside},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rel, ok := repoRelPath(root, tc.path)
			assert.Equal(t, tc.inside, ok)
			assert.Equal(t, tc.want, rel)
		})
	}
}

func TestRunRoutesStoryMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupStoryFixture(t)
	stubReviewerAnswer(t, "Skip review")
	impl := stubContinue(t, false)
	command, _, argsFile := fx.fakePlanner(t)
	configDir := t.TempDir()
	cfgText := "claude_command = " + command + "\nplan_model = opus\ntask_model = sonnet\n"
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "config"), []byte(cfgText), 0o600))

	require.NoError(t, run(t.Context(), opts{Story: "2", NoColor: true, ConfigDir: configDir, MaxIterations: 2}))

	assert.Empty(t, *impl)
	args, err := os.ReadFile(argsFile) //nolint:gosec // test reads its own temp file
	require.NoError(t, err)
	assert.Contains(t, string(args), "--model opus", "a story run plans with plan_model")
	assert.FileExists(t, filepath.Join(fx.dir, ".ralphex", "progress", "progress-story-20260101-export-2.txt"))
}

func TestContinueWithImplementation_EpicGoesWithStory(t *testing.T) {
	const epicPath, planPath = "docs/designs/20260101-export.md", "docs/plans/feature.md"
	tests := []struct {
		name     string
		worktree bool
		override string // --branch value
	}{
		{name: "branch mode"},
		{name: "worktree mode", worktree: true},
		{name: "worktree mode with branch override", worktree: true, override: "story-x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupStoryFixture(t)
			require.NoError(t, fx.req.GitSvc.EnsureLocalGitignore())
			fx.req.Config.WorktreeEnabled = tc.worktree
			fx.req.WtCleanup = &worktreeCleanupFn{}
			fx.req.EpicFile = fx.epicFile
			fx.req.BranchOverride = tc.override
			branch := cmp.Or(tc.override, "feature")
			head := gitOut(t, fx.dir, "rev-parse", "master")

			// a canceled context stops the execution right after the git setup, before any model session
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err := continueWithImplementation(ctx, opts{MaxIterations: 1, NoColor: true}, fx.req, fx.planFile)
			require.ErrorIs(t, err, context.Canceled)

			files := gitOut(t, fx.dir, "ls-tree", "-r", "--name-only", branch)
			assert.Contains(t, files, planPath)
			assert.Contains(t, files, epicPath)
			assert.Equal(t, head, gitOut(t, fx.dir, "rev-parse", "master"), "no commit on the default branch")
		})
	}
}

func TestRunStoryMode_UncommittedEpicMessages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	const (
		epicLine = "the epic is not committed: the story run commits it with the plan on the story branch"
		newPlan  = "docs/plans/created.md"
		epic     = "docs/designs/20260101-export.md"
		files    = `"` + newPlan + `" "` + epic + `"`
	)
	tests := []struct {
		name      string
		worktree  bool
		branch    string // --branch value
		checkout  []string
		committed bool
		want      []string
		notWant   []string
	}{
		{
			name: "default branch",
			want: []string{epicLine, "git checkout -b created ", "git add -- " + files,
				`git commit -m "add plan: created" -- ` + files, "  " + programName(os.Args[0]) + ` "` + newPlan + `"`},
		},
		{
			name: "branch override", branch: "story-x",
			want: []string{"git checkout -b story-x ", `git commit -m "add plan: story-x"`},
		},
		{
			name: "feature branch", checkout: []string{"checkout", "-b", "work"},
			want:    []string{`git commit -m "add plan: work" -- ` + files},
			notWant: []string{"git checkout"},
		},
		{
			name: "detached head", checkout: []string{"checkout", "--detach"},
			want: []string{"git checkout -b created "},
		},
		{
			name: "worktree mode", worktree: true,
			want: []string{`a later "` + programName(os.Args[0]) + ` --worktree ` + newPlan + `" run does not take it`,
				"commit the epic on the story branch created by hand"},
			notWant: []string{"git add", "git commit", "git checkout"},
		},
		{
			name: "worktree mode with branch override", worktree: true, branch: "story-x",
			want: []string{`"` + programName(os.Args[0]) + ` --worktree --branch=story-x ` + newPlan + `"`, "story branch story-x by hand"},
		},
		{
			name: "committed epic", committed: true,
			notWant: []string{"not committed", "git add"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupStoryFixture(t)
			if tc.committed {
				runGit(t, fx.dir, "add", epic)
				runGit(t, fx.dir, "commit", "-m", "add epic")
			}
			if len(tc.checkout) > 0 {
				runGit(t, fx.dir, tc.checkout...)
			}
			fx.req.Config.WorktreeEnabled = tc.worktree
			fx.req.BranchOverride = tc.branch
			stubReviewerAnswer(t, "Skip review")
			impl := stubContinue(t, false)
			fx.fakePlanner(t)

			var err error
			out := captureStdout(t, func() {
				err = runStoryMode(t.Context(), opts{Story: "2", NoColor: true, MaxIterations: 2}, fx.req,
					plan.NewSelector(fx.req.Config.PlansDir, testColors()))
			})
			require.NoError(t, err)

			assert.Empty(t, *impl)
			for _, want := range tc.want {
				assert.Contains(t, out, want)
			}
			for _, notWant := range tc.notWant {
				assert.NotContains(t, out, notWant)
			}
		})
	}
}

func TestDesignFlags(t *testing.T) {
	o := parseTestOpts(t, "--design=add exports", "--design-model=opus:high")
	assert.Equal(t, "add exports", o.Design)
	assert.Equal(t, "opus:high", o.DesignModel)
	require.NoError(t, validateFlags(o))

	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "empty value", args: []string{"--design="}, wantErr: "--design needs a task"},
		{name: "blank value", args: []string{"--design= "}, wantErr: "--design needs a task"},
		{name: "plan", args: []string{"--design=x", "--plan=y"}, wantErr: "--design flag conflicts with --plan;"},
		{name: "story", args: []string{"--design=x", "--story=2"}, wantErr: "--design flag conflicts with --story;"},
		{name: "empty story", args: []string{"--design=x", "--story="}, wantErr: "--design flag conflicts with --story;"},
		{name: "plan review", args: []string{"--design=x", "--plan-review"}, wantErr: "conflicts with --plan-review"},
		{name: "review", args: []string{"--design=x", "--review"}, wantErr: "conflicts with --review"},
		{name: "external only", args: []string{"--design=x", "--external-only"}, wantErr: "conflicts with --external-only"},
		{name: "codex only", args: []string{"--design=x", "--codex-only"}, wantErr: "conflicts with --codex-only"},
		{name: "tasks only", args: []string{"--design=x", "--tasks-only"}, wantErr: "conflicts with --tasks-only"},
		{name: "file argument", args: []string{"--design=x", "docs/designs/e.md"}, wantErr: "conflicts with a file argument"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, validateFlags(parseTestOpts(t, tc.args...)), tc.wantErr)
		})
	}

	t.Run("only document modes have their own flow", func(t *testing.T) {
		for _, mode := range []processor.Mode{processor.ModePlan, processor.ModePlanReview, processor.ModeDesign,
			processor.ModeDesignReview} {
			assert.NotNil(t, documentModeRunner(opts{}, mode), mode)
		}
		for _, mode := range []processor.Mode{processor.ModeFull, processor.ModeReview, processor.ModeCodexOnly, processor.ModeTasksOnly} {
			assert.Nil(t, documentModeRunner(opts{}, mode), mode)
		}
	})
}

func TestResolveDesignSpec(t *testing.T) {
	tests := []struct {
		name string
		o    opts
		cfg  config.Config
		want string
	}{
		{name: "design flag over design option", o: opts{DesignModel: "cli-design"},
			cfg: config.Config{DesignModel: "cfg-design"}, want: "cli-design"},
		{name: "design option over plan flag", o: opts{PlanModel: "cli-plan", TaskModel: "cli-task"},
			cfg: config.Config{DesignModel: "cfg-design", PlanModel: "cfg-plan"}, want: "cfg-design"},
		{name: "plan flag over plan option", o: opts{PlanModel: "cli-plan"},
			cfg: config.Config{PlanModel: "cfg-plan"}, want: "cli-plan"},
		{name: "plan option over task flag", o: opts{TaskModel: "cli-task"},
			cfg: config.Config{PlanModel: "cfg-plan", TaskModel: "cfg-task"}, want: "cfg-plan"},
		{name: "task flag over task option", o: opts{TaskModel: "cli-task"},
			cfg: config.Config{TaskModel: "cfg-task"}, want: "cli-task"},
		{name: "task option", cfg: config.Config{TaskModel: "cfg-task"}, want: "cfg-task"},
		{name: "nothing set"},
		{name: "colon flag stops the fallback", o: opts{DesignModel: ":"},
			cfg: config.Config{PlanModel: "opus", TaskModel: "sonnet"}, want: ":"},
		{name: "colon option stops the fallback", o: opts{PlanModel: "cli-plan"},
			cfg: config.Config{DesignModel: ":"}, want: ":"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resolveDesignSpec(tc.o, &tc.cfg))
			assert.Equal(t, resolvePlanSpec(tc.o, &tc.cfg), creationSpec(tc.o, &tc.cfg, processor.ModePlan),
				"plan creation ignores the design model")
			for _, mode := range []processor.Mode{processor.ModeDesign, processor.ModeDesignReview} {
				base := planProcessorConfig(tc.o, executePlanRequest{Config: &tc.cfg}, processor.Config{Mode: mode})
				assert.Equal(t, tc.want, base.TaskModel, mode)
				assert.Equal(t, progress.RunParams{DesignModel: tc.want}, runHeaderParams(tc.o, &tc.cfg, mode), mode)
			}
		})
	}
}

func TestDesignStartupInfo(t *testing.T) {
	tests := []struct {
		name       string
		executor   string
		designSpec string
		planSpec   string
		want       []string
		notWant    []string
	}{
		{name: "no model", want: []string{"starting interactive design creation", "request: add exports"},
			notWant: []string{"design model:"}},
		{name: "claude design model", designSpec: "opus:high", want: []string{"design model: opus:high"}},
		{name: "plan model is the fallback", planSpec: "sonnet", want: []string{"design model: sonnet"}},
		{name: "codex design model", executor: config.ExecutorCodex, designSpec: "gpt-design:medium", planSpec: "gpt-plan:low",
			want: []string{"design model: gpt-design:medium", "  model: gpt-design\n", "reasoning effort: medium"}},
		{name: "codex plan model", executor: config.ExecutorCodex, planSpec: "gpt-plan:low",
			want: []string{"  model: gpt-plan\n", "reasoning effort: low"}},
		{name: "codex colon keeps the codex defaults", executor: config.ExecutorCodex, designSpec: ":", planSpec: "gpt-plan:low",
			want: []string{"  model: gpt-default\n", "reasoning effort: high"}},
		{name: "codex max effort is dropped", executor: config.ExecutorCodex, designSpec: "gpt-design:max",
			want: []string{"  model: gpt-design\n", "reasoning effort: high", "does not support 'max'"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Executor: tc.executor, DesignModel: tc.designSpec, PlanModel: tc.planSpec,
				CodexModel: "gpt-default", CodexReasoningEffort: "high"}
			out := captureStdout(t, func() {
				printPlanStartup(opts{}, executePlanRequest{Config: cfg, Colors: testColors()}, startupInfo{
					PlanDescription: "add exports", Branch: "master", Mode: processor.ModeDesign,
					MaxIterations: 5, ProgressPath: "progress-design-add-exports.txt",
				})
			})
			for _, want := range tc.want {
				assert.Contains(t, out, want)
			}
			for _, notWant := range tc.notWant {
				assert.NotContains(t, out, notWant)
			}
		})
	}
}

func TestProgramName(t *testing.T) {
	tests := []struct {
		path, want string
	}{
		{path: "ralphex", want: "ralphex"},
		{path: "/usr/local/bin/ralphex.windows", want: "ralphex.windows"},
		{path: "C:/tools/ralphex.windows.exe", want: "ralphex.windows"},
		{path: "ralphex.EXE", want: "ralphex"},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, programName(tc.path), tc.path)
	}
}

// designFixture is a repo with a fake claude for a design run. the first design session asks a
// question and every later one presents the draft. a session that plans a story writes a plan file
// and reports PLAN_READY, and a session that revises the epic reports PLAN_READY.
type designFixture struct {
	planModeFixture
	command  string // path of the fake claude
	argsFile string // one line with the arguments of each call
	epicText string // the epic of the design testdata, which passes the check
}

// setupDesignFixture builds a design fixture. edit changes the epic that the fake presents, nil keeps it.
func setupDesignFixture(t *testing.T, edit func(string) string) designFixture {
	t.Helper()
	epic, err := os.ReadFile(filepath.Join("..", "..", "pkg", "design", "testdata", "epic.md"))
	require.NoError(t, err)

	fx := designFixture{planModeFixture: setupPlanModeFixture(t), epicText: string(epic)}
	fx.req.Mode = processor.ModeDesign
	fx.req.Config.IterationDelayMs = 1

	dir := t.TempDir()
	event := func(name, text string) string {
		data, marshalErr := json.Marshal(map[string]any{"type": "assistant",
			"message": map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}})
		require.NoError(t, marshalErr)
		file := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(file, append(data, '\n'), 0o600))
		return file
	}
	draft := fx.epicText
	if edit != nil {
		draft = edit(draft)
	}
	question := event("question.json", "<<<RALPHEX:QUESTION>>>\n"+
		`{"question": "Which format?", "options": ["CSV", "JSON"]}`+"\n<<<RALPHEX:END>>>")
	draftEvent := event("draft.json", "<<<RALPHEX:PLAN_DRAFT>>>\n"+draft+"<<<RALPHEX:END>>>")
	ready := event("ready.json", "<<<RALPHEX:PLAN_READY>>>")

	fx.command, fx.argsFile = filepath.Join(dir, "claude"), filepath.Join(dir, "args")
	newPlan := filepath.Join(fx.dir, "docs", "plans", "created.md")
	writeExecutable(t, fx.command, "#!/bin/sh\nprompt=$(cat)\necho \"$@\" >> '"+fx.argsFile+"'\n"+
		"case \"$prompt\" in\n"+
		"*'one story of the epic'*) printf '# Created\\n\\n## Overview\\nx\\n' > '"+newPlan+"'; cat '"+ready+"' ;;\n"+
		"*'Revise an existing epic'*) cat '"+ready+"' ;;\n"+
		"*) if [ $(wc -l < '"+fx.argsFile+"') -eq 1 ]; then cat '"+question+"'; else cat '"+draftEvent+"'; fi ;;\n"+
		"esac\n")
	fx.req.Config.ClaudeCommand = fx.command
	return fx
}

// calls returns the arguments of each call of the fake claude.
func (fx designFixture) calls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(fx.argsFile)
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// files returns the base names of the files of a repo folder that match pattern.
func (fx designFixture) files(t *testing.T, folder, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(fx.dir, filepath.FromSlash(folder), pattern))
	require.NoError(t, err)
	names := make([]string, 0, len(matches))
	for _, m := range matches {
		names = append(names, filepath.Base(m))
	}
	return names
}

// designLog returns the progress log of the design run with the task "add report export".
func (fx designFixture) designLog(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fx.dir, ".ralphex", "progress", "progress-design-add-report-export.txt"))
	require.NoError(t, err)
	return string(data)
}

func (fx designFixture) run(ctx context.Context, t *testing.T) (out string, err error) {
	t.Helper()
	out = captureStdout(t, func() {
		err = runDesignMode(ctx, opts{Design: "add report export", NoColor: true, MaxIterations: 10}, fx.req,
			plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	})
	return out, err
}

// designReviewQuestion is the reviewer question of a design review, a text that drivers read.
const designReviewQuestion = "Review the design before planning?"

// stubDesignCollector answers the questions of a design run and of the story that it starts. it takes
// the first option, takes action on each draft, skips the design and plan reviews and gets the reply to
// the start question from start. it returns the asked questions.
func stubDesignCollector(t *testing.T, action string, start func() (string, error)) *[]string {
	t.Helper()
	orig := newInputCollector
	t.Cleanup(func() { newInputCollector = orig })

	asked := &[]string{}
	newInputCollector = func(bool) processor.InputCollector {
		return &mocks.InputCollectorMock{
			AskQuestionFunc: func(_ context.Context, question string, options []string) (string, error) {
				*asked = append(*asked, question)
				switch question {
				case startStoryQuestion:
					assert.Equal(t, []string{"Start now", "Stop here"}, options)
					return start()
				case designReviewQuestion, "Review the plan before implementation?":
					return "Skip review", nil
				}
				return options[0], nil
			},
			AskDraftReviewFunc: func(context.Context, string, string, string) (string, string, error) {
				return action, "", nil
			},
		}
	}
	return asked
}

func TestRunDesignMode_StartQuestion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	tests := []struct {
		name      string
		answer    string
		answerErr error
		otherEpic bool   // docs/designs holds another epic before the run
		wantStory string // story that the run plans, empty when it stops
	}{
		{name: "stop here", answer: "Stop here"},
		{name: "unknown answer", answer: "later"},
		{name: "input error", answerErr: errors.New("custom answer cannot be empty")},
		{name: "start now", answer: "Start now", otherEpic: true, wantStory: "1"},
		{name: "other answer with a story id", answer: "3", wantStory: "3"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupDesignFixture(t, nil)
			fx.req.Config.DesignModel, fx.req.Config.PlanModel, fx.req.Config.TaskModel = "haiku", "opus", "sonnet"
			if tc.otherEpic {
				other := filepath.Join(fx.dir, "docs", "designs", "20990101-other.md")
				require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o750))
				require.NoError(t, os.WriteFile(other,
					[]byte(strings.Replace(fx.epicText, "# Export reports", "# Other work", 1)), 0o600))
			}
			asked := stubDesignCollector(t, "accept", func() (string, error) { return tc.answer, tc.answerErr })
			impl := stubContinue(t, false)
			head := gitOut(t, fx.dir, "rev-parse", "HEAD")

			out, err := fx.run(t.Context(), t)
			require.NoError(t, err)

			epics := fx.files(t, "docs/designs", "*-export-reports.md")
			require.Len(t, epics, 1)
			written, err := os.ReadFile(filepath.Join(fx.dir, "docs", "designs", epics[0]))
			require.NoError(t, err)
			assert.Equal(t, fx.epicText, string(written))

			epicName := "docs/designs/" + epics[0]
			assert.Contains(t, out, "design model: haiku")
			assert.Contains(t, out, "design creation completed in ")
			assert.Contains(t, out, ", created "+epicName+"\n")
			assert.Contains(t, out, "start a story: "+programName(os.Args[0])+" --story=1 "+epicName+"\n")
			assert.Equal(t, head, gitOut(t, fx.dir, "rev-parse", "HEAD"), "the design run makes no commit")
			assert.Empty(t, *impl)
			assert.Contains(t, fx.designLog(t), "Completed:")
			assert.Contains(t, fx.designLog(t), "Design model: haiku\n")

			calls := fx.calls(t)
			require.GreaterOrEqual(t, len(calls), 2)
			assert.Contains(t, calls[0], "--model haiku")
			assert.Contains(t, calls[1], "--model haiku")
			_, after, found := strings.Cut(calls[0], "--session-id ")
			require.True(t, found, calls[0])
			id, _, _ := strings.Cut(after, " ")
			assert.Contains(t, calls[1], "--resume "+id, "the answer continues the same session")

			storyLogs := fx.files(t, ".ralphex/progress", "progress-story-*.txt")
			if tc.wantStory == "" {
				assert.Len(t, calls, 2)
				assert.Empty(t, storyLogs)
				assert.Equal(t, []string{"Which format?", designReviewQuestion, startStoryQuestion}, *asked)
				assert.Contains(t, out, "the story run commits it with the plan on the story branch")
				return
			}
			require.Len(t, calls, 3)
			assert.Contains(t, calls[2], "--model opus", "the story is planned with plan_model")
			stem := strings.TrimSuffix(epics[0], ".md")
			assert.Equal(t, []string{"progress-story-" + stem + "-" + tc.wantStory + ".txt"}, storyLogs)
		})
	}
}

// a story that starts from the design run takes every flag except the design flags into the
// implementation, with the written epic as the file that goes with the plan.
func TestRunDesignMode_StartedStoryReachesImplementation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupDesignFixture(t, nil)
	stubDesignCollector(t, "accept", func() (string, error) { return "Start now", nil })
	stubContinue(t, true)
	var gotOpts opts
	var gotReq executePlanRequest
	var gotPlan string
	runImplementation = func(_ context.Context, o opts, req executePlanRequest, planFile string) error {
		gotOpts, gotReq, gotPlan = o, req, planFile
		return nil
	}
	o := opts{Design: "add report export", DesignModel: "haiku", TaskModel: "sonnet", ReviewModel: "opus",
		NoColor: true, MaxIterations: 10}

	var err error
	captureStdout(t, func() {
		err = runDesignMode(t.Context(), o, fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	})
	require.NoError(t, err)

	assert.Equal(t, "sonnet", gotOpts.TaskModel)
	assert.Equal(t, "opus", gotOpts.ReviewModel)
	assert.Equal(t, "1", gotOpts.Story)
	assert.Empty(t, gotOpts.Design)
	assert.Empty(t, gotOpts.DesignModel)
	assert.Equal(t, processor.ModePlan, gotReq.Mode)
	assert.Equal(t, "created.md", filepath.Base(gotPlan))
	epics := fx.files(t, "docs/designs", "*-export-reports.md")
	require.Len(t, epics, 1)
	assert.Equal(t, epics[0], filepath.Base(gotReq.EpicFile))
}

// the design log is closed before the story starts, so a failed story does not fail the design.
func TestRunDesignMode_FailedStoryKeepsCompletedDesign(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupDesignFixture(t, nil)
	stubDesignCollector(t, "accept", func() (string, error) { return "Start now", nil })
	stubContinue(t, true)
	runImplementation = func(context.Context, opts, executePlanRequest, string) error {
		return errors.New("story failed")
	}

	_, err := fx.run(t.Context(), t)
	require.ErrorContains(t, err, "story failed")

	assert.Contains(t, fx.designLog(t), "Completed:")
	assert.NotContains(t, fx.designLog(t), "Failed:")
}

func TestRunDesignMode_AcceptedDraftWithProblems(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupDesignFixture(t, func(s string) string { return strings.Replace(s, "## Non-goals", "## Other", 1) })
	asked := stubDesignCollector(t, "accept", func() (string, error) { return "Start now", nil })

	out, err := fx.run(t.Context(), t)
	require.NoError(t, err)

	assert.Len(t, fx.files(t, "docs/designs", "*-export-reports.md"), 1)
	assert.Contains(t, out, "the epic has problems, fix them first, because no story of it can start:\n- ")
	assert.Contains(t, out, "Non-goals")
	assert.NotContains(t, out, "start a story:")
	assert.Equal(t, []string{"Which format?", designReviewQuestion}, *asked,
		"no story can start from an epic with problems")
	assert.Len(t, fx.calls(t), 4, "a question, two drafts that go back and the draft that the user sees")
}

func TestRunDesignMode_InterruptedStartQuestion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	tests := []struct {
		name      string
		interrupt func(cancel context.CancelFunc) error // returns the error of the question
		wantErr   error
	}{
		{name: "ctrl+c", wantErr: context.Canceled, interrupt: func(cancel context.CancelFunc) error {
			cancel()
			return context.Canceled
		}},
		{name: "canceled fzf selection with an active context", wantErr: input.ErrSelectionCanceled,
			interrupt: func(context.CancelFunc) error { return input.ErrSelectionCanceled }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupDesignFixture(t, nil)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stubDesignCollector(t, "accept", func() (string, error) { return "", tc.interrupt(cancel) })

			_, err := fx.run(ctx, t)
			require.ErrorIs(t, err, tc.wantErr)
			require.ErrorContains(t, err, "start question interrupted")
			assert.Contains(t, fx.designLog(t), "Failed:")
			assert.NotContains(t, fx.designLog(t), "Completed:")

			asked := stubDesignCollector(t, "accept", func() (string, error) { return "Stop here", nil })
			out, err := fx.run(t.Context(), t)
			require.NoError(t, err)

			assert.Equal(t, []string{designReviewQuestion, startStoryQuestion}, *asked, "the restart asks again")
			assert.Contains(t, out, "start a story: ")
			assert.Len(t, fx.calls(t), 2, "the restart starts no session")
			assert.Len(t, fx.files(t, "docs/designs", "*.md"), 1)
			assert.Contains(t, fx.designLog(t), "epic already written by the previous run")
			assert.Contains(t, fx.designLog(t), "Completed:")
		})
	}
}

// a design run that stops at the reviewer question keeps the written epic. the next run goes to the
// review with no design session.
func TestRunDesignMode_RestartGoesToReview(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupDesignFixture(t, nil)
	orig := newInputCollector
	t.Cleanup(func() { newInputCollector = orig })
	newInputCollector = func(bool) processor.InputCollector {
		return &mocks.InputCollectorMock{
			AskQuestionFunc: func(_ context.Context, question string, options []string) (string, error) {
				if question == designReviewQuestion {
					return "", input.ErrSelectionCanceled
				}
				return options[0], nil
			},
			AskDraftReviewFunc: func(context.Context, string, string, string) (string, string, error) {
				return "accept", "", nil
			},
		}
	}

	out, err := fx.run(t.Context(), t)
	require.ErrorIs(t, err, input.ErrSelectionCanceled)
	assert.NotContains(t, out, "design creation completed in ")
	assert.Contains(t, fx.designLog(t), "Failed:")
	require.Len(t, fx.calls(t), 2)

	asked := stubDesignCollector(t, "accept", func() (string, error) { return "Stop here", nil })
	out, err = fx.run(t.Context(), t)
	require.NoError(t, err)

	assert.Equal(t, []string{designReviewQuestion, startStoryQuestion}, *asked)
	assert.Len(t, fx.calls(t), 2, "the restart starts no design session")
	assert.Len(t, fx.files(t, "docs/designs", "*.md"), 1)
	assert.Contains(t, out, "start a story: ")
	assert.Contains(t, fx.designLog(t), "epic already written by the previous run")
	assert.Contains(t, fx.designLog(t), "Completed:")
}

// drivers such as autopilot read these texts, so a design run with one review round pins them.
func TestRunDesignMode_ContractTexts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupDesignFixture(t, nil)
	reviewer := filepath.Join(t.TempDir(), "fake-codex")
	writeExecutable(t, reviewer, "#!/bin/sh\necho 'MAJOR: Story 1 - the export has no size limit'\n")
	fx.req.Config.CodexEnabled = true
	fx.req.Config.CodexCommand = reviewer

	type question struct {
		text    string
		options []string
	}
	var asked []question
	var drafts [][2]string // title and question of each draft
	reviews := 0
	orig := newInputCollector
	t.Cleanup(func() { newInputCollector = orig })
	newInputCollector = func(bool) processor.InputCollector {
		return &mocks.InputCollectorMock{
			AskQuestionFunc: func(_ context.Context, text string, options []string) (string, error) {
				asked = append(asked, question{text: text, options: options})
				switch text {
				case designReviewQuestion:
					reviews++
					if reviews == 1 {
						return "External reviewer", nil
					}
					return "Skip review", nil
				case startStoryQuestion:
					return "Stop here", nil
				}
				return options[0], nil
			},
			AskDraftReviewFunc: func(_ context.Context, title, text, _ string) (string, string, error) {
				drafts = append(drafts, [2]string{title, text})
				return "accept", "", nil
			},
		}
	}

	out, err := fx.run(t.Context(), t)
	require.NoError(t, err)

	review := question{text: "Review the design before planning?",
		options: []string{"External reviewer", "Same agent", "Skip review"}}
	assert.Equal(t, [][2]string{{"Design Draft", "Review the design draft"}}, drafts)
	assert.Equal(t, []question{
		{text: "Which format?", options: []string{"CSV", "JSON"}},
		review,
		{text: "Which findings should be applied?", options: []string{"All findings", "None"}},
		review,
		{text: "Start the first story now?", options: []string{"Start now", "Stop here"}},
	}, asked)

	epics := fx.files(t, "docs/designs", "*-export-reports.md")
	require.Len(t, epics, 1)
	epicName := "docs/designs/" + epics[0]
	assert.Regexp(t, `\ndesign creation completed in [^\n]+, created `+regexp.QuoteMeta(epicName)+`\n`, out)
	assert.Contains(t, out, "start a story: "+programName(os.Args[0])+" --story=1 "+epicName+"\n")
	log := fx.designLog(t)
	assert.Contains(t, log, "plan review round 1")
	assert.Contains(t, log, "plan review findings:")
	assert.Contains(t, log, "1. MAJOR: Story 1 - the export has no size limit")
	assert.Contains(t, log, "design revised")
	assert.Len(t, fx.calls(t), 3, "a question, a draft and the revision")
}

func TestRunDesignMode_RejectedDraft(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupDesignFixture(t, nil)
	stubDesignCollector(t, "reject", func() (string, error) { return "Start now", nil })

	_, err := fx.run(t.Context(), t)

	require.EqualError(t, err, "design creation: user rejected the design")
	assert.Empty(t, fx.files(t, "docs/designs", "*.md"))
	assert.Contains(t, fx.designLog(t), "Failed:")
}

// the model and effort of each session follow design_model, plan_model, task_model, in this order
func TestRunRoutesDesignMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	claudeModels := "design_model = haiku:low\nplan_model = opus:high\ntask_model = sonnet:medium\n"
	codexModels := "design_model = gpt-design:low\nplan_model = gpt-plan:xhigh\ntask_model = gpt-task:medium\n"
	tests := []struct {
		name    string
		codex   bool
		config  string // model options of the config file
		flag    string // --design-model value
		want    []string
		notWant []string
	}{
		{name: "claude design_model", config: claudeModels, want: []string{"--model haiku", "--effort low"}},
		{name: "claude plan_model", config: "plan_model = opus:high\ntask_model = sonnet:medium\n",
			want: []string{"--model opus", "--effort high"}},
		{name: "claude task_model", config: "task_model = sonnet:medium\n",
			want: []string{"--model sonnet", "--effort medium"}},
		{name: "claude colon keeps the claude defaults", config: claudeModels, flag: ":",
			notWant: []string{"--model", "--effort"}},
		{name: "codex design_model", codex: true, config: codexModels,
			want: []string{`model="gpt-design"`, "model_reasoning_effort=low"}},
		{name: "codex plan_model", codex: true, config: "plan_model = gpt-plan:xhigh\ntask_model = gpt-task:medium\n",
			want: []string{`model="gpt-plan"`, "model_reasoning_effort=xhigh"}},
		{name: "codex task_model", codex: true, config: "task_model = gpt-task:medium\n",
			want: []string{`model="gpt-task"`, "model_reasoning_effort=medium"}},
		{name: "codex colon keeps the codex defaults", codex: true, config: codexModels, flag: ":",
			want: []string{`model="gpt-default"`, "model_reasoning_effort=high"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupDesignFixture(t, nil)
			stubDesignCollector(t, "accept", func() (string, error) { return "Stop here", nil })
			cfgText := "claude_command = " + fx.command + "\niteration_delay_ms = 1\n" + tc.config
			if tc.codex {
				cfgText += "executor = codex\ncodex_command = " + writeFakeCodexDesigner(t, fx) +
					"\ncodex_model = gpt-default\ncodex_reasoning_effort = high\n"
			}
			configDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(configDir, "config"), []byte(cfgText), 0o600))

			require.NoError(t, run(t.Context(), opts{Design: "add report export", DesignModel: tc.flag,
				NoColor: true, ConfigDir: configDir, MaxIterations: 10}))

			assert.Len(t, fx.files(t, "docs/designs", "*-export-reports.md"), 1)
			for _, call := range fx.calls(t) {
				for _, want := range tc.want {
					assert.Contains(t, call, want)
				}
				for _, notWant := range tc.notWant {
					assert.NotContains(t, call, notWant)
				}
			}
		})
	}
}

// writeFakeCodexDesigner writes a fake codex command for a design run. it records the arguments of
// each call in the args file of the fixture and presents the epic as the draft.
func writeFakeCodexDesigner(t *testing.T, fx designFixture) string {
	t.Helper()
	dir := t.TempDir()
	draft := filepath.Join(dir, "draft.txt")
	require.NoError(t, os.WriteFile(draft, []byte("<<<RALPHEX:PLAN_DRAFT>>>\n"+fx.epicText+"<<<RALPHEX:END>>>\n"), 0o600))
	fake := filepath.Join(dir, "fake-codex")
	writeExecutable(t, fake, "#!/bin/sh\ncat > /dev/null\necho \"$@\" >> '"+fx.argsFile+"'\ncat '"+draft+"'\n")
	return fake
}

func TestDesignReviewFlags(t *testing.T) {
	o := parseTestOpts(t, "--design-review", "docs/designs/e.md")
	assert.True(t, o.DesignReview)
	assert.Equal(t, "docs/designs/e.md", o.PlanFile)
	require.NoError(t, validateFlags(o))
	require.NoError(t, validateFlags(parseTestOpts(t, "--design-review")))
	assert.Equal(t, processor.ModeDesignReview, determineMode(o))
	assert.False(t, isResetOnly(opts{Reset: true, DesignReview: true}))

	tests := []struct {
		flag, wantErr string
	}{
		{flag: "--design=x", wantErr: "--design-review flag conflicts with --design;"},
		{flag: "--design=", wantErr: "--design-review flag conflicts with --design;"},
		{flag: "--plan=y", wantErr: "--design-review flag conflicts with --plan;"},
		{flag: "--story=2", wantErr: "--design-review flag conflicts with --story;"},
		{flag: "--story=", wantErr: "--design-review flag conflicts with --story;"},
		{flag: "--plan-review", wantErr: "--design-review flag conflicts with --plan-review;"},
		{flag: "--review", wantErr: "--design-review flag conflicts with --review;"},
		{flag: "--external-only", wantErr: "--design-review flag conflicts with --external-only;"},
		{flag: "--codex-only", wantErr: "--design-review flag conflicts with --codex-only;"},
		{flag: "--tasks-only", wantErr: "--design-review flag conflicts with --tasks-only;"},
	}
	for _, tc := range tests {
		t.Run(tc.flag, func(t *testing.T) {
			require.ErrorContains(t, validateFlags(parseTestOpts(t, "--design-review", tc.flag)), tc.wantErr)
		})
	}
}

// designReviewFixture is a repo with an existing epic and a fake claude for --design-review. the fake
// reports one finding for a review, changes the epic for a revision and writes a plan for a story.
type designReviewFixture struct {
	designFixture
	epicFile string // absolute path of the epic in docs/designs
}

func setupDesignReviewFixture(t *testing.T) designReviewFixture {
	t.Helper()
	fx := designReviewFixture{designFixture: setupDesignFixture(t, nil)}
	fx.req.Mode = processor.ModeDesignReview
	fx.epicFile = filepath.Join(fx.req.GitSvc.Root(), "docs", "designs", "20260101-export.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(fx.epicFile), 0o750))
	require.NoError(t, os.WriteFile(fx.epicFile, []byte(fx.epicText), 0o600))

	dir := t.TempDir()
	event := func(name, text string) string {
		data, err := json.Marshal(map[string]any{"type": "assistant",
			"message": map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}})
		require.NoError(t, err)
		file := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(file, append(data, '\n'), 0o600))
		return file
	}
	findings := event("findings.json", "MAJOR: Story 1 - the export has no size limit")
	ready := event("ready.json", "<<<RALPHEX:PLAN_READY>>>")
	newPlan := filepath.Join(fx.dir, "docs", "plans", "created.md")
	writeExecutable(t, fx.command, "#!/bin/sh\nprompt=$(cat)\necho \"$@\" >> '"+fx.argsFile+"'\n"+
		"case \"$prompt\" in\n"+
		"*'one story of the epic'*) printf '# Created\\n\\n## Overview\\nx\\n' > '"+newPlan+"'; cat '"+ready+"' ;;\n"+
		"*'Revise an existing epic'*) printf '\\nrevised by the review\\n' >> '"+fx.epicFile+"'; cat '"+ready+"' ;;\n"+
		"*) cat '"+findings+"' ;;\n"+
		"esac\n")
	return fx
}

// review runs --design-review with the epic argument file.
func (fx designReviewFixture) review(ctx context.Context, t *testing.T, file string) (out string, err error) {
	t.Helper()
	out = captureStdout(t, func() {
		err = runDesignReviewMode(ctx, opts{DesignReview: true, PlanFile: file, NoColor: true, MaxIterations: 10},
			fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))
	})
	return out, err
}

// reviewLog returns the progress log of a design review of the epic of the fixture.
func (fx designReviewFixture) reviewLog(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fx.dir, ".ralphex", "progress", "progress-20260101-export-design-review.txt"))
	require.NoError(t, err)
	return string(data)
}

// stubDesignReviewCollector answers the first design review question with reviewer and later ones with
// Skip review, applies all findings, skips the plan review and gets the reply to the start question from
// start. it returns the asked questions.
func stubDesignReviewCollector(t *testing.T, reviewer string, start func() (string, error)) *[]string {
	t.Helper()
	orig := newInputCollector
	t.Cleanup(func() { newInputCollector = orig })

	asked := &[]string{}
	reviews := 0
	newInputCollector = func(bool) processor.InputCollector {
		return &mocks.InputCollectorMock{
			AskQuestionFunc: func(_ context.Context, question string, _ []string) (string, error) {
				*asked = append(*asked, question)
				switch question {
				case designReviewQuestion:
					reviews++
					if reviews == 1 {
						return reviewer, nil
					}
					return "Skip review", nil
				case startStoryQuestion:
					return start()
				case "Review the plan before implementation?":
					return "Skip review", nil
				}
				return "All findings", nil
			},
		}
	}
	return asked
}

func stopHere() (string, error) { return "Stop here", nil }

func TestRunDesignReviewMode_Revision(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupDesignReviewFixture(t)
	asked := stubDesignReviewCollector(t, "Same agent", stopHere)
	head := gitOut(t, fx.dir, "rev-parse", "HEAD")

	out, err := fx.review(t.Context(), t, "") // the only epic of docs/designs is selected
	require.NoError(t, err)

	assert.Equal(t, []string{designReviewQuestion, "Which findings should be applied?", designReviewQuestion,
		startStoryQuestion}, *asked)
	assert.Contains(t, out, "starting design review\nepic: docs/designs/20260101-export.md\nbranch: master\n")
	assert.Regexp(t, `\ndesign review completed in [^\n]+\n`, out)
	assert.Contains(t, out, "start a story: "+programName(os.Args[0])+" --story=1 docs/designs/20260101-export.md\n")
	assert.Contains(t, out, "the story run commits it with the plan on the story branch")
	assert.NotContains(t, out, "design creation completed")

	epic, err := os.ReadFile(fx.epicFile)
	require.NoError(t, err)
	assert.Contains(t, string(epic), "revised by the review")
	log := fx.reviewLog(t)
	for _, want := range []string{"Mode: design-review", "plan review round 1", "plan review findings:",
		"design revised", "Completed:"} {
		assert.Contains(t, log, want)
	}
	assert.Len(t, fx.calls(t), 2, "the review and the revision")
	assert.Empty(t, fx.files(t, ".ralphex/progress", "*.json"), "a design review keeps no restart state")
	assert.Equal(t, head, gitOut(t, fx.dir, "rev-parse", "HEAD"), "a design review makes no commit")
}

func TestRunDesignReviewMode_StartQuestion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	tests := []struct {
		answer    string
		wantStory string // id of the planned story; empty stops
	}{
		{answer: "Start now", wantStory: "1"},
		{answer: "Stop here"},
		{answer: "2", wantStory: "2"},
	}
	for _, tc := range tests {
		t.Run(tc.answer, func(t *testing.T) {
			fx := setupDesignReviewFixture(t)
			stubDesignReviewCollector(t, "Skip review", func() (string, error) { return tc.answer, nil })
			impl := stubImplementationRequest(t)

			_, err := fx.review(t.Context(), t, fx.epicFile)
			require.NoError(t, err)
			assert.Contains(t, fx.reviewLog(t), "Completed:")

			storyLogs := fx.files(t, ".ralphex/progress", "progress-story-*.txt")
			if tc.wantStory == "" {
				assert.Empty(t, storyLogs)
				assert.Empty(t, impl.PlanFile)
				assert.NoFileExists(t, fx.argsFile, "a skipped review starts no session")
				return
			}
			assert.Equal(t, []string{"progress-story-20260101-export-" + tc.wantStory + ".txt"}, storyLogs)
			assert.Equal(t, fx.epicFile, impl.EpicFile)
			assert.Equal(t, "created.md", filepath.Base(impl.PlanFile))
		})
	}
}

func TestRunDesignReviewMode_EpicWithProblems(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	fx := setupDesignReviewFixture(t)
	broken := strings.Replace(fx.epicText, "## Non-goals", "## Other", 1)
	require.NoError(t, os.WriteFile(fx.epicFile, []byte(broken), 0o600))
	asked := stubDesignReviewCollector(t, "Skip review", stopHere)

	out, err := fx.review(t.Context(), t, fx.epicFile)
	require.NoError(t, err)

	assert.Contains(t, out, "the epic has problems, fix them first, because no story of it can start:\n- ")
	assert.Contains(t, out, "Non-goals")
	assert.NotContains(t, out, "start a story:")
	assert.Equal(t, []string{designReviewQuestion}, *asked)
	assert.Contains(t, fx.reviewLog(t), "Completed:")
}

func TestRunDesignReviewMode_EpicPathInCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	tests := []struct {
		name    string
		file    string
		outside bool
		want    func(root, epicFile string) string
	}{
		{name: "inside with a space", file: "my export.md",
			want: func(string, string) string { return `"docs/designs/my export.md"` }},
		{name: "outside", file: "outside.md", outside: true,
			want: func(_, epicFile string) string { return epicFile }},
		{name: "outside with a space", file: "my epic.md", outside: true,
			want: func(_, epicFile string) string { return `"` + epicFile + `"` }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupDesignReviewFixture(t)
			epicFile := filepath.Join(filepath.Dir(fx.epicFile), tc.file)
			if tc.outside {
				epicFile = filepath.Join(t.TempDir(), tc.file)
			}
			require.NoError(t, os.WriteFile(epicFile, []byte(fx.epicText), 0o600))
			stubDesignReviewCollector(t, "Skip review", stopHere)

			out, err := fx.review(t.Context(), t, epicFile)
			require.NoError(t, err)

			assert.Contains(t, out, "start a story: "+programName(os.Args[0])+" --story=1 "+
				tc.want(fx.req.GitSvc.Root(), epicFile)+"\n")
			assert.NotContains(t, out, "check epic status", "git gets no path outside the repository")
			assert.Equal(t, !tc.outside, strings.Contains(out, "the epic is not committed"))
		})
	}
}

func TestRunDesignReviewMode_Interrupted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	tests := []struct {
		name     string
		question string // the question that is interrupted
		cancel   bool   // cancel the context instead of the selection
		wantErr  error
	}{
		{name: "reviewer question", question: designReviewQuestion, wantErr: input.ErrSelectionCanceled},
		{name: "start question", question: startStoryQuestion, wantErr: input.ErrSelectionCanceled},
		{name: "context at the start question", question: startStoryQuestion, cancel: true, wantErr: context.Canceled},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupDesignReviewFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			orig := newInputCollector
			t.Cleanup(func() { newInputCollector = orig })
			newInputCollector = func(bool) processor.InputCollector {
				return &mocks.InputCollectorMock{
					AskQuestionFunc: func(_ context.Context, question string, _ []string) (string, error) {
						if question != tc.question {
							return "Skip review", nil
						}
						if tc.cancel {
							cancel()
							return "", nil
						}
						return "", input.ErrSelectionCanceled
					},
				}
			}

			_, err := fx.review(ctx, t, fx.epicFile)
			require.ErrorIs(t, err, tc.wantErr)
			assert.Contains(t, fx.reviewLog(t), "Failed:")
			assert.Empty(t, fx.files(t, ".ralphex/progress", "progress-story-*.txt"))
		})
	}
}

func TestRunDesignReviewMode_MissingEpic(t *testing.T) {
	fx := setupPlanModeFixture(t)

	err := runDesignReviewMode(t.Context(), opts{DesignReview: true, PlanFile: "docs/designs/none.md", NoColor: true},
		fx.req, plan.NewSelector(fx.req.Config.PlansDir, testColors()))

	require.ErrorContains(t, err, "select epic: epic file not found: docs/designs/none.md")
	assert.NoDirExists(t, filepath.Join(fx.dir, ".ralphex", "progress"))
}

// the model and effort of the review and revision sessions follow design_model, plan_model, task_model
func TestRunRoutesDesignReviewMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	claudeModels := "design_model = haiku:low\nplan_model = opus:high\ntask_model = sonnet:medium\n"
	codexModels := "design_model = gpt-design:low\nplan_model = gpt-plan:xhigh\ntask_model = gpt-task:medium\n"
	tests := []struct {
		name   string
		codex  bool
		config string // model options of the config file
		flag   string // --design-model value
		spec   string // spec of the banner and the progress header
		want   []string
	}{
		{name: "claude design flag", config: claudeModels, flag: "fable:max", spec: "fable:max",
			want: []string{"--model fable", "--effort max"}},
		{name: "claude design_model", config: claudeModels, spec: "haiku:low",
			want: []string{"--model haiku", "--effort low"}},
		{name: "claude plan_model", config: "plan_model = opus:high\ntask_model = sonnet:medium\n", spec: "opus:high",
			want: []string{"--model opus", "--effort high"}},
		{name: "claude task_model", config: "task_model = sonnet:medium\n", spec: "sonnet:medium",
			want: []string{"--model sonnet", "--effort medium"}},
		{name: "codex design_model", codex: true, config: codexModels, spec: "gpt-design:low",
			want: []string{`model="gpt-design"`, "model_reasoning_effort=low"}},
		{name: "codex plan_model", codex: true, config: "plan_model = gpt-plan:xhigh\ntask_model = gpt-task:medium\n",
			spec: "gpt-plan:xhigh", want: []string{`model="gpt-plan"`, "model_reasoning_effort=xhigh"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupDesignReviewFixture(t)
			stubDesignReviewCollector(t, "Same agent", stopHere)
			cfgText := "claude_command = " + fx.command + "\niteration_delay_ms = 1\n" + tc.config
			if tc.codex {
				fake := filepath.Join(t.TempDir(), "fake-codex")
				writeExecutable(t, fake, "#!/bin/sh\nprompt=$(cat)\necho \"$@\" >> '"+fx.argsFile+"'\n"+
					"case \"$prompt\" in\n"+
					"*'Revise an existing epic'*) echo '<<<RALPHEX:PLAN_READY>>>' ;;\n"+
					"*) echo 'MAJOR: Story 1 - the export has no size limit' ;;\n"+
					"esac\n")
				cfgText += "executor = codex\ncodex_command = " + fake +
					"\ncodex_model = gpt-default\ncodex_reasoning_effort = high\n"
			}
			configDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(configDir, "config"), []byte(cfgText), 0o600))

			var err error
			out := captureStdout(t, func() {
				err = run(t.Context(), opts{DesignReview: true, DesignModel: tc.flag, NoColor: true,
					ConfigDir: configDir, MaxIterations: 10})
			})
			require.NoError(t, err)

			assert.Contains(t, out, "starting design review")
			assert.Contains(t, out, "design model: "+tc.spec+"\n")
			assert.Contains(t, fx.reviewLog(t), "Design model: "+tc.spec+"\n")
			calls := fx.calls(t)
			require.Len(t, calls, 2, "the review and the revision")
			for _, call := range calls {
				for _, want := range tc.want {
					assert.Contains(t, call, want)
				}
			}
		})
	}
}

// a stopped --story run continues when the same command runs again: an interrupted planner session is
// resumed, and a plan that is already written goes to the review with no planner session.
func TestRunStoryMode_Restart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	const readyEvent = `{"type":"assistant","message":{"content":` +
		`[{"type":"text","text":"<<<RALPHEX:PLAN_READY>>>"}]}}`
	tests := []struct {
		name         string
		diesAtReview bool     // the first run ends at the review question, after PLAN_READY
		wantSessions []string // session flags of the planner calls of both runs
		wantLog      string
	}{
		{name: "died in the planner session", wantSessions: []string{"--session-id", "--resume"},
			wantLog: "resuming the interrupted plan session of the previous run"},
		{name: "died at the review question", diesAtReview: true, wantSessions: []string{"--session-id"},
			wantLog: "plan already written by the previous run"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := setupStoryFixture(t)
			newPlan := filepath.Join(fx.dir, "docs", "plans", "created.md")
			flagsFile := filepath.Join(t.TempDir(), "session-flags")
			died := filepath.Join(t.TempDir(), "died")
			die := "if [ ! -f '" + died + "' ]; then touch '" + died + "'; exit 1; fi\n"
			if tc.diesAtReview {
				die = ""
			}
			// the fake is named claude, so the executor can resume
			fakeClaude := filepath.Join(t.TempDir(), "claude")
			writeExecutable(t, fakeClaude, "#!/bin/sh\ncat > /dev/null\n"+
				"while [ $# -gt 0 ]; do case \"$1\" in --session-id|--resume) echo \"$1 $2\" >> '"+flagsFile+"';; esac; shift; done\n"+
				die+"printf '# Created\\n\\n## Overview\\nx\\n' > '"+newPlan+"'\necho '"+readyEvent+"'\n")
			fx.req.Config.ClaudeCommand = fakeClaude

			origCollector := newInputCollector
			t.Cleanup(func() { newInputCollector = origCollector })
			interrupt := tc.diesAtReview
			newInputCollector = func(bool) processor.InputCollector {
				return &mocks.InputCollectorMock{
					AskQuestionFunc: func(context.Context, string, []string) (string, error) {
						if interrupt {
							interrupt = false
							return "", input.ErrSelectionCanceled
						}
						return "Skip review", nil
					},
				}
			}
			impl := stubImplementationRequest(t)
			o := opts{Story: "2", NoColor: true, MaxIterations: 2}
			selector := plan.NewSelector(fx.req.Config.PlansDir, testColors())

			require.Error(t, runStoryMode(t.Context(), o, fx.req, selector))
			require.Empty(t, impl.PlanFile)
			require.NoError(t, runStoryMode(t.Context(), o, fx.req, selector))

			assert.Equal(t, "created.md", filepath.Base(impl.PlanFile))
			assert.Equal(t, fx.epicFile, impl.EpicFile, "the restart keeps the epic with the story")
			data, err := os.ReadFile(flagsFile) //nolint:gosec // test reads its own temp file
			require.NoError(t, err)
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			require.Len(t, lines, len(tc.wantSessions))
			_, id, found := strings.Cut(lines[0], " ")
			require.True(t, found, lines[0])
			for i, flag := range tc.wantSessions {
				assert.Equal(t, flag+" "+id, lines[i])
			}
			log, err := os.ReadFile(filepath.Join(fx.dir, ".ralphex", "progress", "progress-story-20260101-export-2.txt"))
			require.NoError(t, err)
			assert.Contains(t, string(log), tc.wantLog)
			assert.Contains(t, string(log), "Completed:")
		})
	}
}

// a standalone review keeps no restart state, so the same command works again after a failed or an
// interrupted run: it asks for the reviewer, applies the findings and completes the kept log.
func TestRunReviewModes_SecondRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fakes")
	}
	const findingsQuestion = "Which findings should be applied?"
	modes := []struct {
		name     string
		question string // reviewer question
		file     string // reviewed file, relative to the repository root
		log      string // progress file name
		run      func(context.Context, opts, executePlanRequest, *plan.Selector) error
	}{
		{name: "plan review", question: "Review the plan before implementation?", file: "docs/plans/feature.md",
			log: "progress-feature-plan-review.txt", run: runPlanReviewMode},
		{name: "design review", question: designReviewQuestion, file: "docs/designs/20260101-export.md",
			log: "progress-20260101-export-design-review.txt", run: runDesignReviewMode},
	}
	failures := []struct {
		name      string
		interrupt string // question that is interrupted in the first run; "reviewer" means the reviewer question
		limit     bool   // the first reviewer session hits a rate limit
		wantErr   string
	}{
		{name: "interrupted reviewer question", interrupt: "reviewer", wantErr: "selection canceled"},
		{name: "interrupted findings question", interrupt: findingsQuestion, wantErr: "selection canceled"},
		{name: "rate limit in the review", limit: true, wantErr: "You've hit your limit"},
	}
	for _, mode := range modes {
		for _, failure := range failures {
			t.Run(mode.name+", "+failure.name, func(t *testing.T) {
				fx := setupStoryFixture(t) // holds both a plan and an epic
				file := filepath.Join(fx.dir, filepath.FromSlash(mode.file))

				dir := t.TempDir()
				event := func(name, text string) string {
					data, err := json.Marshal(map[string]any{"type": "assistant",
						"message": map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}})
					require.NoError(t, err)
					path := filepath.Join(dir, name)
					require.NoError(t, os.WriteFile(path, append(data, '\n'), 0o600))
					return path
				}
				findings := event("findings.json", "MAJOR: Overview - there is no size limit")
				ready := event("ready.json", "<<<RALPHEX:PLAN_READY>>>")
				limitFlag := filepath.Join(dir, "limit")
				if failure.limit {
					require.NoError(t, os.WriteFile(limitFlag, nil, 0o600))
				}
				fakeClaude := filepath.Join(dir, "claude")
				writeExecutable(t, fakeClaude, "#!/bin/sh\nprompt=$(cat)\n"+
					"if [ -f '"+limitFlag+"' ]; then rm '"+limitFlag+"'; echo \"You've hit your limit\"; exit 1; fi\n"+
					"case \"$prompt\" in\n"+
					"*'Findings to apply'*) printf '\\nrevised by the review\\n' >> '"+file+"'; cat '"+ready+"' ;;\n"+
					"*) cat '"+findings+"' ;;\n"+
					"esac\n")
				fx.req.Config.ClaudeCommand = fakeClaude

				interrupt := failure.interrupt
				if interrupt == "reviewer" {
					interrupt = mode.question
				}
				applied := false
				origCollector := newInputCollector
				t.Cleanup(func() { newInputCollector = origCollector })
				newInputCollector = func(bool) processor.InputCollector {
					return &mocks.InputCollectorMock{
						AskQuestionFunc: func(_ context.Context, question string, _ []string) (string, error) {
							if question == interrupt {
								interrupt = ""
								return "", input.ErrSelectionCanceled
							}
							switch question {
							case mode.question:
								if applied {
									return "Skip review", nil
								}
								return "Same agent", nil
							case findingsQuestion:
								applied = true
								return "All findings", nil
							}
							return "Stop here", nil
						},
					}
				}
				stubContinue(t, false)
				o := opts{PlanFile: file, NoColor: true, MaxIterations: 2}
				selector := plan.NewSelector(fx.req.Config.PlansDir, testColors())
				logPath := filepath.Join(fx.dir, ".ralphex", "progress", mode.log)

				require.ErrorContains(t, mode.run(t.Context(), o, fx.req, selector), failure.wantErr)
				log, err := os.ReadFile(logPath) //nolint:gosec // test reads its own temp file
				require.NoError(t, err)
				require.Contains(t, string(log), "Failed:")

				require.NoError(t, mode.run(t.Context(), o, fx.req, selector))

				content, err := os.ReadFile(file) //nolint:gosec // test reads its own temp file
				require.NoError(t, err)
				assert.Equal(t, 1, strings.Count(string(content), "revised by the review"))
				log, err = os.ReadFile(logPath) //nolint:gosec // test reads its own temp file
				require.NoError(t, err)
				for _, want := range []string{"Failed:", "--- restarted at", "Completed:"} {
					assert.Contains(t, string(log), want)
				}
			})
		}
	}
}

func TestExecutePlan_summaryNamesArchivedPlan(t *testing.T) {
	const dashed, compact = "docs/plans/2026-05-12-foo.md", "docs/plans/20260512-foo.md"
	tests := []struct {
		name  string
		files []string
		want  string
	}{
		{name: "same name", files: []string{dashed}, want: "docs/plans/completed/2026-05-12-foo.md"},
		{name: "renamed", files: []string{compact}, want: "docs/plans/completed/20260512-foo.md"},
		{name: "renamed, with an earlier plan under the old name",
			files: []string{compact, "docs/plans/completed/2026-05-12-foo.md"}, want: "docs/plans/completed/20260512-foo.md"},
		{name: "renamed and archived by the run",
			files: []string{"docs/plans/completed/20260512-foo.md"}, want: "docs/plans/completed/20260512-foo.md"},
		{name: "renamed and ignored", files: []string{compact, "docs/plans/.gitignore"},
			want: "docs/plans/completed/20260512-foo.md"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(setupTestRepo(t))
			root, err := os.Getwd()
			require.NoError(t, err)
			for _, file := range tc.files {
				content := "# Foo\n\n### Task 1: do it\n\n- [x] step\n"
				if filepath.Base(file) == ".gitignore" {
					content = "*\n"
				}
				path := filepath.Join(root, filepath.FromSlash(file))
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			}
			runGit(t, root, "checkout", "-b", "feature")
			runGit(t, root, "add", ".")
			runGit(t, root, "commit", "--allow-empty", "-m", "task 1 done")
			gitSvc, err := git.NewService(root, noopLogger())
			require.NoError(t, err)
			fake := filepath.Join(t.TempDir(), "fake-claude")
			writeExecutable(t, fake, "#!/bin/sh\necho '{\"type\":\"assistant\",\"message\":{\"content\":"+
				"[{\"type\":\"text\",\"text\":\"<<<RALPHEX:ALL_TASKS_DONE>>>\"}]}}'\n")

			output := captureStdout(t, func() {
				err = executePlan(t.Context(), opts{MaxIterations: 1, NoColor: true}, executePlanRequest{
					PlanFile: filepath.Join(root, filepath.FromSlash(dashed)), Mode: processor.ModeTasksOnly, GitSvc: gitSvc,
					Config: &config.Config{MovePlanOnCompletion: true, ClaudeCommand: fake}, Colors: testColors(),
					DefaultBranch: "master", BaseRef: "master",
				})
			})
			require.NoError(t, err)
			_, summary, _ := strings.Cut(output, "\ncompleted in ")
			assert.Contains(t, summary, "  plan: "+filepath.FromSlash(tc.want)+"\n")
			assert.FileExists(t, filepath.Join(root, filepath.FromSlash(tc.want)))
		})
	}
}

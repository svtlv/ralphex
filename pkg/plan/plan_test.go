package plan

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/progress"
)

func TestNewSelector(t *testing.T) {
	colors := progress.NewColors(config.ColorConfig{
		Task: "0,255,0", Review: "255,255,0", Codex: "255,165,0",
		ClaudeEval: "0,255,255", Warn: "255,165,0", Error: "255,0,0",
		Signal: "255,0,255", Timestamp: "128,128,128", Info: "255,255,255",
	})

	sel := NewSelector("/tmp/plans", colors)
	assert.Equal(t, "/tmp/plans", sel.PlansDir)
	assert.Equal(t, colors, sel.Colors)
}

func TestSelector_Select(t *testing.T) {
	colors := progress.NewColors(config.ColorConfig{
		Task: "0,255,0", Review: "255,255,0", Codex: "255,165,0",
		ClaudeEval: "0,255,255", Warn: "255,165,0", Error: "255,0,0",
		Signal: "255,0,255", Timestamp: "128,128,128", Info: "255,255,255",
	})

	t.Run("existing file returns absolute path", func(t *testing.T) {
		tmpDir := t.TempDir()
		planFile := filepath.Join(tmpDir, "test.md")
		require.NoError(t, os.WriteFile(planFile, []byte("# Test"), 0o600))

		sel := NewSelector(tmpDir, colors)
		result, err := sel.Select(context.Background(), planFile, false)
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(result))
		assert.Equal(t, planFile, result)
	})

	t.Run("non-existing file returns error", func(t *testing.T) {
		tmpDir := t.TempDir()
		sel := NewSelector(tmpDir, colors)
		_, err := sel.Select(context.Background(), "/nonexistent/plan.md", false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plan file not found")
	})

	t.Run("empty planFile with optional returns empty string", func(t *testing.T) {
		tmpDir := t.TempDir()
		sel := NewSelector(tmpDir, colors)
		result, err := sel.Select(context.Background(), "", true)
		require.NoError(t, err)
		assert.Empty(t, result)
	})

	t.Run("empty planFile without optional returns error", func(t *testing.T) {
		tmpDir := t.TempDir()
		sel := NewSelector(tmpDir, colors)
		_, err := sel.Select(context.Background(), "", false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no plans found")
	})
}

func TestSelector_SelectWithFzf(t *testing.T) {
	colors := progress.NewColors(config.ColorConfig{
		Task: "0,255,0", Review: "255,255,0", Codex: "255,165,0",
		ClaudeEval: "0,255,255", Warn: "255,165,0", Error: "255,0,0",
		Signal: "255,0,255", Timestamp: "128,128,128", Info: "255,255,255",
	})

	t.Run("missing directory returns error", func(t *testing.T) {
		sel := NewSelector("/nonexistent", colors)
		_, err := sel.selectWithFzf(context.Background())
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrNoPlansFound)
	})

	t.Run("empty directory returns error", func(t *testing.T) {
		tmpDir := t.TempDir()
		sel := NewSelector(tmpDir, colors)
		_, err := sel.selectWithFzf(context.Background())
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrNoPlansFound)
	})

	t.Run("single plan auto-selects", func(t *testing.T) {
		tmpDir := t.TempDir()
		planFile := filepath.Join(tmpDir, "test.md")
		require.NoError(t, os.WriteFile(planFile, []byte("# Test"), 0o600))

		sel := NewSelector(tmpDir, colors)
		result, err := sel.selectWithFzf(context.Background())
		require.NoError(t, err)
		assert.Equal(t, planFile, result)
	})
}

func TestSelector_Find(t *testing.T) {
	dir := t.TempDir()
	plansDir := filepath.Join(dir, "plans")
	require.NoError(t, os.MkdirAll(filepath.Join(plansDir, "completed"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(plansDir, "feature.md"), []byte("# x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "outside.md"), []byte("# x"), 0o600))
	sel := NewSelector(plansDir, nil)

	tests := []struct {
		name string
		file string
		want string
	}{
		{name: "existing plan", file: "feature.md", want: filepath.Join(plansDir, "feature.md")},
		{name: "missing plan", file: "other.md"},
		{name: "directory", file: "completed"},
		{name: "empty name", file: ""},
		{name: "parent path", file: filepath.Join("..", "outside.md")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, sel.Find(tc.file))
		})
	}
}

func TestSelector_SelectEpic(t *testing.T) {
	colors := progress.NewColors(config.ColorConfig{
		Task: "0,255,0", Review: "255,255,0", Codex: "255,165,0",
		ClaudeEval: "0,255,255", Warn: "255,165,0", Error: "255,0,0",
		Signal: "255,0,255", Timestamp: "128,128,128", Info: "255,255,255",
	})

	tests := []struct {
		name    string
		files   []string // created below the temp dir, which is the working directory
		file    string
		want    string // relative to the temp dir
		wantErr string
	}{
		{name: "explicit file", files: []string{"other/my-epic.md", "docs/designs/a.md"}, file: "other/my-epic.md",
			want: "other/my-epic.md"},
		{name: "explicit file missing", files: []string{"docs/designs/a.md"}, file: "nope.md",
			wantErr: "epic file not found: nope.md, pass the path of an existing epic file"},
		{name: "explicit directory", files: []string{"docs/designs/a.md"}, file: "docs/designs",
			wantErr: "epic file not found"},
		{name: "single epic is auto-selected", files: []string{"docs/designs/a.md"}, want: "docs/designs/a.md"},
		{name: "completed epics and other files are ignored",
			files: []string{"docs/designs/a.md", "docs/designs/completed/b.md", "docs/designs/notes.txt"},
			want:  "docs/designs/a.md"},
		{name: "directory missing", wantErr: "no epics found in docs/designs, pass the epic file"},
		{name: "only completed epics", files: []string{"docs/designs/completed/b.md"},
			wantErr: "no epics found in docs/designs, pass the epic file"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			t.Chdir(tmpDir)
			for _, f := range tc.files {
				require.NoError(t, os.MkdirAll(filepath.Dir(f), 0o750))
				require.NoError(t, os.WriteFile(f, []byte("# Epic"), 0o600))
			}

			got, err := NewSelector("docs/plans", colors).SelectEpic(context.Background(), tc.file, "docs/designs")
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, filepath.ToSlash(err.Error()), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(tmpDir, filepath.FromSlash(tc.want)), got)
		})
	}
}

func TestSelector_SelectEpic_Fzf(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake fzf is a shell script")
	}
	colors := progress.NewColors(config.ColorConfig{
		Task: "0,255,0", Review: "255,255,0", Codex: "255,165,0",
		ClaudeEval: "0,255,255", Warn: "255,165,0", Error: "255,0,0",
		Signal: "255,0,255", Timestamp: "128,128,128", Info: "255,255,255",
	})

	tests := []struct {
		name    string
		script  string // body of the fake fzf, empty means that there is no fzf
		want    string
		wantErr string
	}{
		{name: "chosen epic", script: `while read -r line || [ -n "$line" ]; do last="$line"; done; echo "$last"`, want: "b.md"},
		{name: "canceled", script: "exit 130", wantErr: "no epic selected, pass the epic file as argument"},
		{name: "nothing chosen", script: "exit 0", wantErr: "no epic selected, pass the epic file as argument"},
		{name: "no fzf", wantErr: "fzf not found, please provide epic file as argument"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"a.md", "b.md"} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("# Epic"), 0o600))
			}
			bin := t.TempDir()
			if tc.script != "" {
				fzf := filepath.Join(bin, "fzf")
				require.NoError(t, os.WriteFile(fzf, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700)) //nolint:gosec // test script
			}
			t.Setenv("PATH", bin)

			got, err := NewSelector("docs/plans", colors).SelectEpic(context.Background(), "", dir)
			planGot, planErr := NewSelector(dir, colors).Select(context.Background(), "", false)
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				// the plan picker shares the fzf call and names its own kind of file
				wantPlanErr := strings.ReplaceAll(tc.wantErr, "epic", "plan")
				require.EqualError(t, planErr, strings.TrimSuffix(wantPlanErr, ", pass the plan file as argument"))
				return
			}
			require.NoError(t, err)
			require.NoError(t, planErr)
			assert.Equal(t, filepath.Join(dir, tc.want), got)
			assert.Equal(t, filepath.Join(dir, tc.want), planGot)
		})
	}
}

func TestSelector_SelectEpic_PatternCharactersInPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app[old]")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "completed.md"), 0o750)) // a directory is no epic
	epic := filepath.Join(dir, "epic.md")
	require.NoError(t, os.WriteFile(epic, []byte("# Epic"), 0o600))

	got, err := NewSelector("docs/plans", progress.NewColors(config.ColorConfig{
		Task: "0,255,0", Review: "255,255,0", Codex: "255,165,0",
		ClaudeEval: "0,255,255", Warn: "255,165,0", Error: "255,0,0",
		Signal: "255,0,255", Timestamp: "128,128,128", Info: "255,255,255",
	})).SelectEpic(context.Background(), "", dir)
	require.NoError(t, err)
	assert.Equal(t, epic, got)
}

func TestSelector_FindRecent(t *testing.T) {
	colors := progress.NewColors(config.ColorConfig{
		Task: "0,255,0", Review: "255,255,0", Codex: "255,165,0",
		ClaudeEval: "0,255,255", Warn: "255,165,0", Error: "255,0,0",
		Signal: "255,0,255", Timestamp: "128,128,128", Info: "255,255,255",
	})

	t.Run("finds most recent plan", func(t *testing.T) {
		tmpDir := t.TempDir()
		startTime := time.Now()

		// create older plan
		oldPlan := filepath.Join(tmpDir, "old.md")
		require.NoError(t, os.WriteFile(oldPlan, []byte("# Old"), 0o600))
		oldTime := startTime.Add(1 * time.Second)
		require.NoError(t, os.Chtimes(oldPlan, oldTime, oldTime))

		// create newer plan
		newPlan := filepath.Join(tmpDir, "new.md")
		require.NoError(t, os.WriteFile(newPlan, []byte("# New"), 0o600))
		newTime := startTime.Add(2 * time.Second)
		require.NoError(t, os.Chtimes(newPlan, newTime, newTime))

		sel := NewSelector(tmpDir, colors)
		result := sel.FindRecent(startTime)
		assert.Equal(t, newPlan, result)
	})

	t.Run("returns empty if no plans after startTime", func(t *testing.T) {
		tmpDir := t.TempDir()
		planFile := filepath.Join(tmpDir, "old.md")
		require.NoError(t, os.WriteFile(planFile, []byte("# Old"), 0o600))

		oldTime := time.Now().Add(-1 * time.Hour)
		require.NoError(t, os.Chtimes(planFile, oldTime, oldTime))

		sel := NewSelector(tmpDir, colors)
		result := sel.FindRecent(time.Now())
		assert.Empty(t, result)
	})

	t.Run("returns empty if directory empty", func(t *testing.T) {
		tmpDir := t.TempDir()
		sel := NewSelector(tmpDir, colors)
		result := sel.FindRecent(time.Now())
		assert.Empty(t, result)
	})
}

func TestExtractBranchName(t *testing.T) {
	tests := []struct {
		name     string
		planFile string
		want     string
	}{
		{
			name:     "simple name without date",
			planFile: "/path/to/feature.md",
			want:     "feature",
		},
		{
			name:     "name with date prefix",
			planFile: "/path/to/2024-01-15-feature.md",
			want:     "feature",
		},
		{
			name:     "name with date and dashes",
			planFile: "/path/to/2024-01-15-my-feature.md",
			want:     "my-feature",
		},
		{
			name:     "only date prefix",
			planFile: "/path/to/2024-01-15-.md",
			want:     "2024-01-15-",
		},
		{
			name:     "no extension",
			planFile: "/path/to/feature",
			want:     "feature",
		},
		{
			name:     "compact date prefix",
			planFile: "/path/to/20240115-my-feature.md",
			want:     "my-feature",
		},
		{
			name:     "leading digit in the name is kept",
			planFile: "/path/to/2fa-login.md",
			want:     "2fa-login",
		},
		{
			name:     "leading digit in the name is kept after a date prefix",
			planFile: "/path/to/2024-01-15-3d-viewer.md",
			want:     "3d-viewer",
		},
		{
			name:     "digits glued to a word are not a date",
			planFile: "/path/to/1password-sync.md",
			want:     "1password-sync",
		},
		{
			name:     "date followed by an underscore keeps the whole name",
			planFile: "/path/to/2024-01-15_login.md",
			want:     "2024-01-15_login",
		},
		{
			name:     "number prefix that is not a date",
			planFile: "/path/to/404-handler.md",
			want:     "404-handler",
		},
		{
			name:     "compact date followed by a number prefix",
			planFile: "/path/to/20240115-2-factor-auth.md",
			want:     "2-factor-auth",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ExtractBranchName(tt.planFile)
			assert.Equal(t, tt.want, result)
		})
	}
}

func TestPromptDescription(t *testing.T) {
	colors := progress.NewColors(config.ColorConfig{
		Task: "0,255,0", Review: "255,255,0", Codex: "255,165,0",
		ClaudeEval: "0,255,255", Warn: "255,165,0", Error: "255,0,0",
		Signal: "255,0,255", Timestamp: "128,128,128", Info: "255,255,255",
	})

	t.Run("returns trimmed input", func(t *testing.T) {
		input := strings.NewReader("  add feature  \n")
		result := PromptDescription(context.Background(), input, colors)
		assert.Equal(t, "add feature", result)
	})

	t.Run("returns empty on EOF", func(t *testing.T) {
		input := strings.NewReader("")
		result := PromptDescription(context.Background(), input, colors)
		assert.Empty(t, result)
	})

	t.Run("handles context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // cancel immediately

		input := strings.NewReader("add feature\n")
		result := PromptDescription(ctx, input, colors)
		assert.Empty(t, result)
	})
}

package plugin_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// manifest file locations, relative to the repository root
const (
	claudeMarketplacePath = ".claude-plugin/marketplace.json"
	codexMarketplacePath  = ".agents/plugins/marketplace.json"
	claudePluginPath      = "plugin/.claude-plugin/plugin.json"
	codexPluginPath       = "plugin/.codex-plugin/plugin.json"
)

type marketplaceEntry struct {
	Name        string          `json:"name"`
	Source      json.RawMessage `json:"source"`
	Description string          `json:"description"`
	Category    string          `json:"category"`
	Policy      struct {
		Installation   string `json:"installation"`
		Authentication string `json:"authentication"`
	} `json:"policy"`
}

type marketplaceFile struct {
	Name  string `json:"name"`
	Owner struct {
		Name string `json:"name"`
	} `json:"owner"`
	Interface struct {
		DisplayName string `json:"displayName"`
	} `json:"interface"`
	Plugins []marketplaceEntry `json:"plugins"`
}

type pluginFile struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Author      struct {
		Name string `json:"name"`
	} `json:"author"`
	Homepage   string   `json:"homepage"`
	Repository string   `json:"repository"`
	License    string   `json:"license"`
	Keywords   []string `json:"keywords"`
	Skills     string   `json:"skills"`
}

// repoRoot returns the repository root, one level above the plugin package folder.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	return root
}

func readJSON(root, rel string, out any) error {
	data, err := os.ReadFile(filepath.Join(root, rel)) //nolint:gosec // test reads fixed repository paths
	if err != nil {
		return fmt.Errorf("read %s: %w", rel, err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("parse %s: %w", rel, err)
	}
	return nil
}

// localSourcePath returns the plugin folder named by a marketplace source, which is
// either a plain string (claude) or an object with source "local" and a path (codex).
func localSourcePath(raw json.RawMessage) (string, error) {
	var plain string
	if err := json.Unmarshal(raw, &plain); err == nil {
		return plain, nil
	}
	var obj struct {
		Source string `json:"source"`
		Path   string `json:"path"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", fmt.Errorf("unsupported source: %w", err)
	}
	if obj.Source != "local" {
		return "", fmt.Errorf("source kind %q is not local", obj.Source)
	}
	return obj.Path, nil
}

// checkManifests loads the four manifests under root and reports the first disagreement.
func checkManifests(root string) error {
	var cm, xm marketplaceFile
	var cp, xp pluginFile
	if err := readJSON(root, claudeMarketplacePath, &cm); err != nil {
		return err
	}
	if err := readJSON(root, codexMarketplacePath, &xm); err != nil {
		return err
	}
	if err := readJSON(root, claudePluginPath, &cp); err != nil {
		return err
	}
	if err := readJSON(root, codexPluginPath, &xp); err != nil {
		return err
	}

	if len(cm.Plugins) != 1 || len(xm.Plugins) != 1 {
		return fmt.Errorf("each marketplace must list exactly one plugin, got %d and %d", len(cm.Plugins), len(xm.Plugins))
	}
	names := []string{cm.Plugins[0].Name, xm.Plugins[0].Name, cp.Name, xp.Name}
	for _, n := range names {
		if n != names[0] {
			return fmt.Errorf("plugin names disagree: %v", names)
		}
	}
	if cp.Version == "" || cp.Version != xp.Version {
		return fmt.Errorf("plugin versions disagree: %q and %q", cp.Version, xp.Version)
	}
	if cp.Description == "" || cp.Description != xp.Description || cp.Description != cm.Plugins[0].Description {
		return errors.New("plugin descriptions disagree")
	}

	for _, entry := range []marketplaceEntry{cm.Plugins[0], xm.Plugins[0]} {
		rel, err := localSourcePath(entry.Source)
		if err != nil {
			return err
		}
		dir := filepath.Join(root, rel)
		if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
			return fmt.Errorf("source %q is not a directory", rel)
		}
		for _, manifest := range []string{".claude-plugin/plugin.json", ".codex-plugin/plugin.json"} {
			if _, statErr := os.Stat(filepath.Join(dir, manifest)); statErr != nil {
				return fmt.Errorf("source %q has no %s", rel, manifest)
			}
		}
	}
	return nil
}

// copyManifests copies the four manifests and the plugin folder markers into dst.
func copyManifests(t *testing.T, src, dst string) {
	t.Helper()
	for _, rel := range []string{claudeMarketplacePath, codexMarketplacePath, claudePluginPath, codexPluginPath} {
		data, err := os.ReadFile(filepath.Join(src, rel)) //nolint:gosec // test reads fixed repository paths
		require.NoError(t, err)
		target := filepath.Join(dst, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
		require.NoError(t, os.WriteFile(target, data, 0o600))
	}
}

func TestManifests_Valid(t *testing.T) {
	require.NoError(t, checkManifests(repoRoot(t)))
}

func TestManifests_Fields(t *testing.T) {
	root := repoRoot(t)

	var cm, xm marketplaceFile
	require.NoError(t, readJSON(root, claudeMarketplacePath, &cm))
	require.NoError(t, readJSON(root, codexMarketplacePath, &xm))
	var cp, xp pluginFile
	require.NoError(t, readJSON(root, claudePluginPath, &cp))
	require.NoError(t, readJSON(root, codexPluginPath, &xp))

	t.Run("claude marketplace", func(t *testing.T) {
		assert.Equal(t, "ralphex", cm.Name)
		assert.Equal(t, "svtlv", cm.Owner.Name)
		src, err := localSourcePath(cm.Plugins[0].Source)
		require.NoError(t, err)
		assert.Equal(t, "./plugin", src)
	})

	t.Run("codex marketplace", func(t *testing.T) {
		assert.Equal(t, "ralphex", xm.Name)
		assert.NotEmpty(t, xm.Interface.DisplayName)
		src, err := localSourcePath(xm.Plugins[0].Source)
		require.NoError(t, err)
		assert.Equal(t, "./plugin", src)
		assert.Equal(t, "AVAILABLE", xm.Plugins[0].Policy.Installation)
		assert.Equal(t, "ON_INSTALL", xm.Plugins[0].Policy.Authentication)
		assert.Equal(t, "Productivity", xm.Plugins[0].Category)
	})

	t.Run("plugin manifests", func(t *testing.T) {
		for name, p := range map[string]pluginFile{"claude": cp, "codex": xp} {
			assert.Equal(t, "ralphex", p.Name, name)
			assert.Equal(t, "0.1.0", p.Version, name)
			assert.Equal(t, "svtlv", p.Author.Name, name)
			assert.Equal(t, "https://github.com/svtlv/ralphex", p.Repository, name)
			assert.NotEmpty(t, p.Homepage, name)
			assert.Equal(t, "MIT", p.License, name)
			assert.NotEmpty(t, p.Keywords, name)
		}
		assert.Empty(t, cp.Skills, "claude plugin finds skills by convention")
		assert.Equal(t, "./skills/", xp.Skills)
	})
}

func TestCheckManifests_Negative(t *testing.T) {
	root := repoRoot(t)

	tests := []struct {
		name    string
		mutate  func(t *testing.T, dir string)
		wantErr string
	}{
		{
			name: "version mismatch",
			mutate: func(t *testing.T, dir string) {
				rewrite(t, dir, codexPluginPath, `"version": "0.1.0"`, `"version": "0.2.0"`)
			},
			wantErr: "versions disagree",
		},
		{
			name: "name mismatch",
			mutate: func(t *testing.T, dir string) {
				rewrite(t, dir, claudePluginPath, `"name": "ralphex"`, `"name": "other"`)
			},
			wantErr: "names disagree",
		},
		{
			name: "description mismatch",
			mutate: func(t *testing.T, dir string) {
				rewrite(t, dir, codexPluginPath, `"description": "Learn,`, `"description": "Different,`)
			},
			wantErr: "descriptions disagree",
		},
		{
			name: "missing source folder",
			mutate: func(t *testing.T, dir string) {
				rewrite(t, dir, claudeMarketplacePath, `"source": "./plugin"`, `"source": "./missing"`)
			},
			wantErr: "is not a directory",
		},
		{
			name: "invalid json",
			mutate: func(t *testing.T, dir string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, claudePluginPath), []byte("{"), 0o600))
			},
			wantErr: "parse",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			copyManifests(t, root, dir)
			// plugin folder of the copy is the temp dir itself, so the source "./plugin" resolves
			tc.mutate(t, dir)
			err := checkManifests(dir)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}

	t.Run("unmodified copy passes", func(t *testing.T) {
		dir := t.TempDir()
		copyManifests(t, root, dir)
		require.NoError(t, checkManifests(dir))
	})
}

// rewrite replaces old with updated in a file under dir and fails when old is absent.
func rewrite(t *testing.T, dir, rel, old, updated string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	data, err := os.ReadFile(path) //nolint:gosec // path is inside the test temp dir
	require.NoError(t, err)
	require.Contains(t, string(data), old)
	out := []byte(strings.Replace(string(data), old, updated, 1))
	require.NoError(t, os.WriteFile(path, out, 0o600))
}

// skill file helpers

type skillFrontmatter struct {
	Name         string `yaml:"name"`
	Description  string `yaml:"description"`
	ArgumentHint string `yaml:"argument-hint"`
	AllowedTools string `yaml:"allowed-tools"`
}

// splitSkill separates the YAML frontmatter of a SKILL.md from its body.
func splitSkill(content string) (skillFrontmatter, string, error) {
	var fm skillFrontmatter
	rest, ok := strings.CutPrefix(content, "---\n")
	if !ok {
		return fm, "", errors.New("skill has no frontmatter")
	}
	head, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return fm, "", errors.New("skill frontmatter is not closed")
	}
	if err := yaml.Unmarshal([]byte(head), &fm); err != nil {
		return fm, "", fmt.Errorf("parse frontmatter: %w", err)
	}
	return fm, body, nil
}

// loadRalphexSkill reads plugin/skills/ralphex/SKILL.md and returns its frontmatter and body.
func loadRalphexSkill(t *testing.T) (skillFrontmatter, string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "plugin", "skills", "ralphex", "SKILL.md"))
	require.NoError(t, err)
	fm, body, err := splitSkill(string(data))
	require.NoError(t, err)
	return fm, body
}

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot(t), rel)) //nolint:gosec // fixed repository path
	require.NoError(t, err)
	return string(data)
}

// section returns the text under a "## " heading up to the next "## " heading.
func section(body, heading string) string {
	_, rest, ok := strings.Cut(body, "\n## "+heading+"\n")
	if !ok {
		return ""
	}
	before, _, _ := strings.Cut(rest, "\n## ")
	return before
}

// releaseTagPattern is the release tag form of this fork: vX.Y.Z-windows.N.
var releaseTagPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)-windows\.(\d+)$`)

// parseReleaseTag returns X, Y, Z and N of a vX.Y.Z-windows.N tag. A tag without the
// -windows.N suffix (an upstream tag) or a development build is not comparable.
func parseReleaseTag(tag string) ([4]int, bool) {
	m := releaseTagPattern.FindStringSubmatch(strings.TrimSpace(tag))
	if m == nil {
		return [4]int{}, false
	}
	var out [4]int
	for i := range out {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [4]int{}, false
		}
		out[i] = n
	}
	return out, true
}

// isNewerRelease reports whether candidate is newer than installed, comparing X, Y, Z
// and N as numbers. The second result is false when either version is not comparable.
func isNewerRelease(installed, candidate string) (newer, ok bool) {
	a, okA := parseReleaseTag(installed)
	b, okB := parseReleaseTag(candidate)
	if !okA || !okB {
		return false, false
	}
	for i := range a {
		if a[i] != b[i] {
			return b[i] > a[i], true
		}
	}
	return false, true
}

func TestIsNewerRelease(t *testing.T) {
	tests := []struct {
		name           string
		installed      string
		candidate      string
		wantNewer      bool
		wantComparable bool
	}{
		{"windows.10 newer than windows.9", "v1.7.0-windows.9", "v1.7.0-windows.10", true, true},
		{"windows.9 not newer than windows.10", "v1.7.0-windows.10", "v1.7.0-windows.9", false, true},
		{"equal versions", "v1.7.0-windows.2", "v1.7.0-windows.2", false, true},
		{"minor beats windows number", "v1.7.0-windows.9", "v1.8.0-windows.1", true, true},
		{"patch compared as number", "v1.7.9-windows.1", "v1.7.10-windows.1", true, true},
		{"installed without v prefix", "1.7.0-windows.1", "v1.7.0-windows.2", true, true},
		{"upstream tag is not comparable", "v1.7.0", "v1.7.1-windows.1", false, false},
		{"candidate upstream tag is not comparable", "v1.7.0-windows.1", "v1.8.0", false, false},
		{"development build is not comparable", "dev", "v1.7.0-windows.1", false, false},
		{"unknown build is not comparable", "unknown-abc123", "v1.7.0-windows.1", false, false},
		{"empty is not comparable", "", "v1.7.0-windows.1", false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			newer, ok := isNewerRelease(tc.installed, tc.candidate)
			assert.Equal(t, tc.wantNewer, newer)
			assert.Equal(t, tc.wantComparable, ok)
		})
	}
}

func TestSplitSkill_Negative(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{"no frontmatter", "# title\n", "no frontmatter"},
		{"unclosed frontmatter", "---\nname: x\n", "not closed"},
		{"invalid yaml", "---\nname: [\n---\nbody\n", "parse frontmatter"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := splitSkill(tc.content)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}

	t.Run("valid", func(t *testing.T) {
		fm, body, err := splitSkill("---\nname: x\ndescription: d\n---\nbody\n")
		require.NoError(t, err)
		assert.Equal(t, "x", fm.Name)
		assert.Equal(t, "body\n", body)
	})
}

func TestRalphexSkill_Frontmatter(t *testing.T) {
	fm, _ := loadRalphexSkill(t)
	assert.Equal(t, "ralphex", fm.Name, "name must equal the directory name")
	assert.NotEmpty(t, fm.Description)
	assert.NotEmpty(t, fm.ArgumentHint)

	for _, phrase := range []string{"/ralphex", "what is ralphex", "run a plan with ralphex", "ralphex review", "ralphex modes"} {
		assert.Contains(t, fm.Description, phrase)
	}

	tools := strings.Split(fm.AllowedTools, ",")
	for i := range tools {
		tools[i] = strings.TrimSpace(tools[i])
	}
	for _, want := range []string{"Bash", "Read", "Grep", "Glob", "AskUserQuestion", "Skill"} {
		assert.Contains(t, tools, want)
	}
}

func TestRalphexSkill_ModeFlagsExistInLLMsTxt(t *testing.T) {
	_, body := loadRalphexSkill(t)
	quick := section(body, "Quick start: modes")
	require.NotEmpty(t, quick)

	flags := regexp.MustCompile(`--[a-z][a-z-]*`).FindAllString(quick, -1)
	require.NotEmpty(t, flags)

	llms := readRepoFile(t, "llms.txt")
	for _, flag := range flags {
		assert.Contains(t, llms, flag, "flag %s of the skill is not in llms.txt", flag)
	}
	for _, flag := range []string{"--review", "--plan", "--design", "--story", "--tasks-only", "--external-only", "--codex", "--worktree"} {
		assert.Contains(t, flags, flag)
	}
}

func TestRalphexSkill_InstallCheckIsFirstStep(t *testing.T) {
	_, body := loadRalphexSkill(t)

	install := strings.Index(body, "## Step 1: Install check")
	upgrade := strings.Index(body, "## Step 2: Upgrade check")
	config := strings.Index(body, "## Step 3: Configuration check")
	overview := strings.Index(body, "## What ralphex does")
	require.GreaterOrEqual(t, install, 0)
	assert.Less(t, install, upgrade, "install check comes before the upgrade check")
	assert.Less(t, upgrade, config, "upgrade check comes before the configuration check")
	assert.Less(t, config, overview, "all three checks come before the overview")

	step1 := section(body, "Step 1: Install check")
	for _, want := range []string{
		"ralphex.windows", "command -v ralphex.windows ralphex", "Get-Command ralphex.windows", "where.exe",
		"ralphex-setup", "Skill tool", "$ralphex-setup", "yes",
	} {
		assert.Contains(t, step1, want)
	}
	assert.Contains(t, body, "continue with the original request")
}

func TestRalphexSkill_SkipRule(t *testing.T) {
	_, body := loadRalphexSkill(t)
	step1 := section(body, "Step 1: Install check")

	assert.Contains(t, step1, "installed and configured")
	assert.Contains(t, step1, "do NOT call ralphex-setup and ask no setup question")
	assert.Contains(t, step1, "five cases")
	for _, want := range []string{
		"ralphex is not installed",
		"A tool that the request needs is missing",
		"asks to install, upgrade, configure or reconfigure",
		"upgrade check below finds a newer release and the user answers yes",
		"ralphex is not configured and the user answers yes to the configuration question",
	} {
		assert.Contains(t, step1, want)
	}
	assert.Contains(t, step1, `"Not configured" does not block the request`)
	assert.Contains(t, step1, "built-in defaults")
}

// hasActiveSetting reports whether config file content holds at least one active setting:
// a line that is not blank, not a comment (# or ;) and not an INI section header.
func hasActiveSetting(content string) bool {
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "[") {
			continue
		}
		return true
	}
	return false
}

func TestHasActiveSetting(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{"empty content", "", false},
		{"blank lines", "\n  \n\t\n", false},
		{"only hash comments", "# plan_model = opus\n# task_model = sonnet\n", false},
		{"only semicolon comments", "; plan_model = opus\n  ; task_model = sonnet\n", false},
		{"section header with only comments", "[ralphex]\n# plan_model = opus\n", false},
		{"section header alone", "[ralphex]\n", false},
		{"active setting", "plan_model = opus\n", true},
		{"active line after comments", "# comment\n; other\n\nplan_model = opus\n", true},
		{"indented active line", "# comment\n    plan_model = opus\n", true},
		{"active line inside a section", "[ralphex]\n# comment\nplan_model = opus\n", true},
		{"windows line endings", "# comment\r\nplan_model = opus\r\n", true},
		{"windows line endings with only comments", "# comment\r\n\r\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, hasActiveSetting(tc.content))
		})
	}

	t.Run("file written in its own temp folder", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config")
		require.NoError(t, os.WriteFile(path, []byte("# plan_model = opus\n"), 0o600))
		data, err := os.ReadFile(path) //nolint:gosec // path is inside the test temp dir
		require.NoError(t, err)
		assert.False(t, hasActiveSetting(string(data)))

		require.NoError(t, os.WriteFile(path, []byte("# plan_model = opus\nplan_model = sonnet\n"), 0o600))
		data, err = os.ReadFile(path) //nolint:gosec // path is inside the test temp dir
		require.NoError(t, err)
		assert.True(t, hasActiveSetting(string(data)))
	})
}

func TestRalphexSkill_ConfigurationCheck(t *testing.T) {
	fm, body := loadRalphexSkill(t)
	cfg := section(body, "Step 3: Configuration check")
	require.NotEmpty(t, cfg)

	for _, want := range []string{
		// the files that count
		"`.ralphex/config`",
		"`~/.config/ralphex/config`",
		"`RALPHEX_CONFIG_DIR`",
		// the definition of an active setting
		"An active setting is a line that is not empty and does not start with `#` or `;`",
		"`plan_model = opus`",
		"A file with only comments or blank lines does not count",
		"ralphex installs its config as a commented template",
		"A missing file does not count",
		// commands for each shell
		"grep -Evq",
		"Select-String -Path <file>",
		// the three rules
		"Configured, and the user does not ask to reconfigure: do NOT call ralphex-setup",
		"Configured, and the user asks to reconfigure: call ralphex-setup on its configure path",
		"Not configured: ask one question with AskUserQuestion",
		"configure now, or continue with the built-in defaults",
		"On yes: call ralphex-setup on its configure path",
		"Do not ask again in this conversation",
		"Ask the question at most once in a conversation",
		"`$ralphex-setup`",
		// the check never writes
		"It reads files only. It never writes them.",
	} {
		assert.Contains(t, cfg, want)
	}

	// the superseded sentence of change request c2 is gone from the whole skill
	assert.NotContains(t, body, "no need for setup")
	assert.NotContains(t, body, "Do not start setup for it")
	assert.NotContains(t, body, "nothing needs configuration")

	assert.Contains(t, fm.Description, "checks that ralphex is configured")
}

func TestRalphexSkill_UpgradeCheck(t *testing.T) {
	_, body := loadRalphexSkill(t)
	upgrade := section(body, "Step 2: Upgrade check")
	require.NotEmpty(t, upgrade)

	for _, want := range []string{
		"--version",
		"https://github.com/svtlv/ralphex/releases",
		"vX.Y.Z-windows.N",
		"as numbers",
		"`windows.10` is newer than `windows.9`",
		"at most once in a conversation",
		"5 seconds",
		"say nothing and continue",
		"development build",
		"without the `-windows.N` suffix",
		"Never upgrade without a yes",
		"Do not offer the upgrade while a ralphex run is active",
		"Do not ask again in this conversation",
		"pgrep -x ralphex.windows",
		"Get-Process ralphex.windows,ralphex",
	} {
		assert.Contains(t, upgrade, want)
	}
}

// loadSetupSkill reads plugin/skills/ralphex-setup/SKILL.md and returns its frontmatter and body.
func loadSetupSkill(t *testing.T) (skillFrontmatter, string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "plugin", "skills", "ralphex-setup", "SKILL.md"))
	require.NoError(t, err)
	fm, body, err := splitSkill(string(data))
	require.NoError(t, err)
	return fm, body
}

func TestSetupSkill_Frontmatter(t *testing.T) {
	fm, _ := loadSetupSkill(t)
	assert.Equal(t, "ralphex-setup", fm.Name, "name must equal the directory name")
	assert.NotEmpty(t, fm.Description)

	for _, phrase := range []string{"/ralphex-setup", "install ralphex", "upgrade ralphex", "configure ralphex for this repo"} {
		assert.Contains(t, fm.Description, phrase)
	}

	tools := strings.Split(fm.AllowedTools, ",")
	for i := range tools {
		tools[i] = strings.TrimSpace(tools[i])
	}
	for _, want := range []string{"Bash", "Read", "Write", "Edit", "Glob", "Grep", "AskUserQuestion"} {
		assert.Contains(t, tools, want)
	}
}

func TestSetupSkill_Sections(t *testing.T) {
	_, body := loadSetupSkill(t)
	for _, heading := range []string{
		"Step 1: First question",
		"Learn path",
		"Install and upgrade path",
		"Repository detection",
		"Configure path",
		"Docker and Bedrock",
	} {
		assert.NotEmpty(t, section(body, heading), "missing section %q", heading)
	}
	// the install, upgrade and configure paths are all present
	install := section(body, "Install and upgrade path")
	assert.Contains(t, install, "### Choose a method")
	assert.Contains(t, install, "### Upgrade path")
}

func TestSetupSkill_FirstQuestion(t *testing.T) {
	_, body := loadSetupSkill(t)
	first := section(body, "Step 1: First question")

	for _, want := range []string{
		"AskUserQuestion",
		"learn, install or upgrade, or configure this repository",
		"go straight to the install path",
		"tell it at the end that the setup is complete",
		"continues with the original request",
	} {
		assert.Contains(t, first, want)
	}
	assert.Contains(t, section(body, "Learn path"), "ralphex skill")
}

func TestSetupSkill_InstallMethodsExistInREADME(t *testing.T) {
	_, body := loadSetupSkill(t)
	install := section(body, "Install and upgrade path")
	readme := readRepoFile(t, "README.md")

	// every install method of the skill, with the token that the README carries for it
	methods := []string{
		"brew install --cask ralphex.windows",
		"scripts/install.sh",
		"scripts/install-windows.ps1",
		"go install github.com/svtlv/ralphex/cmd/ralphex.windows@windows",
		"sudo apt install",
		"sudo dnf install",
		"RALPHEX_VERSION",
		"RALPHEX_INSTALL_DIR",
	}
	for _, token := range methods {
		assert.Contains(t, install, token, "skill misses install token %q", token)
		assert.Contains(t, readme, token, "README misses install token %q", token)
	}
	assert.Contains(t, body, "scripts/ralphex-dk.sh")
	assert.Contains(t, readme, "scripts/ralphex-dk.sh")
	assert.Contains(t, section(body, "Docker and Bedrock"), "docs/bedrock-setup.md")
	assert.FileExists(t, filepath.Join(repoRoot(t), "docs", "bedrock-setup.md"))
	assert.FileExists(t, filepath.Join(repoRoot(t), "scripts", "ralphex-dk.sh"))
	assert.FileExists(t, filepath.Join(repoRoot(t), "scripts", "install.sh"))
	assert.FileExists(t, filepath.Join(repoRoot(t), "scripts", "install-windows.ps1"))

	// the skill explains why it checks both program names and names the detection forms
	for _, want := range []string{
		"installs the binary as `ralphex`",
		"`ralphex.windows`",
		"command -v ralphex.windows ralphex",
		"Get-Command ralphex.windows",
		"where.exe",
		"--version",
		"command -v claude codex fzf",
	} {
		assert.Contains(t, install, want)
	}
	assert.Contains(t, install, "Run no install command without a yes")
}

func TestSetupSkill_UpgradePath(t *testing.T) {
	_, body := loadSetupSkill(t)
	upgrade := section(body, "Install and upgrade path")
	_, upgrade, ok := strings.Cut(upgrade, "### Upgrade path")
	require.True(t, ok)

	for _, want := range []string{
		"https://github.com/svtlv/ralphex/releases",
		"vX.Y.Z-windows.N",
		"Never use upstream tags without the `-windows.N` suffix",
		"as numbers",
		"`windows.10` is newer than `windows.9`",
		"cannot be compared",
		"development build",
		"Do not claim that ralphex is current or outdated",
		"Ask for a yes before you run the command",
		"Do not upgrade while a ralphex run is active",
		"tell the ralphex skill that the upgrade is complete",
	} {
		assert.Contains(t, upgrade, want)
	}
}

func TestSetupSkill_RepositoryDetection(t *testing.T) {
	_, body := loadSetupSkill(t)
	detect := section(body, "Repository detection")

	for _, want := range []string{
		"git rev-parse --show-toplevel",
		"git branch --show-current",
		"git symbolic-ref refs/remotes/origin/HEAD",
		"`main`",
		"`master`",
		"`.ralphex/config`",
		"`~/.config/ralphex/config`",
		"`RALPHEX_CONFIG_DIR`",
		"at least one active setting",
		"A commented template does not count",
		"`docs/plans/`",
		"test command",
		"lint command",
		"Write nothing in this step",
	} {
		assert.Contains(t, detect, want)
	}
}

func TestSetupSkill_ConfigurePath(t *testing.T) {
	_, body := loadSetupSkill(t)
	cfg := section(body, "Configure path")
	require.NotEmpty(t, cfg)

	// the first step shows the current settings and asks keep it or change it
	stepA, _, ok := strings.Cut(cfg, "### Step B")
	require.True(t, ok)
	for _, want := range []string{
		"Show the current active settings first",
		"the active lines of each file, with the file path",
		"keep it, or change it",
		"On keep it: change no file",
		"On change it",
		"skip this question and go straight to Step B",
	} {
		assert.Contains(t, stepA, want)
	}

	for _, want := range []string{
		"`<program> --init`",
		"Uncomment only the chosen lines",
		"Show the diff before you write",
		"Never overwrite a customized file without asking",
		"Never put a secret",
		"Do not invent options",
	} {
		assert.Contains(t, cfg, want)
	}

	// a commented-only file is no configuration (also in the detection step)
	assert.Contains(t, section(body, "Repository detection"), "A commented template does not count")
	assert.False(t, hasActiveSetting("# plan_model = opus\n"))
}

func TestSetupSkill_ConfigOptionsExist(t *testing.T) {
	_, body := loadSetupSkill(t)
	cfg := section(body, "Configure path")
	defaults := readRepoFile(t, "pkg/config/defaults/config")

	options := regexp.MustCompile("`([a-z]+(?:_[a-z]+)+)`").FindAllStringSubmatch(cfg, -1)
	require.NotEmpty(t, options)
	seen := map[string]bool{}
	for _, m := range options {
		seen[m[1]] = true
		assert.Contains(t, defaults, m[1], "option %s of the skill is not in pkg/config/defaults/config", m[1])
	}
	for _, want := range []string{
		"plan_model", "task_model", "review_model", "external_review_tool", "use_worktree",
		"finalize_enabled", "notify_channels", "wait_on_limit", "session_timeout", "idle_timeout", "default_branch",
	} {
		assert.True(t, seen[want], "skill does not name option %s", want)
	}
}

func TestSetupSkill_Safety(t *testing.T) {
	_, body := loadSetupSkill(t)
	assert.Contains(t, body, "never writes to `~/.codex`")
	assert.Contains(t, body, "asks before every command that changes something")
	assert.Contains(t, body, "never puts a secret in the repository")
}

// secretPatterns match literals that must never appear in a skill file.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`API_KEY=`),
	regexp.MustCompile(`TOKEN=`),
	regexp.MustCompile(`sk-[A-Za-z0-9_-]{10,}`),
	regexp.MustCompile(`ghp_`),
}

func findSecret(content string) string {
	for _, re := range secretPatterns {
		if m := re.FindString(content); m != "" {
			return m
		}
	}
	return ""
}

func TestSkillFiles_NoSecrets(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot(t), "plugin", "skills", "*", "SKILL.md"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, f := range files {
		data, readErr := os.ReadFile(f) //nolint:gosec // globbed repository path
		require.NoError(t, readErr)
		assert.Empty(t, findSecret(string(data)), f)
	}

	t.Run("detector finds a planted secret", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "SKILL.md")
		require.NoError(t, os.WriteFile(path, []byte("export ANTHROPIC_API_KEY=abc\n"), 0o600))
		data, readErr := os.ReadFile(path) //nolint:gosec // path is inside the test temp dir
		require.NoError(t, readErr)
		assert.NotEmpty(t, findSecret(string(data)))
		assert.NotEmpty(t, findSecret("key sk-abcdefghijkl1234"))
		assert.NotEmpty(t, findSecret("ghp_abc"))
		assert.Empty(t, findSecret("the sk- prefix and an API key"))
	})
}

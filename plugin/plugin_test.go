package plugin_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

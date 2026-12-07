package design

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testStore returns a store in a temporary folder with a fixed date, and the folder.
func testStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "docs", "designs")
	s := NewStore(dir)
	s.now = func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) }
	return s, dir
}

// writeFile creates a file with its folder.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// readFile returns the content of a file.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test file
	require.NoError(t, err)
	return string(data)
}

// fileNames returns the names of the files in a folder, without the sub folders.
func fileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestSlug(t *testing.T) {
	long := strings.Repeat("a", 59)
	tests := []struct{ name, title, want string }{
		{name: "words", title: "Native design step", want: "native-design-step"},
		{name: "digits", title: "HTTP 2 support", want: "http-2-support"},
		{name: "path characters", title: `../../etc/passwd \ C:`, want: "etc-passwd-c"},
		{name: "repeated separators", title: "a -- b __ c...d", want: "a-b-c-d"},
		{name: "outer separators", title: " (draft) ", want: "draft"},
		{name: "non-ascii letters", title: "Café menu", want: "caf-menu"},
		{name: "only non-ascii", title: "Дизайн 設計", want: "design"},
		{name: "empty", title: "", want: "design"},
		{name: "only marks", title: "—?!", want: "design"},
		{name: "long title", title: strings.Repeat("a", 80), want: strings.Repeat("a", 60)},
		{name: "cut at a separator", title: long + " bcd", want: long},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := slug(tt.title)
			assert.Equal(t, tt.want, got)
			assert.LessOrEqual(t, len(got), slugLimit)
		})
	}
}

func TestStoreWrite(t *testing.T) {
	s, dir := testStore(t)

	path, err := s.Write("# My Epic\n\ntext")

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "20261207-my-epic.md"), path)
	assert.Equal(t, "# My Epic\n\ntext\n", readFile(t, path))
}

func TestStoreWriteOneFinalNewline(t *testing.T) {
	tests := []struct{ name, draft string }{
		{name: "none", draft: "# E"},
		{name: "one", draft: "# E\n"},
		{name: "more", draft: "# E\n\r\n\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t)
			path, err := s.Write(tt.draft)
			require.NoError(t, err)
			assert.Equal(t, "# E\n", readFile(t, path))
		})
	}
}

func TestStoreWriteTitleWithPathCharacters(t *testing.T) {
	s, dir := testStore(t)

	path, err := s.Write("# ../../outside")

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "20261207-outside.md"), path)
}

func TestStoreWriteCollisions(t *testing.T) {
	tests := []struct {
		name     string
		existing []string // files below the design folder
		want     string
	}{
		{name: "other slug", existing: []string{"20261207-other.md", "20261207-epic-two.md"},
			want: "20261207-epic.md"},
		{name: "same slug in the folder", existing: []string{"20261101-epic.md"}, want: "20261207-epic-2.md"},
		{name: "same slug in completed", existing: []string{"completed/20261101-epic.md"},
			want: "20261207-epic-2.md"},
		{name: "numbers in both folders", existing: []string{"20261101-epic.md", "completed/20261102-epic-2.md"},
			want: "20261207-epic-3.md"},
		{name: "first free number", existing: []string{"20261101-epic.md", "20261101-epic-3.md"},
			want: "20261207-epic-2.md"},
		{name: "no date prefix", existing: []string{"epic.md"}, want: "20261207-epic-2.md"},
		{name: "date prefix with dashes", existing: []string{"2026-11-01-epic.md"}, want: "20261207-epic-2.md"},
		{name: "upper case name", existing: []string{"20261101-Epic.MD"}, want: "20261207-epic-2.md"},
		{name: "no markdown file", existing: []string{"20261101-epic.txt"}, want: "20261207-epic.md"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, dir := testStore(t)
			for _, name := range tt.existing {
				writeFile(t, filepath.Join(dir, filepath.FromSlash(name)), "# Epic\nold\n")
			}

			path, err := s.Write("# Epic\nnew")

			require.NoError(t, err)
			assert.Equal(t, filepath.Join(dir, tt.want), path)
			assert.Equal(t, "# Epic\nnew\n", readFile(t, path))
			for _, name := range tt.existing {
				assert.Equal(t, "# Epic\nold\n", readFile(t, filepath.Join(dir, filepath.FromSlash(name))))
			}
		})
	}
}

func TestStoreWriteIdenticalContent(t *testing.T) {
	const content = "# Epic\nsame\n"
	tests := []struct {
		name     string
		existing map[string]string // files below the design folder
		want     string
		count    int // number of files in the design folder after the write
	}{
		{name: "same slug", existing: map[string]string{"20261101-epic.md": content},
			want: "20261101-epic.md", count: 1},
		{name: "numbered file", existing: map[string]string{
			"20261101-epic.md": "# Epic\nother\n", "20261101-epic-2.md": content,
		}, want: "20261101-epic-2.md", count: 2},
		{name: "other slug is a new epic", existing: map[string]string{"20261101-copy.md": content},
			want: "20261207-epic.md", count: 2},
		{name: "longer slug is a new epic", existing: map[string]string{"20261101-epic-copy.md": content},
			want: "20261207-epic.md", count: 2},
		{name: "completed epic is a new epic", existing: map[string]string{"completed/20261101-epic.md": content},
			want: "20261207-epic-2.md", count: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, dir := testStore(t)
			for name, data := range tt.existing {
				writeFile(t, filepath.Join(dir, filepath.FromSlash(name)), data)
			}

			path, err := s.Write("# Epic\nsame")

			require.NoError(t, err)
			assert.Equal(t, filepath.Join(dir, tt.want), path)
			assert.Len(t, fileNames(t, dir), tt.count)
		})
	}
}

func TestStoreWriteTwice(t *testing.T) {
	s, dir := testStore(t)
	first, err := s.Write("# Epic")
	require.NoError(t, err)

	second, err := s.Write("# Epic")

	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Len(t, fileNames(t, dir), 1)
}

func TestStoreWriteNeverReplaces(t *testing.T) {
	s, dir := testStore(t)
	taken := filepath.Join(dir, "20261207-epic.md")
	date := s.now()
	s.now = func() time.Time { // another writer takes the name after the folder was listed
		writeFile(t, taken, "other")
		return date
	}

	path, err := s.Write("# Epic")

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "20261207-epic-2.md"), path)
	assert.Equal(t, "other", readFile(t, taken))
}

func TestStoreWriteRemovesPartialFile(t *testing.T) {
	s, dir := testStore(t)
	failure := errors.New("disk full")
	s.write = func(f *os.File, content []byte) error {
		require.NoError(t, writeAndClose(f, content[:2]))
		return failure
	}

	path, err := s.Write("# Epic")

	require.ErrorIs(t, err, failure)
	assert.Empty(t, path)
	assert.Empty(t, fileNames(t, dir))
}

func TestStoreWriteErrors(t *testing.T) {
	tests := []struct {
		name  string
		block string // path below the temporary folder that is a file in place of a folder
		want  string
	}{
		{name: "design folder is a file", block: "docs/designs", want: "create design folder"},
		{name: "completed folder is a file", block: "docs/designs/completed", want: "list epics"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, dir := testStore(t)
			root := filepath.Dir(filepath.Dir(dir))
			writeFile(t, filepath.Join(root, filepath.FromSlash(tt.block)), "")

			_, err := s.Write("# Epic")

			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestWriteAndCloseError(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "f"))
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.ErrorIs(t, writeAndClose(f, []byte("x")), os.ErrClosed)
}

func TestStoreFind(t *testing.T) {
	s, dir := testStore(t)
	writeFile(t, filepath.Join(dir, "20261207-epic.md"), "# Epic\n")
	writeFile(t, filepath.Join(dir, "completed", "20261101-old.md"), "# Old\n")
	writeFile(t, filepath.Join(filepath.Dir(dir), "outside.md"), "# Outside\n")

	tests := []struct {
		name, file, want string
	}{
		{name: "file of the folder", file: "20261207-epic.md", want: filepath.Join(dir, "20261207-epic.md")},
		{name: "missing file", file: "20261207-other.md"},
		{name: "empty name", file: ""},
		{name: "folder itself", file: "."},
		{name: "parent folder", file: ".."},
		{name: "sub folder", file: "completed"},
		{name: "path into a sub folder", file: "completed/20261101-old.md"},
		{name: "path out of the folder", file: "../outside.md"},
		{name: "backslash path", file: `..\outside.md`},
		{name: "absolute path", file: filepath.Join(dir, "20261207-epic.md")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, s.Find(tt.file))
		})
	}
}

func TestStoreFindRefusesSymlink(t *testing.T) {
	s, dir := testStore(t)
	target := filepath.Join(t.TempDir(), "target.md")
	writeFile(t, target, "# Epic\n")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	if err := os.Symlink(target, filepath.Join(dir, "20261207-link.md")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}

	assert.Empty(t, s.Find("20261207-link.md"))
}

package design

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	completedDir = "completed" // folder of the finished epics, below the folder of the epics
	slugLimit    = 60          // most characters of a slug
	slugFallback = "design"    // slug of a title without a usable character
)

var (
	slugSeparatorPattern = regexp.MustCompile(`[^a-z0-9]+`)
	datePrefixPattern    = regexp.MustCompile(`^(?:\d{8}|\d{4}-\d{2}-\d{2})-`)
	slugNumberPattern    = regexp.MustCompile(`^-\d+$`)
)

// Store writes and finds the epics of one folder.
type Store struct {
	dir   string
	now   func() time.Time                       // date of a new file name
	write func(f *os.File, content []byte) error // writes and closes a new file
}

// NewStore returns a store for the epics in dir.
func NewStore(dir string) *Store {
	return &Store{dir: dir, now: time.Now, write: writeAndClose}
}

// Write puts an accepted draft, with one final newline, in a new file "<YYYYMMDD>-<slug>.md" and
// returns its path. the slug comes from the title of the draft. a number is added when an epic with
// the slug exists, also a completed one. Write never replaces a file. when an epic of the slug in the
// folder already holds the same text, Write returns that file, so a run that stopped after the write
// makes no second epic.
func (s *Store) Write(draft string) (string, error) {
	content := []byte(strings.TrimRight(draft, "\r\n") + "\n")
	want := slug(Parse(content).Title)

	if err := os.MkdirAll(s.dir, 0o750); err != nil {
		return "", fmt.Errorf("create design folder: %w", err)
	}
	current, err := epicFiles(s.dir)
	if err != nil {
		return "", err
	}
	finished, err := epicFiles(filepath.Join(s.dir, completedDir))
	if err != nil {
		return "", err
	}

	for _, f := range current {
		if sameSlug(f.slug, want) && s.holds(f.name, content) {
			return filepath.Join(s.dir, f.name), nil
		}
	}

	taken := map[string]bool{}
	for _, f := range slices.Concat(current, finished) {
		taken[f.slug] = true
	}
	prefix := s.now().Format("20060102") + "-"
	for number := 1; ; number++ {
		candidate := want
		if number > 1 {
			candidate += "-" + strconv.Itoa(number)
		}
		if taken[candidate] {
			continue
		}
		path := filepath.Join(s.dir, prefix+candidate+".md")
		err := s.create(path, content)
		if errors.Is(err, fs.ErrExist) {
			continue // the file appeared after the folder was listed
		}
		if err != nil {
			return "", err
		}
		return path, nil
	}
}

// Find returns the path of the regular file with this base name in the folder of the epics, or an
// empty string when there is none. a name with a folder part finds nothing.
func (s *Store) Find(name string) string {
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return ""
	}
	path := filepath.Join(s.dir, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return path
}

// holds reports whether the epic file with this name has exactly content.
func (s *Store) holds(name string, content []byte) bool {
	path := s.Find(name)
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path) //nolint:gosec // a file of the design folder
	return err == nil && bytes.Equal(data, content)
}

// create writes content to a new file at path. it fails with fs.ErrExist when the path is in use,
// and it removes a file that it could not write completely.
func (s *Store) create(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // a document of the repository
	if err != nil {
		return fmt.Errorf("create epic: %w", err)
	}
	if err := s.write(f, content); err != nil {
		return fmt.Errorf("write epic: %w", errors.Join(err, os.Remove(path)))
	}
	return nil
}

// writeAndClose writes content to f and closes it. the close error counts, because it can report a
// failed write.
func writeAndClose(f *os.File, content []byte) error {
	_, err := f.Write(content)
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("write and close: %w", err)
	}
	return nil
}

// epicFile is one markdown file of a folder of epics.
type epicFile struct {
	name string // base name
	slug string // name without the date prefix and the extension, in lower case
}

// epicFiles returns the markdown files of dir, sorted by name. a folder that does not exist has none.
func epicFiles(dir string) ([]epicFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list epics: %w", err)
	}
	files := make([]epicFile, 0, len(entries))
	for _, e := range entries {
		stem, ok := strings.CutSuffix(lower(e.Name()), ".md")
		if !ok {
			continue
		}
		files = append(files, epicFile{name: e.Name(), slug: datePrefixPattern.ReplaceAllString(stem, "")})
	}
	return files, nil
}

// slug returns the file name part of an epic title. it has only a-z, 0-9 and single "-" marks, so a
// title cannot select a path outside the folder of the epics.
func slug(title string) string {
	s := strings.Trim(slugSeparatorPattern.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > slugLimit {
		s = strings.TrimRight(s[:slugLimit], "-")
	}
	if s == "" {
		return slugFallback
	}
	return s
}

// sameSlug reports whether got is the slug want, with or without an added number.
func sameSlug(got, want string) bool {
	rest, ok := strings.CutPrefix(got, want)
	return ok && (rest == "" || slugNumberPattern.MatchString(rest))
}

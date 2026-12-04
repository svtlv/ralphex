// Package session stores the record of the active executor session beside the progress file,
// so that a later run can find the session that an earlier run did not finish.
package session

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/svtlv/ralphex/pkg/execx"
	"github.com/svtlv/ralphex/pkg/status"
)

// Version is the format version of the session record.
const Version = 1

// ErrDiscarded reports that Read found an unusable record file and deleted it.
var ErrDiscarded = errors.New("unusable session record discarded")

// sessionIDRegex matches the UUID form of a session id. nothing may precede or follow it,
// so an id read from a file can never act as a CLI flag.
var sessionIDRegex = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// removeFile and renameFile are replaceable in tests to exercise delete and publish failures.
var (
	removeFile = os.Remove
	renameFile = os.Rename
)

// Record describes one executor session.
type Record struct {
	Version   int          `json:"version"`
	Phase     status.Phase `json:"phase"`
	Step      string       `json:"step"`
	Executor  string       `json:"executor"`
	Command   string       `json:"command"`
	SessionID string       `json:"session_id"`
	Started   time.Time    `json:"started"`
	PlanFile  string       `json:"plan_file"`
	PlanHash  string       `json:"plan_hash"`
	Branch    string       `json:"branch"`
	Head      string       `json:"head"`
	TimedOut  bool         `json:"timed_out"`
}

// State describes the step that a run is about to start, to match against a stored record.
type State struct {
	Phase    status.Phase
	Step     string
	Executor string
	Command  string // command identity, see CommandName
	PlanHash string
	Branch   string
	Head     string
}

// Mismatch returns "" when the session of the record can be resumed in state s, otherwise
// the first reason why it cannot. a reason never contains a value or an id. an empty plan hash
// or branch on both sides matches; an empty HEAD on either side does not, because a commit
// cannot be ruled out. plan file, start time and timeout flag are not matched.
func (r Record) Mismatch(s State) string {
	switch {
	case r.Version != Version:
		return "unknown version"
	case !sessionIDRegex.MatchString(r.SessionID):
		return "malformed session id"
	case r.Phase != s.Phase:
		return "phase changed"
	case r.Step != s.Step:
		return "step changed"
	case r.Executor != s.Executor:
		return "executor changed"
	case r.Command != s.Command:
		return "command changed"
	case r.PlanHash != s.PlanHash:
		return "plan changed"
	case r.Branch != s.Branch:
		return "branch changed"
	case r.Head == "" || s.Head == "":
		return "HEAD unknown"
	case r.Head != s.Head:
		return "HEAD changed"
	}
	return ""
}

// CommandName returns the command identity that a record stores: the base name of the
// configured command, or executorName when no command is configured.
func CommandName(command, executorName string) string {
	if command == "" {
		return executorName
	}
	return execx.BaseName(command)
}

// Path returns the record path that belongs to a progress file, in the same directory:
// progress-<stem>.txt gives session-<stem>.json and progress.txt gives session.json.
// the name has no "progress-" prefix, so the web dashboard does not list it.
func Path(progressPath string) string {
	name := strings.TrimSuffix(filepath.Base(progressPath), ".txt")
	return filepath.Join(filepath.Dir(progressPath), "session"+strings.TrimPrefix(name, "progress")+".json")
}

// Store reads and writes the session record of one progress file.
// it does no locking of its own: the caller must hold the progress file lock.
type Store struct {
	path string
}

// NewStore returns the store for the record that belongs to progressPath.
func NewStore(progressPath string) *Store {
	return &Store{path: Path(progressPath)}
}

// Path returns the path of the record file.
func (s *Store) Path() string {
	return s.path
}

// Write replaces the record file with rec and sets the record version. the file has mode 0600
// and is replaced through a temp file and a rename, so a reader never sees a partial record.
// a temp file that a forced stop left behind is replaced.
func (s *Store) Write(rec Record) (err error) {
	if !sessionIDRegex.MatchString(rec.SessionID) {
		return errors.New("write session record: malformed session id")
	}
	rec.Version = Version
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode session record: %w", err)
	}

	// a leftover is removed first, so the new file never takes over its mode or follows a link
	if rmErr := s.removeTemp(); rmErr != nil {
		return rmErr
	}
	tmp, err := os.OpenFile(s.tempPath(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create session record temp file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		return fmt.Errorf("write session record: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("sync session record: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close session record: %w", err)
	}
	if err = renameFile(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("publish session record: %w", err)
	}
	return nil
}

// Read returns the stored record. ok is false with a nil error when there is no record file.
// a file with unusable content (corrupt, unknown version, malformed id) is deleted and the
// error wraps ErrDiscarded; if that delete fails, the error wraps the delete error instead.
// any other read error keeps the file.
func (s *Store) Read() (rec Record, ok bool, err error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("read session record: %w", err)
	}
	rec, err = decode(data)
	if err != nil {
		return Record{}, false, s.discard(err)
	}
	return rec, true, nil
}

// Clear deletes the record file and a temp file that a forced stop left behind.
// a missing file is not an error.
func (s *Store) Clear() error {
	var recordErr error
	if err := removeFile(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		recordErr = fmt.Errorf("delete session record: %w", err)
	}
	return errors.Join(recordErr, s.removeTemp())
}

// tempPath returns the temp file that Write publishes through. the name is fixed for each record,
// so Write and Clear find a copy that a forced stop left behind. it holds a hash instead of the
// record name, because a long record name plus a suffix can exceed the file name limit.
func (s *Store) tempPath() string {
	sum := sha256.Sum256([]byte(filepath.Base(s.path)))
	return filepath.Join(filepath.Dir(s.path), fmt.Sprintf("session-%x.tmp", sum[:8]))
}

// removeTemp deletes the temp file of the record. a missing file is not an error.
func (s *Store) removeTemp() error {
	if err := os.Remove(s.tempPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete session record temp file: %w", err)
	}
	return nil
}

// discard deletes an unusable record file and returns the error that Read reports for it.
// ErrDiscarded means that the file is gone, so a failed delete does not wrap it.
func (s *Store) discard(cause error) error {
	if err := s.Clear(); err != nil {
		return fmt.Errorf("discard unusable session record: %w (record: %w)", err, cause)
	}
	return fmt.Errorf("%w: %w", ErrDiscarded, cause)
}

// decode parses and validates the content of a record file. its errors never contain the session id.
func decode(data []byte) (Record, error) {
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		// the json error is dropped on purpose: it can quote a field value, for example an invalid start time
		return Record{}, errors.New("decode session record: invalid content")
	}
	if rec.Version != Version {
		return Record{}, fmt.Errorf("unknown session record version %d", rec.Version)
	}
	if !sessionIDRegex.MatchString(rec.SessionID) {
		return Record{}, errors.New("malformed session id")
	}
	return rec, nil
}

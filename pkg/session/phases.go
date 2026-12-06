package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// PhasesVersion is the format version of the phases file.
const PhasesVersion = 1

// Phases lists the phases that a run finished, in run order. a later run of the same plan, mode,
// branch and executor uses it to skip them. the entries are a contiguous prefix of the run order.
type Phases struct {
	Version  int          `json:"version"`
	Mode     string       `json:"mode"`
	Executor string       `json:"executor"`  // kind of the task and internal review executors (claude or codex)
	PlanFile string       `json:"plan_file"` // for diagnosis only, each entry carries the plan path that is matched
	Entries  []PhaseEntry `json:"entries"`
}

// PhaseEntry describes one finished phase.
type PhaseEntry struct {
	Name         string    `json:"name"`
	PlanFile     string    `json:"plan_file"`
	PlanHash     string    `json:"plan_hash"`
	Branch       string    `json:"branch"`
	Head         string    `json:"head"`
	BaseRef      string    `json:"base_ref"`
	BaseCommit   string    `json:"base_commit"`
	Finished     time.Time `json:"finished"`
	HadFindings  bool      `json:"had_findings"`
	ExternalTool string    `json:"external_tool"`
}

// PhaseState describes the run that wants to skip a phase, to match against a stored entry.
// HEAD is not part of it: the caller decides whether the recorded HEAD is still an ancestor of the current one.
type PhaseState struct {
	PlanFile     string // plan path the run resolved, "" for a planless run
	PlanHash     string // "" for a planless run
	Branch       string
	BaseRef      string // review base of the diff, "" for an entry that has none
	BaseCommit   string // merge base of BaseRef and HEAD, "" when unknown
	ExternalTool string // effective external review tool, "" for any other phase
}

// Mismatch returns "" when the entries of p can be used by a run with the given mode and executor
// kind, otherwise the first reason why not. a reason never contains a value.
func (p Phases) Mismatch(mode, executor string) string {
	switch {
	case p.Version != PhasesVersion:
		return "unknown version"
	case p.Mode != mode:
		return "mode changed"
	case p.Executor != executor:
		return "executor changed"
	}
	return ""
}

// Mismatch returns "" when the phase of the entry can be skipped in state s, otherwise the first
// reason why not. a reason never contains a value. text fields are compared byte for byte.
// an empty plan path and hash on both sides match (a planless run), and so do two empty branch names
// and two empty base refs. a set plan path with an empty hash does not match, because an unreadable plan
// cannot be ruled out, and neither does an empty base commit under a base ref, because a moved ref
// cannot be ruled out. HEAD is not compared, see PhaseState.
func (e PhaseEntry) Mismatch(s PhaseState) string {
	switch {
	case e.PlanFile != s.PlanFile:
		return "plan path changed"
	case e.PlanHash != s.PlanHash:
		return "plan changed"
	case s.PlanFile != "" && s.PlanHash == "":
		return "plan unknown"
	case e.Branch != s.Branch:
		return "branch changed"
	case e.BaseRef != s.BaseRef:
		return "base ref changed"
	case e.BaseCommit != s.BaseCommit:
		return "base commit changed"
	case s.BaseRef != "" && s.BaseCommit == "":
		return "base commit unknown"
	case e.ExternalTool != s.ExternalTool:
		return "external tool changed"
	}
	return ""
}

// PhasesPath returns the phases file path that belongs to a progress file, in the same directory:
// progress-<stem>.txt gives phases-<stem>.json and progress.txt gives phases.json.
// the name has no "progress-" prefix, so the web dashboard does not list it.
func PhasesPath(progressPath string) string {
	return siblingPath(progressPath, "phases")
}

// PhasesStore reads and writes the phases file of one progress file.
// it does no locking of its own: the caller must hold the progress file lock.
type PhasesStore struct {
	path string
}

// NewPhasesStore returns the store for the phases file that belongs to progressPath.
func NewPhasesStore(progressPath string) *PhasesStore {
	return &PhasesStore{path: PhasesPath(progressPath)}
}

// Path returns the path of the phases file.
func (s *PhasesStore) Path() string {
	return s.path
}

// Write replaces the phases file with p and sets the version. the file has mode 0600 and is replaced
// through a temp file and a rename, so a reader never sees a partial file. a temp file that a forced
// stop left behind is replaced. Write refuses an entry with an empty or repeated name or an empty HEAD,
// and any text that is not valid UTF-8: such a name cannot round-trip through the file, so it is never
// recorded and never skips. a refusal keeps the old file.
func (s *PhasesStore) Write(p Phases) (err error) {
	if vErr := p.validate(); vErr != nil {
		return vErr
	}
	p.Version = PhasesVersion
	if p.Entries == nil {
		p.Entries = []PhaseEntry{}
	}
	data, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode phases record: %w", err)
	}

	// a leftover is removed first, so the new file never takes over its mode or follows a link
	if rmErr := s.removeTemp(); rmErr != nil {
		return rmErr
	}
	tmp, err := os.OpenFile(s.tempPath(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create phases record temp file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		return fmt.Errorf("write phases record: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("sync phases record: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close phases record: %w", err)
	}
	if err = renameFile(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("publish phases record: %w", err)
	}
	return nil
}

// Read returns the stored phases. ok is false with a nil error when there is no file.
// a file with unusable content (corrupt, unknown version, unknown key, empty or repeated name, empty HEAD)
// is deleted, with its temp copy, and the error wraps ErrDiscarded; if one of these deletes fails, the
// error wraps the delete error instead. any other read error keeps the file.
func (s *PhasesStore) Read() (p Phases, ok bool, err error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return Phases{}, false, nil
	}
	if err != nil {
		return Phases{}, false, fmt.Errorf("read phases record: %w", err)
	}
	p, err = decodePhases(data)
	if err != nil {
		return Phases{}, false, s.discard(err)
	}
	return p, true, nil
}

// Clear deletes the phases file and a temp file that a forced stop left behind.
// a missing file is not an error.
func (s *PhasesStore) Clear() error {
	var recordErr error
	if err := removeFile(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		recordErr = fmt.Errorf("delete phases record: %w", err)
	}
	return errors.Join(recordErr, s.removeTemp())
}

// tempPath returns the temp file that Write publishes through. the name is fixed for each file,
// so Write and Clear find a copy that a forced stop left behind.
func (s *PhasesStore) tempPath() string {
	return strings.TrimSuffix(s.path, ".json") + ".tmp"
}

// removeTemp deletes the temp file. a missing file is not an error.
func (s *PhasesStore) removeTemp() error {
	if err := os.Remove(s.tempPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete phases record temp file: %w", err)
	}
	return nil
}

// discard deletes an unusable phases file and returns the error that Read reports for it.
// ErrDiscarded means that the file and its temp copy are gone, so a failed delete of
// either one does not wrap it.
func (s *PhasesStore) discard(cause error) error {
	if err := s.Clear(); err != nil {
		return fmt.Errorf("discard unusable phases record: %w (record: %w)", err, cause)
	}
	return fmt.Errorf("%w: %w", ErrDiscarded, cause)
}

// siblingPath returns the file beside a progress file whose name starts with prefix instead of "progress":
// progress-<stem>.txt gives <prefix>-<stem>.json and progress.txt gives <prefix>.json.
func siblingPath(progressPath, prefix string) string {
	name := strings.TrimSuffix(filepath.Base(progressPath), ".txt")
	return filepath.Join(filepath.Dir(progressPath), prefix+strings.TrimPrefix(name, "progress")+".json")
}

// validate checks the rules that Write enforces. its errors name a field, never a value.
func (p Phases) validate() error {
	for name, v := range map[string]string{"mode": p.Mode, "executor": p.Executor, "plan file": p.PlanFile} {
		if !utf8.ValidString(v) {
			return fmt.Errorf("write phases record: invalid UTF-8 in %s", name)
		}
	}
	seen := make(map[string]struct{}, len(p.Entries))
	for _, e := range p.Entries {
		if e.Name == "" {
			return errors.New("write phases record: empty entry name")
		}
		if _, dup := seen[e.Name]; dup {
			return errors.New("write phases record: repeated entry name")
		}
		seen[e.Name] = struct{}{}
		if e.Head == "" {
			return errors.New("write phases record: empty HEAD")
		}
		fields := map[string]string{
			"name": e.Name, "plan file": e.PlanFile, "plan hash": e.PlanHash, "branch": e.Branch, "head": e.Head,
			"base ref": e.BaseRef, "base commit": e.BaseCommit, "external tool": e.ExternalTool,
		}
		for name, v := range fields {
			if !utf8.ValidString(v) {
				return fmt.Errorf("write phases record: invalid UTF-8 in entry %s", name)
			}
		}
	}
	return nil
}

// decodePhases parses and validates the content of a phases file. its errors never contain a file value.
func decodePhases(data []byte) (Phases, error) {
	errInvalid := errors.New("decode phases record: invalid content")
	// Write never emits a byte outside UTF-8, a surrogate escape or the six-character escape \ufffd (a valid U+FFFD
	// is written as UTF-8), so one in the file means corruption. json.Unmarshal would turn each of
	// them into U+FFFD, and the changed name could match another branch.
	if !utf8.Valid(data) || hasSurrogateEscape(data) ||
		hasEscape(data, func(v uint64) bool { return v == utf8.RuneError }) {
		return Phases{}, errInvalid
	}
	var p Phases
	// the json error is dropped on purpose: it can quote a field value
	if err := json.Unmarshal(data, &p); err != nil {
		return Phases{}, errInvalid
	}
	if p.Version != PhasesVersion {
		return Phases{}, fmt.Errorf("unknown phases record version %d", p.Version)
	}
	// a repeated key (also in another case) is corruption: Write never emits one, and the decoder
	// would keep the last value of it.
	if hasNestedDuplicateKey(data) {
		return Phases{}, errInvalid
	}
	// an unknown key is corruption too. a later version may add keys, but it has a different
	// version number, which the check above reports first.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&Phases{}); err != nil {
		return Phases{}, errInvalid
	}
	seen := make(map[string]struct{}, len(p.Entries))
	for _, e := range p.Entries {
		if e.Name == "" || e.Head == "" {
			return Phases{}, errInvalid
		}
		if _, dup := seen[e.Name]; dup {
			return Phases{}, errInvalid
		}
		seen[e.Name] = struct{}{}
	}
	return p, nil
}

// hasNestedDuplicateKey reports whether any object in data, at any depth, repeats a key, compared
// without case like encoding/json does. a syntax error reports true.
func hasNestedDuplicateKey(data []byte) bool {
	return valueHasDuplicateKey(json.NewDecoder(bytes.NewReader(data)))
}

// valueHasDuplicateKey reads one JSON value from dec and reports whether an object in it repeats a key.
func valueHasDuplicateKey(dec *json.Decoder) bool {
	tok, err := dec.Token()
	if err != nil {
		return true
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return false
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyTok, tokErr := dec.Token()
			key, isString := keyTok.(string)
			if tokErr != nil || !isString {
				return true
			}
			folded := foldKey(key)
			if _, dup := seen[folded]; dup {
				return true
			}
			seen[folded] = struct{}{}
			if valueHasDuplicateKey(dec) {
				return true
			}
		}
	case '[':
		for dec.More() {
			if valueHasDuplicateKey(dec) {
				return true
			}
		}
	}
	_, err = dec.Token() // the closing delimiter
	return err != nil
}

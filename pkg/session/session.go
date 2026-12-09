// Package session stores the record of the active executor session beside the progress file,
// so that a later run can find the session that an earlier run did not finish.
package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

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

// recordFile is one JSON file beside a progress file. the stores of this package embed it for the
// path, the atomic write and the delete rules. it does no locking of its own.
type recordFile struct {
	path  string
	label string // names the file in errors, for example "session record"
}

// Path returns the path of the file.
func (f *recordFile) Path() string {
	return f.path
}

// Clear deletes the file and a temp file that a forced stop left behind.
// a missing file is not an error.
func (f *recordFile) Clear() error {
	var recordErr error
	if err := removeFile(f.path); err != nil && !isAbsent(err) {
		recordErr = fmt.Errorf("delete %s: %w", f.label, err)
	}
	return errors.Join(recordErr, f.removeTemp())
}

// publish replaces the file with data. the file has mode 0600 and is replaced through a temp file
// and a rename, so a reader never sees a partial file. a temp file that a forced stop left behind
// is replaced.
func (f *recordFile) publish(data []byte) (err error) {
	// a leftover is removed first, so the new file never takes over its mode or follows a link
	if rmErr := f.removeTemp(); rmErr != nil {
		return rmErr
	}
	tmp, err := os.OpenFile(f.tempPath(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s temp file: %w", f.label, err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", f.label, err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", f.label, err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", f.label, err)
	}
	if err = renameFile(tmp.Name(), f.path); err != nil {
		return fmt.Errorf("publish %s: %w", f.label, err)
	}
	return nil
}

// tempPath returns the temp file that publish writes through. the name is fixed for each file,
// so publish and Clear find a copy that a forced stop left behind. it replaces the extension instead
// of adding a suffix, because a long file name plus a suffix can exceed the file name limit.
func (f *recordFile) tempPath() string {
	return strings.TrimSuffix(f.path, ".json") + ".tmp"
}

// removeTemp deletes the temp file. a missing file is not an error.
func (f *recordFile) removeTemp() error {
	if err := os.Remove(f.tempPath()); err != nil && !isAbsent(err) {
		return fmt.Errorf("delete %s temp file: %w", f.label, err)
	}
	return nil
}

// isAbsent reports whether a delete failed because there is no such file. a name that is too long for
// the file system cannot exist: the plan state name is longer than the progress file name, and the
// cleanup of a completed log must not fail for it.
func isAbsent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENAMETOOLONG)
}

// discard deletes an unusable file and returns the error that Read reports for it.
// ErrDiscarded means that the file and its temp copy are gone, so a failed delete of
// either one does not wrap it.
func (f *recordFile) discard(cause error) error {
	if err := f.Clear(); err != nil {
		return fmt.Errorf("discard unusable %s: %w (record: %w)", f.label, err, cause)
	}
	return fmt.Errorf("%w: %w", ErrDiscarded, cause)
}

// Record describes one executor session.
type Record struct {
	Version    int          `json:"version"`
	Phase      status.Phase `json:"phase"`
	Step       string       `json:"step"`
	Executor   string       `json:"executor"`
	Command    string       `json:"command"`
	SessionID  string       `json:"session_id"`
	Started    time.Time    `json:"started"`
	PlanFile   string       `json:"plan_file"`
	PlanHash   string       `json:"plan_hash"`
	Branch     string       `json:"branch"`
	BaseRef    string       `json:"base_ref"`
	BaseCommit string       `json:"base_commit"`
	Head       string       `json:"head"`
	TimedOut   bool         `json:"timed_out"`
}

// State describes the step that a run is about to start, to match against a stored record.
type State struct {
	Phase      status.Phase
	Step       string
	Executor   string
	Command    string // command identity, see CommandName
	PlanHash   string
	Branch     string
	BaseRef    string // review base of the diff (--base-ref, config or detected default branch)
	BaseCommit string // merge base of BaseRef and HEAD, where the review range starts ("" when unknown)
	Head       string
}

// Mismatch returns "" when the session of the record can be resumed in state s, otherwise
// the first reason why it cannot. a reason never contains a value or an id. an empty plan hash,
// branch or base ref on both sides matches, and so does an empty base commit when there is no base ref;
// an empty HEAD on either side does not, because a commit cannot be ruled out, and neither does an
// empty base commit under a base ref, because a moved ref cannot be ruled out. plan file, start time and timeout flag are not matched.
// text fields are compared byte for byte. the record file keeps the original bytes of a value
// that is not valid UTF-8 (see wireRecord), so a record that went through the file still matches,
// and two different names never match.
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
	case r.BaseRef != s.BaseRef:
		return "base ref changed"
	case r.BaseCommit != s.BaseCommit:
		return "base commit changed"
	case s.BaseRef != "" && s.BaseCommit == "":
		// a base ref is set but its merge base could not be read on either side, so a moved ref
		// cannot be ruled out
		return "base commit unknown"
	case r.Head == "" || s.Head == "":
		return "HEAD unknown"
	case r.Head != s.Head:
		return "HEAD changed"
	}
	return ""
}

// wireRecord is the form of a record in the file. encoding/json replaces each byte that is not
// valid UTF-8 with U+FFFD, which would map different names to one value, so Raw keeps the
// original bytes (as base64) of each text field that is not valid UTF-8, keyed by JSON name.
type wireRecord struct {
	Record
	Raw map[string][]byte `json:"raw,omitempty"`
}

// textFields returns the text fields that can hold bytes outside UTF-8 (a branch name, a base ref, a command
// name), keyed by JSON name. the session id is checked against a pattern, so it is not listed.
func (r *Record) textFields() map[string]*string {
	return map[string]*string{
		"step": &r.Step, "executor": &r.Executor, "command": &r.Command,
		"plan_file": &r.PlanFile, "branch": &r.Branch, "base_ref": &r.BaseRef,
	}
}

func newWireRecord(rec Record) wireRecord {
	w := wireRecord{Record: rec}
	for name, p := range w.textFields() {
		if utf8.ValidString(*p) {
			continue
		}
		if w.Raw == nil {
			w.Raw = make(map[string][]byte)
		}
		w.Raw[name] = []byte(*p)
	}
	return w
}

// validRaw reports whether Raw has the shape that newWireRecord writes: only known text fields,
// each with bytes that are not valid UTF-8, next to the lossy form of the same bytes. a renamed
// or edited entry would otherwise be ignored and the lossy name could match another branch.
func (w wireRecord) validRaw() bool {
	rec := w.Record
	fields := rec.textFields()
	for name, raw := range w.Raw {
		p, ok := fields[name]
		if !ok || utf8.Valid(raw) || *p != string([]rune(string(raw))) {
			return false
		}
	}
	return true
}

// hasEscape reports whether data holds a JSON \u escape whose value satisfies match.
func hasEscape(data []byte, match func(v uint64) bool) bool {
	for i := 0; i+1 < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		if data[i+1] == 'u' && i+6 <= len(data) {
			if v, err := strconv.ParseUint(string(data[i+2:i+6]), 16, 16); err == nil && match(v) {
				return true
			}
		}
		i++ // skip the escaped byte, so an escaped backslash does not start an escape
	}
	return false
}

// hasSurrogateEscape reports whether data holds a JSON \u escape of a UTF-16 surrogate
// (D800-DFFF). Write emits a character outside the BMP as UTF-8, never as a pair of escapes.
func hasSurrogateEscape(data []byte) bool {
	return hasEscape(data, func(v uint64) bool { return v >= 0xD800 && v <= 0xDFFF })
}

// hasUnbackedReplacement reports whether a value in data holds the escape \ufffd without a Raw
// entry under the same key. Write emits that escape only for a byte outside UTF-8, and then it
// also writes the original bytes to Raw. a valid U+FFFD is written as UTF-8, not as an escape.
// without the check, a deleted Raw entry would leave the lossy name, which could match another
// branch at the same HEAD. keys are compared without case, like encoding/json does.
func (w wireRecord) hasUnbackedReplacement(data []byte) bool {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		return true
	}
	for key, value := range values {
		if !hasEscape(value, func(v uint64) bool { return v == utf8.RuneError }) {
			continue
		}
		backed := false
		for name := range w.Raw {
			if strings.EqualFold(name, key) {
				backed = true
			}
		}
		if !backed {
			return true
		}
	}
	return false
}

// hasDuplicateKey reports whether the top-level object in data, or the object under its "raw"
// key, repeats a key, compared without case like encoding/json does. Write never emits one.
// json.Unmarshal into the struct and into a map would each keep a different value of a repeated
// key, and a repeated key inside raw makes the map keep the last entry, so the checks could look
// at a value that the record does not use. data that is not a JSON object reports false: the
// later checks reject it. a syntax error reports true.
func hasDuplicateKey(data []byte) bool {
	return objectHasDuplicateKey(data, true)
}

// objectHasDuplicateKey reports whether the object in data repeats a key. with descend set, it
// also checks the object that is the value of the "raw" key.
func objectHasDuplicateKey(data []byte, descend bool) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return true
	}
	if tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return true
		}
		folded := foldKey(key)
		if _, dup := seen[folded]; dup {
			return true
		}
		seen[folded] = struct{}{}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return true
		}
		if descend && strings.EqualFold(key, "raw") && objectHasDuplicateKey(value, false) {
			return true
		}
	}
	return false
}

// foldKey returns a form of key that is equal for two keys exactly when strings.EqualFold treats
// them as equal: each rune becomes the smallest rune of its simple case folding orbit. a set of
// folded keys finds a repeat in linear time, where comparing each key with every earlier one is
// quadratic and lets a large invalid file stall the run that holds the progress lock.
func foldKey(key string) string {
	var b strings.Builder
	for _, r := range key {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < least {
				least = f
			}
		}
		b.WriteRune(least)
	}
	return b.String()
}

// record returns the record with the original bytes put back.
func (w wireRecord) record() Record {
	rec := w.Record
	for name, p := range rec.textFields() {
		if raw, ok := w.Raw[name]; ok {
			*p = string(raw)
		}
	}
	return rec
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
	return siblingPath(progressPath, "session")
}

// Store reads and writes the session record of one progress file.
// it does no locking of its own: the caller must hold the progress file lock.
type Store struct {
	recordFile
}

// NewStore returns the store for the record that belongs to progressPath.
func NewStore(progressPath string) *Store {
	return &Store{recordFile{path: Path(progressPath), label: "session record"}}
}

// Write replaces the record file with rec and sets the record version. the file has mode 0600
// and is replaced through a temp file and a rename, so a reader never sees a partial record.
// a temp file that a forced stop left behind is replaced.
func (s *Store) Write(rec Record) error {
	if !sessionIDRegex.MatchString(rec.SessionID) {
		return errors.New("write session record: malformed session id")
	}
	// phase, plan hash and head have no raw form, so a byte outside UTF-8 in one of them would be
	// written as U+FFFD and Read would discard the new record after Write replaced the old one.
	if !utf8.ValidString(string(rec.Phase)) || !utf8.ValidString(rec.PlanHash) || !utf8.ValidString(rec.Head) {
		return errors.New("write session record: invalid UTF-8 in phase, plan hash or head")
	}
	rec.Version = Version
	data, err := json.Marshal(newWireRecord(rec))
	if err != nil {
		return fmt.Errorf("encode session record: %w", err)
	}
	return s.publish(data)
}

// Read returns the stored record. ok is false with a nil error when there is no record file.
// a file with unusable content (corrupt, unknown version, malformed id) is deleted, with its
// temp copy, and the error wraps ErrDiscarded; if one of these deletes fails, the error wraps
// the delete error instead. any other read error keeps the file.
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

// decode parses and validates the content of a record file. its errors never contain the session id.
func decode(data []byte) (Record, error) {
	// Write never emits a byte outside UTF-8 (a name that has one goes into Raw), so one in the file
	// means corruption. json.Unmarshal would replace it with U+FFFD, and the changed name could
	// match another branch at the same HEAD.
	// a surrogate escape (\uD800) is the same case in ASCII bytes: Write never emits one, and
	// json.Unmarshal would turn it into U+FFFD.
	if !utf8.Valid(data) || hasSurrogateEscape(data) {
		return Record{}, errors.New("decode session record: invalid content")
	}
	// a repeated key (also in another case) is corruption: Write never emits one, and the checks
	// below could read a different value of it than the record keeps.
	if hasDuplicateKey(data) {
		return Record{}, errors.New("decode session record: invalid content")
	}
	var w wireRecord
	if err := json.Unmarshal(data, &w); err != nil || !w.validRaw() || w.hasUnbackedReplacement(data) {
		// the json error is dropped on purpose: it can quote a field value, for example an invalid start time
		return Record{}, errors.New("decode session record: invalid content")
	}
	rec := w.record()
	if rec.Version != Version {
		return Record{}, fmt.Errorf("unknown session record version %d", rec.Version)
	}
	// an unknown key is corruption too: a renamed "raw" key would drop the original bytes of a name,
	// and the lossy form (U+FFFD) could match another branch at the same HEAD. a later version may add
	// keys, but it has a different version number, which the check above reports first.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wireRecord{}); err != nil {
		return Record{}, errors.New("decode session record: invalid content")
	}
	if !sessionIDRegex.MatchString(rec.SessionID) {
		return Record{}, errors.New("malformed session id")
	}
	return rec, nil
}

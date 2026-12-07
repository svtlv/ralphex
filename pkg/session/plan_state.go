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

// PlanStateVersion is the format version of the plan state file.
const PlanStateVersion = 1

// PlanState keeps what a plan creation must show the user again after a restart. at most one of
// Question, Draft and PlanFile is set. a design creation also keeps the revision that its next draft
// must apply. the state holds no session id: the session record is the guard of a session
// continuation.
type PlanState struct {
	Version  int       `json:"version"`
	TaskHash string    `json:"task_hash"` // sha256 of the plan description
	Started  time.Time `json:"started"`   // first start of this plan creation
	Question string    `json:"question,omitempty"`
	Options  []string  `json:"options,omitempty"`
	Draft    string    `json:"draft,omitempty"`
	PlanFile string    `json:"plan_file,omitempty"` // base name only

	// Revision waits for a new draft. it can stand beside an open question, never beside an open
	// draft or a written file.
	Revision *PlanRevision `json:"revision,omitempty"`
}

// PlanRevision is a change that the session still has to make to a draft. no draft of it has reached
// the user yet, so a restart does not show Draft: it sends the revision to the session.
type PlanRevision struct {
	Draft     string   `json:"draft"`                // the draft that the feedback and the problems refer to
	Feedback  string   `json:"feedback,omitempty"`   // revision feedback of the user
	Problems  []string `json:"problems,omitempty"`   // check problems of the draft
	SendBacks int      `json:"send_backs,omitempty"` // times that problems went back since the user saw a draft
}

// PlanStatePath returns the plan state path that belongs to a progress file, in the same directory:
// progress-<stem>.txt gives plan-state-<stem>.json and progress.txt gives plan-state.json.
// the name has no "progress-" prefix, so the web dashboard does not list it.
func PlanStatePath(progressPath string) string {
	return siblingPath(progressPath, "plan-state")
}

// PlanStateStore reads and writes the plan state file of one progress file.
// it does no locking of its own: the caller must hold the progress file lock.
type PlanStateStore struct {
	recordFile
}

// NewPlanStateStore returns the store for the plan state file that belongs to progressPath.
func NewPlanStateStore(progressPath string) *PlanStateStore {
	return &PlanStateStore{recordFile{path: PlanStatePath(progressPath), label: "plan state record"}}
}

// Write replaces the plan state file with st and sets the version. the file has mode 0600 and is
// replaced through a temp file and a rename. Write refuses a state that Read would discard, and
// a refusal keeps the old file.
func (s *PlanStateStore) Write(st PlanState) error {
	st.Version = PlanStateVersion
	if err := st.validate(); err != nil {
		return fmt.Errorf("write %s: %w", s.label, err)
	}
	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode %s: %w", s.label, err)
	}
	return s.publish(data)
}

// Read returns the stored plan state. ok is false with a nil error when there is no file.
// a file with unusable content (bad JSON, unknown key or version, or a state that breaks the rules
// of validate) is deleted, with its temp copy, and the error wraps ErrDiscarded; if one of these
// deletes fails, the error wraps the delete error instead. any other read error keeps the file.
func (s *PlanStateStore) Read() (st PlanState, ok bool, err error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return PlanState{}, false, nil
	}
	if err != nil {
		return PlanState{}, false, fmt.Errorf("read %s: %w", s.label, err)
	}
	st, err = decodePlanState(data)
	if err != nil {
		return PlanState{}, false, s.discard(err)
	}
	return st, true, nil
}

// validate checks the rules of a usable state. its errors name a field, never a value.
func (st PlanState) validate() error {
	open := 0
	for _, item := range []string{st.Question, st.Draft, st.PlanFile} {
		if item != "" {
			open++
		}
	}
	switch {
	case st.TaskHash == "":
		return errors.New("empty task hash")
	case st.Started.IsZero():
		return errors.New("zero start time")
	case open > 1:
		return errors.New("more than one open item")
	case st.Question != "" && len(st.Options) == 0:
		return errors.New("question without options")
	case st.Revision != nil && st.Revision.Draft == "":
		return errors.New("revision without a draft")
	case st.Revision != nil && (st.Draft != "" || st.PlanFile != ""):
		return errors.New("revision beside a draft or a plan file")
	case st.PlanFile != "" && !isBaseName(st.PlanFile):
		// ralphex resolves the name inside the plans directory only, so the file cannot select another path.
		// a name outside UTF-8 cannot round-trip through JSON, so it is refused here too.
		return errors.New("plan file is not a base name")
	}
	return nil
}

// isBaseName reports whether name is one valid UTF-8 path element that names a file.
func isBaseName(name string) bool {
	return name != "." && name != ".." && utf8.ValidString(name) && name == filepath.Base(name) &&
		!strings.ContainsRune(name, filepath.Separator)
}

// decodePlanState parses and validates the content of a plan state file. its errors never contain a file value.
func decodePlanState(data []byte) (PlanState, error) {
	errInvalid := errors.New("decode plan state record: invalid content")
	var st PlanState
	// the json error is dropped on purpose: it can quote a field value
	if err := json.Unmarshal(data, &st); err != nil {
		return PlanState{}, errInvalid
	}
	if st.Version != PlanStateVersion {
		return PlanState{}, fmt.Errorf("unknown plan state record version %d", st.Version)
	}
	// a repeated or unknown key is corruption: Write never emits one. a later version may add keys,
	// but it has a different version number, which the check above reports first.
	if hasNestedDuplicateKey(data) {
		return PlanState{}, errInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&PlanState{}); err != nil {
		return PlanState{}, errInvalid
	}
	if err := st.validate(); err != nil {
		return PlanState{}, fmt.Errorf("decode plan state record: %w", err)
	}
	return st, nil
}

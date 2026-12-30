package workstate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/work"
)

// ErrConflict means the proposed state is not based on the stored version.
var ErrConflict = errors.New("workflow persistence version conflict")

// ErrHistoricalActive requires source-terminal evidence before historical inspection.
var ErrHistoricalActive = errors.New("pre-cutover workflow is not closed; preserve this record and complete work with the previous Orpheus version")

// Store reads workflow history. Acquire binds a copy to an exclusive task
// session shared by the controller, projections and checkpoint writers.
type Store struct {
	paths   state.Paths
	session *session
}

type session struct {
	repositoryID, taskID string
	release              func() error
	committed            *document
}

// NewStore constructs a workflow store without loading or converting any data.
func NewStore(paths state.Paths) Store { return Store{paths: paths} }

// Acquire locks the task even if it has no workflow. A session is for one
// synchronous owner; all copies must stop using it before Close.
func (s Store) Acquire(ctx context.Context, repositoryID, taskID, operation string) (Store, error) {
	if _, err := relativePath(repositoryID, taskID); err != nil {
		return Store{}, err
	}
	owner := &session{repositoryID: repositoryID, taskID: taskID}
	release, err := s.paths.AcquireProcessLock(ctx, owner.lockPath(), operation)
	if err != nil {
		return Store{}, err
	}
	owner.release = release
	return Store{paths: s.paths, session: owner}, nil
}

func (owner *session) lockPath() string {
	return filepath.Join("locks", "tasks", owner.repositoryID, owner.taskID+".lock")
}

// Close drops all cached state before yielding the task lock.
func (s Store) Close() error {
	owner := s.session
	if owner.release == nil {
		return nil
	}
	release := owner.release
	owner.release, owner.committed = nil, nil
	return release()
}

// Resume reclaims ownership after an attached child, even on cancellation.
// The first access must read the independently committed state.
func (s Store) Resume() error {
	release, err := s.paths.WaitForProcessLock(s.session.lockPath())
	if err != nil {
		return err
	}
	s.session.release = release
	return nil
}

// Path returns the workflow document's location. Old task documents at this
// location are rejected, never converted.
func (s Store) Path(repositoryID, taskID string) (string, error) {
	rel, err := relativePath(repositoryID, taskID)
	if err != nil {
		return "", err
	}
	return s.paths.DataPath(rel)
}

// Load returns an independent, validated snapshot. A missing document
// is an empty state at version zero; an empty or old-format file is not absence.
func (s Store) Load(repositoryID, taskID string) (work.State, error) {
	loaded, err := s.load(repositoryID, taskID, false)
	return loaded.State, err
}

// LoadHistory admits pre-cutover records for inspection only when closure is
// recorded locally or the task source says the task is terminal.
// The second result marks pre-cutover records that must not be mutated.
func (s Store) LoadHistory(repositoryID, taskID string, sourceTerminal bool) (work.State, bool, error) {
	loaded, err := s.load(repositoryID, taskID, true)
	if err != nil {
		return work.State{}, false, err
	}
	if loaded.historical && !sourceTerminal && loaded.State.ActiveWorkflow() != nil {
		return work.State{}, false, ErrHistoricalActive
	}
	return loaded.State, loaded.historical, nil
}

func (s Store) load(repositoryID, taskID string, inspectHistory bool) (document, error) {
	if s.session == nil {
		return s.read(repositoryID, taskID, inspectHistory)
	}
	d, err := s.snapshot(repositoryID, taskID, inspectHistory)
	if err != nil {
		return document{}, err
	}
	return document{State: clone(d.State), historical: d.historical}, nil
}

// snapshot never hands the committed tree to an editor or projection.
func (s Store) snapshot(repositoryID, taskID string, inspectHistory bool) (*document, error) {
	owner := s.session
	if owner.release == nil || repositoryID != owner.repositoryID || taskID != owner.taskID {
		return nil, fmt.Errorf("workflow session does not own %s/%s", repositoryID, taskID)
	}
	if owner.committed == nil {
		d, err := s.read(repositoryID, taskID, inspectHistory)
		if err != nil {
			return nil, err
		}
		d.State = clone(d.State)
		owner.committed = &d
	}
	if owner.committed.historical && !inspectHistory {
		return nil, ErrHistoricalActive
	}
	return owner.committed, nil
}

func (s Store) read(repositoryID, taskID string, inspectHistory bool) (document, error) {
	rel, err := relativePath(repositoryID, taskID)
	if err != nil {
		return document{}, err
	}
	loaded := document{inspectHistory: inspectHistory}
	if err := s.paths.ReadDataYAML(rel, &loaded); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return document{State: work.State{RepositoryID: repositoryID, TaskID: taskID}}, nil
		}
		return document{}, fmt.Errorf("load workflow %s/%s: %w", repositoryID, taskID, err)
	}
	if loaded.State.RepositoryID != repositoryID || loaded.State.TaskID != taskID {
		return document{}, fmt.Errorf("workflow document identity does not match %s/%s", repositoryID, taskID)
	}
	if loaded.State.Version == 0 {
		return document{}, fmt.Errorf("stored workflow requires a nonzero persistence version")
	}
	return loaded, nil
}

// Save validates against the last committed version. A standalone proposal
// gets a single-write session; ongoing work uses the already owned session.
func (s Store) Save(proposed work.State, expected work.StateVersion) (version work.StateVersion, err error) {
	return s.save(proposed, expected, nil)
}

// SaveRecalculatedUsage allows only the addressed execution's measurements
// to supersede recorded values. All other successor checks still apply.
func (s Store) SaveRecalculatedUsage(proposed work.State, ref work.AttemptRef) error {
	_, err := s.save(proposed, proposed.Version, &ref)
	return err
}

func (s Store) save(proposed work.State, expected work.StateVersion, recalculate *work.AttemptRef) (version work.StateVersion, err error) {
	if proposed.Version != expected {
		return 0, fmt.Errorf("%w: proposed version %d, expected %d", ErrConflict, proposed.Version, expected)
	}
	if expected == math.MaxUint64 {
		return 0, fmt.Errorf("workflow persistence version exhausted")
	}
	owner := s
	if s.session == nil {
		owner, err = s.Acquire(context.Background(), proposed.RepositoryID, proposed.TaskID, "save workflow")
		if err != nil {
			return 0, err
		}
		defer func() { err = errors.Join(err, owner.Close()) }()
	}
	previous, err := owner.snapshot(proposed.RepositoryID, proposed.TaskID, false)
	if err != nil {
		return 0, err
	}
	if previous.State.Version != expected {
		return 0, fmt.Errorf("%w: stored version %d, expected %d", ErrConflict, previous.State.Version, expected)
	}
	next := clone(proposed)
	baseline := previous.State
	if recalculate != nil {
		// Treat just the old measurements as missing for successor validation.
		// Never edit the committed snapshot, even on a failed write.
		baseline = clone(previous.State)
		prior, err := baseline.Execution(*recalculate)
		if err != nil {
			return 0, err
		}
		measured, err := next.Execution(*recalculate)
		if err != nil {
			return 0, err
		}
		if measured.Usage == nil || measured.UsageCapture.Status != work.UsageCaptured {
			return 0, errors.New("usage recalculation requires captured tokens")
		}
		prior.Usage, prior.Cost = nil, nil
	}
	if err := next.ValidateSuccessor(&baseline); err != nil {
		return 0, fmt.Errorf("invalid workflow successor: %w", err)
	}
	next.Version++
	rel, err := relativePath(next.RepositoryID, next.TaskID)
	if err != nil {
		return 0, err
	}
	if err := s.paths.WriteDataYAML(rel, document{State: next}); err != nil {
		return 0, err
	}
	previous.State = next
	return next.Version, nil
}

func relativePath(repositoryID, taskID string) (string, error) {
	for label, value := range map[string]string{"repository": repositoryID, "task": taskID} {
		if value == "" || value != strings.TrimSpace(value) || value == "." || value == ".." || strings.ContainsAny(value, "/\\\x00") || filepath.VolumeName(value) != "" {
			return "", fmt.Errorf("invalid workflow %s identity %q", label, value)
		}
	}
	return filepath.Join("repos", repositoryID, "tasks", taskID+".yaml"), nil
}

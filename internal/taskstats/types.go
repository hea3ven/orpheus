package taskstats

import (
	"fmt"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
)

// Group identifies how completed tasks are partitioned in time.
type Group string

const (
	GroupDay   Group = "day"
	GroupWeek  Group = "week"
	GroupMonth Group = "month"
	GroupAll   Group = "all"
)

// View identifies one of the aggregate task statistics reports.
type View string

const (
	ViewRecap               View = "recap"
	ViewThroughput          View = "throughput"
	ViewConsumption         View = "consumption"
	ViewImplementation      View = "implementation"
	ViewReview              View = "review"
	ViewImplementationModel View = "implementation-model"
	ViewReviewerModel       View = "reviewer-model"
	ViewModelPair           View = "model-pair"
	ViewExperiment          View = "experiment"
)

// StateLoader loads read-only local Orpheus task state for aggregate statistics.
type StateLoader interface {
	LoadForInspection(repoID, taskID string, sourceTerminal bool) (taskstate.TaskState, error)
}

// ParseGroup normalizes a user-facing --group value.
func ParseGroup(raw string) (Group, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "day":
		return GroupDay, nil
	case "week":
		return GroupWeek, nil
	case "month":
		return GroupMonth, nil
	case "all":
		return GroupAll, nil
	default:
		return "", fmt.Errorf("unsupported stats group %q; expected day, week, month, or all", raw)
	}
}

// ParseView normalizes a user-facing --view value.
func ParseView(raw string) (View, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ViewRecap, nil
	case "throughput":
		return ViewThroughput, nil
	case "consumption":
		return ViewConsumption, nil
	case "implementation":
		return ViewImplementation, nil
	case "review":
		return ViewReview, nil
	case "implementation-model":
		return ViewImplementationModel, nil
	case "reviewer-model":
		return ViewReviewerModel, nil
	case "model-pair":
		return ViewModelPair, nil
	default:
		return "", fmt.Errorf(
			"unsupported stats view %q; expected throughput, consumption, implementation, review, implementation-model, reviewer-model, or model-pair",
			raw,
		)
	}
}

// DefaultGroup returns the default period grouping for a view when --group is omitted.
func DefaultGroup(view View) Group {
	if IsModelView(view) || view == ViewExperiment {
		return GroupAll
	}
	return GroupWeek
}

// IsModelView reports whether view groups tasks by model identity or pair.
func IsModelView(view View) bool {
	return view == ViewImplementationModel ||
		view == ViewReviewerModel ||
		view == ViewModelPair
}

// ReportOptions controls aggregate selection, grouping, and view construction.
type ReportOptions struct {
	View         View
	Group        Group
	Experiment   string
	Control      string
	From         *time.Time // Inclusive UTC lower bound; nil means open (or default if To is also nil).
	To           *time.Time // Exclusive UTC upper bound; nil means open (or default if From is also nil).
	Repositories []string
	Now          time.Time // Reference UTC clock for default window and partial period detection.
}

// SelectionOptions controls completed-task selection and observation derivation.
type SelectionOptions struct {
	From         *time.Time
	To           *time.Time
	Repositories []string
	Now          time.Time
}

// DateWindow describes the effective UTC completion-date window applied to a query.
type DateWindow struct {
	From        *time.Time // Inclusive UTC midnight.
	ToExclusive *time.Time // Exclusive UTC midnight.
	Defaulted   bool
}

// ResolveWindow turns optional explicit bounds into an effective UTC date window.
// When neither bound is provided, it selects the current UTC ISO week through
// today plus the three previous UTC weeks.
func ResolveWindow(from *time.Time, toExclusive *time.Time, now time.Time) DateWindow {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if from == nil && toExclusive == nil {
		today := utcMidnight(now)
		daysSinceMonday := (int(today.Weekday()) + 6) % 7
		currentWeekStart := today.AddDate(0, 0, -daysSinceMonday)
		start := currentWeekStart.AddDate(0, 0, -21)
		end := today.AddDate(0, 0, 1)
		return DateWindow{
			From:        &start,
			ToExclusive: &end,
			Defaulted:   true,
		}
	}
	return DateWindow{
		From:        cloneTimeUTC(from),
		ToExclusive: cloneTimeUTC(toExclusive),
	}
}

// Contains reports whether timestamp falls within the effective UTC window.
func (w DateWindow) Contains(at time.Time) bool {
	at = at.UTC()
	if w.From != nil && at.Before(*w.From) {
		return false
	}
	if w.ToExclusive != nil && !at.Before(*w.ToExclusive) {
		return false
	}
	return true
}

// ToInclusive returns the inclusive UTC calendar end date when bounded above.
func (w DateWindow) ToInclusive() *time.Time {
	if w.ToExclusive == nil {
		return nil
	}
	inclusive := w.ToExclusive.UTC().AddDate(0, 0, -1)
	return &inclusive
}

// Period describes one chronological bucket or the pooled bucket for GroupAll.
type Period struct {
	Key     string
	Start   time.Time
	End     time.Time
	Partial bool
	Pooled  bool
}

func utcMidnight(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func cloneTimeUTC(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	cloned := value.UTC()
	return &cloned
}

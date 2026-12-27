// Package progress defines the synchronous workflow progress reporting contract.
// Values carry structured identity and unformatted templates so the CLI owns
// formatting, emphasis, wrapping, and stream presentation without coupling to
// workflow orchestration or persistence.
package progress

import (
	"time"

	"github.com/hea3ven/orpheus/internal/work"
)

// PhaseKind identifies a built-in workflow phase, independently of terminal labels.
type PhaseKind string

const (
	PhasePreparation    PhaseKind = "preparation"
	PhaseImplementation PhaseKind = "implementation"
	PhaseReview         PhaseKind = "review"
	PhasePublication    PhaseKind = "publication"
	PhaseExternalReview PhaseKind = "external_review"
	PhaseFinalization   PhaseKind = "finalization"
)

// Reporter receives transient, synchronous progress reports during workflow execution.
// Header and context writes return errors so callers stop before starting the
// introduced work; outcome writes never fail workflow execution.
type Reporter interface {
	Task(Task) error
	Phase(Phase) error
	Step(Step) error
	Context(...Field) error
	Outcome(Outcome)
}

// Task identifies an admitted task at the start of an invocation.
type Task struct {
	ID    string
	Title string
}

// Phase identifies an actual phase driver entry.
type Phase struct {
	Kind    PhaseKind
	Resumed bool
}

// Step identifies a real Review step attempt from the active review contract.
type Step struct {
	Name     string
	Kind     work.ReviewStepKind
	Position int
	Total    int
	Attempt  int
	Reviewer string
}

// FieldKind distinguishes ordinary context fields from mandatory disclosures.
type FieldKind uint8

const (
	FieldValue FieldKind = iota
	FieldDisclosure
)

// Field carries a deferred-format context entry or mandatory disclosure, with
// optional nested detail fields rendered indented beneath it by the CLI.
type Field struct {
	Kind       FieldKind
	Label      string
	Format     string
	Args       []any
	Details    []Field
	PhaseLevel bool
}

// Fieldf constructs an ordinary context field without pre-formatting its arguments.
func Fieldf(label, format string, args ...any) Field {
	return Field{
		Kind:   FieldValue,
		Label:  label,
		Format: format,
		Args:   args,
	}
}

// Disclosure constructs a mandatory disclosure delivered through Context so
// write errors propagate before the affected action begins.
func Disclosure(format string, args ...any) Field {
	return Field{
		Kind:   FieldDisclosure,
		Format: format,
		Args:   args,
	}
}

// WithDetails appends optional detail fields indented beneath the field.
func (f Field) WithDetails(fields ...Field) Field {
	if len(fields) == 0 {
		return f
	}
	details := make([]Field, 0, len(f.Details)+len(fields))
	details = append(details, f.Details...)
	details = append(details, fields...)
	f.Details = details
	return f
}

// AtPhaseLevel marks a field or disclosure as belonging to the active phase
// rather than the most recently announced step. Emitting a phase-level field
// exits the active step scope for subsequent context and outcomes until the
// next Step call.
func (f Field) AtPhaseLevel() Field {
	f.PhaseLevel = true
	return f
}

// OutcomeKind classifies a reported workflow observation or result.
type OutcomeKind uint8

const (
	OutcomeInfo OutcomeKind = iota
	OutcomeSuccess
	OutcomeWarning
	OutcomeFailure
	OutcomeSendBack
	OutcomePaused
)

// Outcome carries a deferred-format outcome line with optional elapsed duration
// and structured detail fields.
type Outcome struct {
	Kind        OutcomeKind
	Format      string
	Args        []any
	Duration    time.Duration
	HasDuration bool
	Details     []Field
	PhaseLevel  bool
}

// Info constructs a neutral informational outcome without pre-formatting arguments.
func Info(format string, args ...any) Outcome {
	return Outcome{Kind: OutcomeInfo, Format: format, Args: args}
}

// Success constructs a confirmed success outcome without pre-formatting arguments.
func Success(format string, args ...any) Outcome {
	return Outcome{Kind: OutcomeSuccess, Format: format, Args: args}
}

// Warning constructs a warning outcome without pre-formatting arguments.
func Warning(format string, args ...any) Outcome {
	return Outcome{Kind: OutcomeWarning, Format: format, Args: args}
}

// Failure constructs a failure or blocked outcome without pre-formatting arguments.
func Failure(format string, args ...any) Outcome {
	return Outcome{Kind: OutcomeFailure, Format: format, Args: args}
}

// SendBack constructs a review send-back or repair-authorization outcome.
func SendBack(format string, args ...any) Outcome {
	return Outcome{Kind: OutcomeSendBack, Format: format, Args: args}
}

// Paused constructs a paused-work outcome.
func Paused(format string, args ...any) Outcome {
	return Outcome{Kind: OutcomePaused, Format: format, Args: args}
}

// WithDuration attaches a non-negative observed execution duration to the outcome.
// Negative durations are treated as unknown and omitted.
func (o Outcome) WithDuration(d time.Duration) Outcome {
	if d < 0 {
		return o
	}
	o.Duration = d
	o.HasDuration = true
	return o
}

// WithDetails appends optional detail fields indented beneath the outcome.
func (o Outcome) WithDetails(fields ...Field) Outcome {
	if len(fields) == 0 {
		return o
	}
	details := make([]Field, 0, len(o.Details)+len(fields))
	details = append(details, o.Details...)
	details = append(details, fields...)
	o.Details = details
	return o
}

// AtPhaseLevel marks an outcome as belonging to the active phase rather than
// the most recently announced step. Emitting a phase-level outcome exits the
// active step scope for subsequent context and outcomes until the next Step
// call.
func (o Outcome) AtPhaseLevel() Outcome {
	o.PhaseLevel = true
	return o
}

type nopReporter struct{}

func (nopReporter) Task(Task) error        { return nil }
func (nopReporter) Phase(Phase) error      { return nil }
func (nopReporter) Step(Step) error        { return nil }
func (nopReporter) Context(...Field) error { return nil }
func (nopReporter) Outcome(Outcome)        {}

// Nop returns a Reporter that discards all reports without error.
func Nop() Reporter { return nopReporter{} }

// OrNop returns r when non-nil, or a no-op Reporter otherwise.
func OrNop(r Reporter) Reporter {
	if r == nil {
		return nopReporter{}
	}
	return r
}

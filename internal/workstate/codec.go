// Package workstate serializes and atomically stores the workflow work model.
// It does not choose progression or infer missing execution or Git evidence.
package workstate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"gopkg.in/yaml.v3"
)

const formatVersion = 4

// Encode serializes a validated snapshot without advancing its persistence
// version. Save, not this codec, owns atomic expected-version storage.
func Encode(snapshot work.State) ([]byte, error) {
	if err := snapshot.Validate(); err != nil {
		return nil, fmt.Errorf("invalid workflow state: %w", err)
	}
	return yaml.Marshal(document{State: snapshot})
}

// Decode reads exactly one current-format document, ignoring unknown fields, and
// validates the retained domain tree.
func Decode(data []byte) (work.State, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var decoded document
	if err := decoder.Decode(&decoded); err != nil {
		return work.State{}, fmt.Errorf("decode workflow state: %w", err)
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return work.State{}, fmt.Errorf("decode trailing workflow state: %w", err)
		}
		return work.State{}, fmt.Errorf("workflow state requires exactly one document")
	}
	if err := decoded.State.Validate(); err != nil {
		return work.State{}, fmt.Errorf("invalid workflow state: %w", err)
	}
	return decoded.State, nil
}

// document keeps serialization versioning separate from State.Version.
// The codec walks domain values directly: it has no second ownership tree.
type document struct {
	State          work.State
	inspectHistory bool
	historical     bool
}

func (d document) MarshalYAML() (any, error) {
	state, err := encodeValue(reflect.ValueOf(d.State))
	if err != nil {
		return nil, err
	}
	version := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(formatVersion)}
	return mapping("format_version", version, "state", state), nil
}

func (d *document) UnmarshalYAML(node *yaml.Node) error {
	fields, err := fieldsOf(node)
	if err != nil {
		return err
	}
	if fields["format_version"] == nil || fields["state"] == nil {
		return fmt.Errorf("workflow state requires format_version and state; archive old task-state files outside the task-state directory before starting fresh")
	}
	var version int
	if err := fields["format_version"].Decode(&version); err != nil {
		return err
	}
	if version != formatVersion && ((version != 2 && version != 3) || !d.inspectHistory) {
		return fmt.Errorf("unsupported workflow serialization format %d; preserve this record (no automatic migration)", version)
	}
	var decoded work.State
	dec := stateDecoder{version: version}
	if err := dec.decodeValue(fields["state"], reflect.ValueOf(&decoded).Elem()); err != nil {
		return err
	}
	historical := version < formatVersion
	if err := decoded.ValidateForInspection(historical); err != nil {
		return fmt.Errorf("invalid workflow state: %w", err)
	}
	d.State, d.historical = decoded, historical
	return nil
}

// alternatives is a closed wire vocabulary, not a generated-identity registry.
// A kind is admitted only when its concrete type implements the target interface.
var alternatives = map[string]reflect.Type{
	"preparation":           reflect.TypeFor[*work.PreparationPhase](),
	"implementation":        reflect.TypeFor[*work.ImplementationPhase](),
	"review":                reflect.TypeFor[*work.ReviewPhase](),
	"publication":           reflect.TypeFor[*work.PublicationPhase](),
	"external_review":       reflect.TypeFor[*work.ExternalReviewPhase](),
	"finalization":          reflect.TypeFor[*work.FinalizationPhase](),
	"check":                 reflect.TypeFor[*work.CheckStep](),
	"agent_review":          reflect.TypeFor[*work.AgentReviewStep](),
	"manual_review":         reflect.TypeFor[*work.ManualReviewStep](),
	"approved":              reflect.TypeFor[*work.ApprovedReview](),
	"requested_changes":     reflect.TypeFor[*work.RequestedChanges](),
	"aborted":               reflect.TypeFor[*work.AbortedReview](),
	"running":               reflect.TypeFor[*work.RunningProcess](),
	"exited":                reflect.TypeFor[*work.ExitedProcess](),
	"interrupted":           reflect.TypeFor[*work.InterruptedProcess](),
	"start_failed":          reflect.TypeFor[*work.StartFailedProcess](),
	"fresh":                 reflect.TypeFor[*work.FreshExecution](),
	"resumed":               reflect.TypeFor[*work.ResumedExecution](),
	"code":                  reflect.TypeFor[*work.CodeOutput](),
	"reused":                reflect.TypeFor[*work.ReusedOutput](),
	"repair_required":       reflect.TypeFor[*work.RepairRequired](),
	"promoted":              reflect.TypeFor[*work.PromotedFinding](),
	"waived":                reflect.TypeFor[*work.WaivedFinding](),
	"dismissed":             reflect.TypeFor[*work.DismissedFinding](),
	"downgraded":            reflect.TypeFor[*work.DowngradedFinding](),
	"addressed":             reflect.TypeFor[*work.AddressedFinding](),
	"pull_request_target":   reflect.TypeFor[*work.PullRequestTarget](),
	"direct_merge_target":   reflect.TypeFor[*work.DirectMergeTarget](),
	"pull_request_delivery": reflect.TypeFor[*work.PullRequestDelivery](),
	"direct_delivery":       reflect.TypeFor[*work.DirectDelivery](),
	"worktree_removed":      reflect.TypeFor[*work.WorktreeRemoved](),
	"worktree_retained":     reflect.TypeFor[*work.WorktreeRetained](),
}

var requiredFields = map[reflect.Type][]string{
	reflect.TypeFor[work.State]():              {"Version"},
	reflect.TypeFor[work.OutputRef]():          {"Phase"},
	reflect.TypeFor[work.ReviewRef]():          {"Phase"},
	reflect.TypeFor[work.PublicationRef]():     {"Phase"},
	reflect.TypeFor[work.ExecutionRef]():       {"Phase"},
	reflect.TypeFor[work.FindingRef]():         {"Phase", "Step", "Finding"},
	reflect.TypeFor[work.ThreadActor]():        {"Phase"},
	reflect.TypeFor[work.AttemptRef]():         {"Workflow", "Phase"},
	reflect.TypeFor[work.ReviewPhase]():        {"Contract"},
	reflect.TypeFor[work.AgentReviewHandoff](): {"ReviewerStep", "ManualStep"},
	reflect.TypeFor[work.CheckStep]():          {"Slot"},
	reflect.TypeFor[work.AgentReviewStep]():    {"Slot"},
	reflect.TypeFor[work.ManualReviewStep]():   {"Slot"},
	reflect.TypeFor[work.DirectIntegration]():  {"Sync"},
}

var (
	acronymBoundary = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)
	wordBoundary    = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

func fieldName(name string) string {
	return strings.ToLower(wordBoundary.ReplaceAllString(acronymBoundary.ReplaceAllString(name, "${1}_${2}"), "${1}_${2}"))
}

func mapping(key string, value *yaml.Node, rest ...any) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	addField(node, key, value)
	for i := 0; i < len(rest); i += 2 {
		addField(node, rest[i].(string), rest[i+1].(*yaml.Node))
	}
	return node
}

func addField(node *yaml.Node, key string, value *yaml.Node) {
	node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

// Build nodes directly. yaml.Node.Encode would marshal and reparse a YAML
// document for every scalar, including every argument in retained launches.
func encodeValue(value reflect.Value) (*yaml.Node, error) {
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice:
		if value.IsNil() {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, nil
		}
	}
	node := &yaml.Node{Kind: yaml.ScalarNode}
	switch value.Kind() {
	case reflect.Interface:
		return encodeAlternative(value.Elem())
	case reflect.Pointer:
		return encodeValue(value.Elem())
	case reflect.Struct:
		if value.Type() != reflect.TypeFor[time.Time]() {
			return encodeStruct(value)
		}
		stamp, err := value.Interface().(time.Time).MarshalText()
		if err != nil {
			return nil, err
		}
		node.Tag, node.Value = "!!timestamp", string(stamp)
	case reflect.Map:
		entries := value.Interface().(map[string]string)
		node.Kind, node.Tag = yaml.MappingNode, "!!map"
		for _, key := range slices.Sorted(maps.Keys(entries)) {
			node.Content = append(node.Content, stringNode(key), stringNode(entries[key]))
		}
	case reflect.Array, reflect.Slice:
		return encodeSlice(value)
	case reflect.Int, reflect.Int64:
		node.Tag, node.Value = "!!int", strconv.FormatInt(value.Int(), 10)
	case reflect.Uint8, reflect.Uint64:
		node.Tag, node.Value = "!!int", strconv.FormatUint(value.Uint(), 10)
	case reflect.Bool:
		node.Tag, node.Value = "!!bool", strconv.FormatBool(value.Bool())
	case reflect.String:
		return stringNode(value.String()), nil
	default:
		return nil, fmt.Errorf("unsupported workflow value %s", value.Type())
	}
	return node, nil
}

func stringNode(value string) *yaml.Node {
	var node yaml.Node
	node.SetString(value)
	// Avoid yaml.v3 indentation bugs for nested multiline arguments.
	if strings.ContainsAny(value, "\r\n") {
		node.Style = yaml.DoubleQuotedStyle
	}
	return &node
}

func encodeAlternative(value reflect.Value) (*yaml.Node, error) {
	if value.Kind() == reflect.Pointer && value.IsNil() {
		return nil, fmt.Errorf("workflow alternative %s requires a value", value.Type())
	}
	for kind, alternative := range alternatives {
		if value.Type() != alternative {
			continue
		}
		body, err := encodeValue(value)
		if err != nil {
			return nil, err
		}
		return mapping("kind", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: kind}, "value", body), nil
	}
	return nil, fmt.Errorf("unsupported workflow alternative %s", value.Type())
}

func encodeStruct(value reflect.Value) (*yaml.Node, error) {
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i < value.NumField(); i++ {
		field := value.Type().Field(i)
		child, err := encodeValue(value.Field(i))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field.Name, err)
		}
		addField(node, fieldName(field.Name), child)
	}
	return node, nil
}

func encodeSlice(value reflect.Value) (*yaml.Node, error) {
	node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for i := 0; i < value.Len(); i++ {
		child, err := encodeValue(value.Index(i))
		if err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		node.Content = append(node.Content, child)
	}
	return node, nil
}

func fieldsOf(node *yaml.Node) (map[string]*yaml.Node, error) {
	if node.Kind != yaml.MappingNode || len(node.Content)%2 != 0 {
		return nil, fmt.Errorf("expected an explicit mapping")
	}
	fields := make(map[string]*yaml.Node, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || fields[key.Value] != nil {
			return nil, fmt.Errorf("invalid or duplicate workflow field %q", key.Value)
		}
		fields[key.Value] = node.Content[i+1]
	}
	return fields, nil
}

type stateDecoder struct {
	version int
}

func (d stateDecoder) decodeValue(node *yaml.Node, into reflect.Value) error {
	if node.Kind == yaml.AliasNode {
		return fmt.Errorf("workflow aliases are not supported")
	}
	if node.Tag == "!!null" {
		if into.Kind() != reflect.Interface && into.Kind() != reflect.Pointer && into.Kind() != reflect.Slice && into.Kind() != reflect.Map {
			return fmt.Errorf("null cannot represent %s", into.Type())
		}
		into.SetZero()
		return nil
	}
	switch into.Kind() {
	case reflect.Interface:
		return d.decodeAlternative(node, into)
	case reflect.Pointer:
		into.Set(reflect.New(into.Type().Elem()))
		return d.decodeValue(node, into.Elem())
	case reflect.Struct:
		if into.Type() != reflect.TypeFor[time.Time]() {
			return d.decodeStruct(node, into)
		}
	case reflect.Slice:
		return d.decodeSlice(node, into)
	}
	return node.Decode(into.Addr().Interface())
}

func (d stateDecoder) decodeAlternative(node *yaml.Node, into reflect.Value) error {
	fields, err := fieldsOf(node)
	if err != nil {
		return err
	}
	if fields["kind"] == nil || fields["value"] == nil {
		return fmt.Errorf("closed workflow alternatives require kind and value")
	}
	kind := fields["kind"]
	typeOf, ok := alternatives[kind.Value]
	if !ok || kind.Tag != "!!str" || !typeOf.Implements(into.Type()) {
		return fmt.Errorf("unsupported %s kind %q", into.Type(), kind.Value)
	}
	if fields["value"].Tag == "!!null" {
		return fmt.Errorf("workflow alternative %q requires a value", kind.Value)
	}
	value := reflect.New(typeOf.Elem())
	if err := d.decodeValue(fields["value"], value.Elem()); err != nil {
		return fmt.Errorf("%s: %w", kind.Value, err)
	}
	into.Set(value)
	return nil
}

func (d stateDecoder) decodeStruct(node *yaml.Node, into reflect.Value) error {
	fields, err := fieldsOf(node)
	if err != nil {
		return err
	}
	if err := validateRequiredStructFields(into, fields); err != nil {
		return err
	}
	legacyPub := d.version < formatVersion && into.Type() == reflect.TypeFor[work.PublicationPhase]()
	for i := 0; i < into.NumField(); i++ {
		field := into.Type().Field(i)
		name := fieldName(field.Name)
		if legacyPub && name == "input" {
			continue
		}
		if fields[name] == nil && field.Type.Kind() == reflect.Struct && containsRequiredAddress(field.Type) {
			return fmt.Errorf("%s.%s requires an explicit address", into.Type(), field.Name)
		}
		if child := fields[name]; child != nil {
			if err := d.decodeValue(child, into.Field(i)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	return d.applyStructPostDecode(fields, into, legacyPub)
}

func validateRequiredStructFields(into reflect.Value, fields map[string]*yaml.Node) error {
	for _, field := range requiredFields[into.Type()] {
		value := fields[fieldName(field)]
		if value == nil || value.Tag == "!!null" || value.Tag != "!!int" {
			return fmt.Errorf("%s.%s requires an explicit integer", into.Type(), field)
		}
	}
	if into.Type() == reflect.TypeFor[work.RepairBudgetStop]() {
		if value := fields["reviewer_step"]; value != nil && value.Tag != "!!int" {
			return fmt.Errorf("%s.ReviewerStep requires an explicit integer", into.Type())
		}
		if fields["reviewer_step"] == nil {
			into.FieldByName("ReviewerStep").SetInt(-1)
		}
	}
	return nil
}

func (d stateDecoder) applyStructPostDecode(fields map[string]*yaml.Node, into reflect.Value, legacyPub bool) error {
	if legacyPub {
		if err := d.decodeLegacyPublicationPhase(fields, into.Addr().Interface().(*work.PublicationPhase)); err != nil {
			return err
		}
	}
	if into.Type() == reflect.TypeFor[work.ReviewPhase]() {
		upgradeLegacyFormat3ReviewPhase(fields, into.Addr().Interface().(*work.ReviewPhase))
	}
	if into.Type() == reflect.TypeFor[work.CheckoutRecovery]() && fields["kind"] == nil {
		into.FieldByName("Kind").SetString(string(work.CheckoutFailureViolation))
	}
	if into.Type() == reflect.TypeFor[work.ReadOnlyFailure]() && fields["kind"] == nil {
		into.FieldByName("Kind").SetString(string(work.CheckoutFailureViolation))
	}
	return nil
}

// decodeLegacyPublicationPhase maps format-2/3 PublicationPhase fields into the
// format-4 in-memory shape for read-only historical inspection.
func (d stateDecoder) decodeLegacyPublicationPhase(fields map[string]*yaml.Node, p *work.PublicationPhase) error {
	if err := d.decodeLegacyPublicationInput(fields["input"], p); err != nil {
		return err
	}
	if err := d.decodeLegacyPublicationOperation(fields["operation"], p); err != nil {
		return err
	}
	if syncNode := fields["direct_sync"]; syncNode != nil && syncNode.Tag != "!!null" && len(p.DirectSyncs) == 0 {
		var sync work.DirectPublicationSync
		if err := d.decodeValue(syncNode, reflect.ValueOf(&sync).Elem()); err != nil {
			return fmt.Errorf("direct_sync: %w", err)
		}
		p.DirectSyncs = []work.DirectPublicationSync{sync}
	}
	return d.decodeLegacyPublicationIntegration(fields["integration"], p)
}

func (d stateDecoder) decodeLegacyPublicationInput(inputNode *yaml.Node, p *work.PublicationPhase) error {
	if inputNode == nil || inputNode.Tag == "!!null" {
		return nil
	}
	inputFields, err := fieldsOf(inputNode)
	if err != nil {
		return fmt.Errorf("input: %w", err)
	}
	target := inputNode
	if codeNode := inputFields["code"]; codeNode != nil {
		target = codeNode
	}
	if err := d.decodeValue(target, reflect.ValueOf(&p.Input).Elem()); err != nil {
		return fmt.Errorf("input: %w", err)
	}
	return nil
}

func (d stateDecoder) decodeLegacyPublicationOperation(opNode *yaml.Node, p *work.PublicationPhase) error {
	if opNode == nil || opNode.Tag == "!!null" || p.Packaging != nil {
		return nil
	}
	opFields, err := fieldsOf(opNode)
	if err != nil {
		return fmt.Errorf("operation: %w", err)
	}
	pkg := &work.PublicationPackaging{}
	for _, item := range []struct {
		key string
		dst reflect.Value
	}{
		{"started_at", reflect.ValueOf(&pkg.StartedAt).Elem()},
		{"ref", reflect.ValueOf(&pkg.Ref).Elem()},
		{"public", reflect.ValueOf(&pkg.Public).Elem()},
	} {
		if node := opFields[item.key]; node != nil {
			if err := d.decodeValue(node, item.dst); err != nil {
				return fmt.Errorf("operation.%s: %w", item.key, err)
			}
		}
	}
	p.Packaging = pkg
	if prStarted := opFields["pr_creation_started_at"]; prStarted != nil && prStarted.Tag != "!!null" && p.PRCreationStartedAt == nil {
		if err := d.decodeValue(prStarted, reflect.ValueOf(&p.PRCreationStartedAt).Elem()); err != nil {
			return fmt.Errorf("operation.pr_creation_started_at: %w", err)
		}
	}
	return nil
}

func (d stateDecoder) decodeLegacyPublicationIntegration(integNode *yaml.Node, p *work.PublicationPhase) error {
	if integNode == nil || integNode.Tag == "!!null" || len(p.Integrations) > 0 {
		return nil
	}
	intFields, err := fieldsOf(integNode)
	if err != nil {
		return fmt.Errorf("integration: %w", err)
	}
	integ := work.DirectIntegration{Sync: -1}
	if len(p.DirectSyncs) > 0 {
		integ.Sync = 0
	}
	for _, item := range []struct {
		key string
		dst reflect.Value
	}{
		{"started_at", reflect.ValueOf(&integ.StartedAt).Elem()},
		{"result", reflect.ValueOf(&integ.Result).Elem()},
		{"invalidated_at", reflect.ValueOf(&integ.InvalidatedAt).Elem()},
	} {
		if node := intFields[item.key]; node != nil {
			if err := d.decodeValue(node, item.dst); err != nil {
				return fmt.Errorf("integration.%s: %w", item.key, err)
			}
		}
	}
	p.Integrations = []work.DirectIntegration{integ}
	return nil
}

// upgradeLegacyFormat3ReviewPhase preserves read compatibility with format-3
// review records written before RepairBudgetStop.ReviewerStep and
// AgentReviewStep.LimitDecision existed. Only absent YAML keys are backfilled;
// explicit null, negative, or malformed values still fail validation.
func upgradeLegacyFormat3ReviewPhase(fields map[string]*yaml.Node, phase *work.ReviewPhase) {
	for i := range phase.RepairBudgetStops {
		if yamlBudgetStopHasField(fields, i, "reviewer_step") {
			continue
		}
		stop := &phase.RepairBudgetStops[i]
		if h := phase.AgentHandoff; h != nil && !h.At.Before(stop.At) && h.ReviewerStep >= 0 && h.ReviewerStep < len(phase.Steps) {
			stop.ReviewerStep = h.ReviewerStep
			continue
		}
		stop.ReviewerStep = legacyBudgetStopReviewerStep(phase.Steps, stop.At)
	}
	h := phase.AgentHandoff
	if h == nil || h.ReviewerStep < 0 || h.ReviewerStep >= len(phase.Steps) {
		return
	}
	agent, ok := phase.Steps[h.ReviewerStep].(*work.AgentReviewStep)
	if !ok || agent == nil || agent.LimitDecision != nil {
		return
	}
	if !yamlStepHasField(fields, h.ReviewerStep, "limit_decision") {
		agent.LimitDecision = &work.LimitDecision{At: h.At, Route: work.LimitManual}
	}
}

func yamlBudgetStopHasField(phaseFields map[string]*yaml.Node, index int, key string) bool {
	stops := phaseFields["repair_budget_stops"]
	if stops == nil || stops.Kind != yaml.SequenceNode || index < 0 || index >= len(stops.Content) {
		return false
	}
	stopFields, err := fieldsOf(stops.Content[index])
	if err != nil {
		return false
	}
	return stopFields[key] != nil
}

func legacyBudgetStopReviewerStep(steps []work.ReviewStep, stopAt time.Time) int {
	if stopAt.IsZero() {
		return -1
	}
	for i := len(steps) - 1; i >= 0; i-- {
		agent, ok := steps[i].(*work.AgentReviewStep)
		if !ok || agent == nil || agent.ExecutionFailure != nil || len(agent.ReadOnlyFailures) > 0 {
			continue
		}
		exit, ok := agent.Execution.Process.(*work.ExitedProcess)
		if !ok || exit == nil || exit.Code == nil || *exit.Code < 0 || exit.At.After(stopAt) {
			continue
		}
		if agent.CheckoutVerifiedAt == nil || agent.CheckoutVerifiedAt.After(stopAt) {
			continue
		}
		if agent.Verdict != nil && agent.Verdict.Decision == work.VerdictSendBack && !agent.Verdict.At.After(stopAt) {
			return i
		}
	}
	return -1
}

func yamlStepHasField(phaseFields map[string]*yaml.Node, index int, key string) bool {
	steps := phaseFields["steps"]
	if steps == nil || steps.Kind != yaml.SequenceNode || index < 0 || index >= len(steps.Content) {
		return false
	}
	stepAlt, err := fieldsOf(steps.Content[index])
	if err != nil || stepAlt["value"] == nil {
		return false
	}
	stepFields, err := fieldsOf(stepAlt["value"])
	if err != nil {
		return false
	}
	return stepFields[key] != nil
}

func containsRequiredAddress(typeOf reflect.Type) bool {
	if len(requiredFields[typeOf]) != 0 {
		return true
	}
	if typeOf.Kind() != reflect.Struct {
		return false
	}
	for i := 0; i < typeOf.NumField(); i++ {
		field := typeOf.Field(i)
		if field.Type.Kind() == reflect.Struct && containsRequiredAddress(field.Type) {
			return true
		}
	}
	return false
}

func (d stateDecoder) decodeSlice(node *yaml.Node, into reflect.Value) error {
	if node.Kind != yaml.SequenceNode {
		return fmt.Errorf("expected a sequence for %s", into.Type())
	}
	into.Set(reflect.MakeSlice(into.Type(), len(node.Content), len(node.Content)))
	for i, child := range node.Content {
		if err := d.decodeValue(child, into.Index(i)); err != nil {
			return fmt.Errorf("element %d: %w", i, err)
		}
	}
	return nil
}

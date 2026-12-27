package cli

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/mattn/go-runewidth"
	"github.com/spf13/cobra"
)

type progressBlockKind uint8

const (
	progressBlockNone progressBlockKind = iota
	progressBlockTask
	progressBlockPhase
	progressBlockStep
	progressBlockContext
	progressBlockOutcome
)

type progressSpanStyle uint8

const (
	progressSpanPlain progressSpanStyle = iota
	progressSpanBold
	progressSpanDim
)

type progressTextSpan struct {
	text  string
	style progressSpanStyle
}

type progressStyle struct {
	enabled bool
}

func newProgressStyle(command *cobra.Command, terminal TerminalCapabilities, noColor bool) progressStyle {
	terminal = terminal.withDefaults()
	return progressStyle{
		enabled: !noColor && terminal.OutputIsTerminal(command.OutOrStdout()) && terminal.OutputIsTerminal(command.ErrOrStderr()),
	}
}

func (s progressStyle) bold(value string) string     { return s.color("1", value) }
func (s progressStyle) dim(value string) string      { return s.color("2", value) }
func (s progressStyle) red(value string) string      { return s.color("31", value) }
func (s progressStyle) green(value string) string    { return s.color("32", value) }
func (s progressStyle) amber(value string) string    { return s.color("33", value) }
func (s progressStyle) blue(value string) string     { return s.color("34", value) }
func (s progressStyle) blueBold(value string) string { return s.color("1;34", value) }

func (s progressStyle) color(code, value string) string {
	if !s.enabled || value == "" {
		return value
	}
	return "\x1b[" + code + "m" + value + "\x1b[0m"
}

// progressRenderer formats workflow progress transcripts onto stderr.
// It keeps presentational state only (block separation and step indentation),
// never workflow cursors or field deduplication state.
type progressRenderer struct {
	output    io.Writer
	terminal  TerminalCapabilities
	style     progressStyle
	logger    *slog.Logger
	lastBlock progressBlockKind
	inStep    bool
}

func newProgressRenderer(
	command *cobra.Command,
	terminal TerminalCapabilities,
	noColor bool,
	logger *slog.Logger,
) *progressRenderer {
	return &progressRenderer{
		output:   command.ErrOrStderr(),
		terminal: terminal.withDefaults(),
		style:    newProgressStyle(command, terminal, noColor),
		logger:   logger,
	}
}

func (r *progressRenderer) Task(task progress.Task) error {
	var buf strings.Builder
	if r.lastBlock != progressBlockNone {
		buf.WriteByte('\n')
	}
	spans := []progressTextSpan{{text: sanitizeSingleLine(task.ID), style: progressSpanBold}}
	if task.Title != "" {
		spans = append(spans,
			progressTextSpan{text: "  "},
			progressTextSpan{text: task.Title},
		)
	}
	r.writeWrappedSpans(&buf, "", "", "  ", spans)
	if _, err := io.WriteString(r.output, buf.String()); err != nil {
		return err
	}
	r.lastBlock = progressBlockTask
	r.inStep = false
	return nil
}

func (r *progressRenderer) Phase(phase progress.Phase) error {
	var buf strings.Builder
	if r.lastBlock != progressBlockNone {
		buf.WriteByte('\n')
	}
	title := phaseDisplayName(phase.Kind)
	if phase.Resumed {
		title += " · resumed"
	}
	r.writeStyledHeading(&buf, "◆ ", title, r.style.blueBold)
	if _, err := io.WriteString(r.output, buf.String()); err != nil {
		return err
	}
	r.lastBlock = progressBlockPhase
	r.inStep = false
	return nil
}

func (r *progressRenderer) Step(step progress.Step) error {
	var buf strings.Builder
	if r.lastBlock != progressBlockNone && r.lastBlock != progressBlockPhase {
		buf.WriteByte('\n')
	}
	r.writeStyledHeading(&buf, "  ◇ ", formatStepHeading(step), r.style.blue)
	if _, err := io.WriteString(r.output, buf.String()); err != nil {
		return err
	}
	r.lastBlock = progressBlockStep
	r.inStep = true
	return nil
}

func (r *progressRenderer) Context(fields ...progress.Field) error {
	if len(fields) == 0 {
		return nil
	}
	var buf strings.Builder
	inStep := r.inStep
	hadLeadingBlank := r.lastBlock == progressBlockOutcome || r.lastBlock == progressBlockTask
	if hadLeadingBlank {
		buf.WriteByte('\n')
	}
	for i, field := range fields {
		if field.PhaseLevel && inStep {
			if i > 0 || !hadLeadingBlank {
				buf.WriteByte('\n')
			}
			inStep = false
		}
		indent := "  "
		if inStep {
			indent = "    "
		}
		r.writeField(&buf, indent, field)
	}
	if _, err := io.WriteString(r.output, buf.String()); err != nil {
		return err
	}
	r.inStep = inStep
	r.lastBlock = progressBlockContext
	return nil
}

func (r *progressRenderer) Outcome(outcome progress.Outcome) {
	var buf strings.Builder
	if (outcome.PhaseLevel && r.inStep) || r.lastBlock == progressBlockContext || r.lastBlock == progressBlockTask {
		buf.WriteByte('\n')
	}
	indent := r.contentIndent()
	if outcome.PhaseLevel {
		indent = "  "
	}
	plainIcon, styledIcon := r.outcomeIcon(outcome.Kind)
	plainPrefix := indent + plainIcon
	styledPrefix := indent + styledIcon
	contPrefix := strings.Repeat(" ", runewidth.StringWidth(plainPrefix))

	spans := formatProgressSpans(outcome.Format, outcome.Args)
	if outcome.HasDuration {
		spans = append(spans, progressTextSpan{
			text:  " " + formatProgressDuration(outcome.Duration),
			style: progressSpanDim,
		})
	}
	r.writeWrappedSpans(&buf, plainPrefix, styledPrefix, contPrefix, spans)
	for _, detail := range outcome.Details {
		r.writeField(&buf, indent+"  ", detail)
	}
	if _, err := io.WriteString(r.output, buf.String()); err != nil {
		if r.logger != nil {
			r.logger.Warn("write workflow progress outcome failed",
				slog.String("component", "cli"),
				slog.Any("error", err),
			)
		}
		return
	}
	if outcome.PhaseLevel {
		r.inStep = false
	}
	r.lastBlock = progressBlockOutcome
}

func (r *progressRenderer) width() int {
	width, _ := r.terminal.OutputWidth(r.output)
	return width
}

func (r *progressRenderer) contentIndent() string {
	if r.inStep {
		return "    "
	}
	return "  "
}

func (r *progressRenderer) writeStyledHeading(buf *strings.Builder, prefix, text string, paint func(string) string) {
	contPrefix := strings.Repeat(" ", runewidth.StringWidth(prefix))
	width := r.width()
	contentWidth := maxContentWidth(width, runewidth.StringWidth(prefix))
	lines := wrapProgressSpans([]progressTextSpan{{text: text}}, contentWidth, contentWidth)
	for i, line := range lines {
		linePrefix := contPrefix
		if i == 0 {
			linePrefix = prefix
		}
		buf.WriteString(paint(linePrefix + joinPlainSpans(line)))
		buf.WriteByte('\n')
	}
}

func (r *progressRenderer) writeField(buf *strings.Builder, indent string, field progress.Field) {
	r.writeFieldLine(buf, indent, field)
	for _, detail := range field.Details {
		r.writeField(buf, indent+"  ", detail)
	}
}

func (r *progressRenderer) writeFieldLine(buf *strings.Builder, indent string, field progress.Field) {
	spans := formatProgressSpans(field.Format, field.Args)
	if field.Kind == progress.FieldDisclosure {
		plainPrefix := indent + "! "
		styledPrefix := indent + r.style.amber("! ")
		contPrefix := strings.Repeat(" ", runewidth.StringWidth(plainPrefix))
		r.writeWrappedSpans(buf, plainPrefix, styledPrefix, contPrefix, spans)
		return
	}
	label := sanitizeSingleLine(field.Label)
	if label == "" {
		r.writeWrappedSpans(buf, indent, indent, indent, spans)
		return
	}
	plainPrefix := indent + label + ": "
	styledPrefix := indent + r.style.blue(label+": ")
	contPrefix := indent + "  "
	width := r.width()
	if width > 0 && width-runewidth.StringWidth(plainPrefix) < 8 {
		buf.WriteString(indent)
		buf.WriteString(r.style.blue(label + ":"))
		buf.WriteByte('\n')
		r.writeWrappedSpans(buf, contPrefix, contPrefix, contPrefix, spans)
		return
	}
	r.writeWrappedSpans(buf, plainPrefix, styledPrefix, contPrefix, spans)
}

func (r *progressRenderer) writeWrappedSpans(
	buf *strings.Builder,
	plainFirstPrefix, styledFirstPrefix, contPrefix string,
	spans []progressTextSpan,
) {
	width := r.width()
	firstWidth := maxContentWidth(width, runewidth.StringWidth(plainFirstPrefix))
	contWidth := maxContentWidth(width, runewidth.StringWidth(contPrefix))
	lines := wrapProgressSpans(spans, firstWidth, contWidth)
	for i, line := range lines {
		if i == 0 {
			buf.WriteString(styledFirstPrefix)
		} else {
			buf.WriteString(contPrefix)
		}
		buf.WriteString(r.renderSpans(line))
		buf.WriteByte('\n')
	}
}

func (r *progressRenderer) renderSpans(spans []progressTextSpan) string {
	var b strings.Builder
	for _, span := range spans {
		switch span.style {
		case progressSpanBold:
			b.WriteString(r.style.bold(span.text))
		case progressSpanDim:
			b.WriteString(r.style.dim(span.text))
		default:
			b.WriteString(span.text)
		}
	}
	return b.String()
}

func (r *progressRenderer) outcomeIcon(kind progress.OutcomeKind) (plain, styled string) {
	switch kind {
	case progress.OutcomeSuccess:
		return "✓ ", r.style.green("✓ ")
	case progress.OutcomeFailure:
		return "✗ ", r.style.red("✗ ")
	case progress.OutcomeWarning:
		return "! ", r.style.amber("! ")
	case progress.OutcomeSendBack:
		return "↩ ", r.style.amber("↩ ")
	case progress.OutcomePaused:
		return "⏸ ", r.style.amber("⏸ ")
	default:
		return "", ""
	}
}

func phaseDisplayName(kind progress.PhaseKind) string {
	switch kind {
	case progress.PhasePreparation:
		return "PREPARATION"
	case progress.PhaseImplementation:
		return "IMPLEMENTATION"
	case progress.PhaseReview:
		return "REVIEW"
	case progress.PhasePublication:
		return "PUBLICATION"
	case progress.PhaseExternalReview:
		return "EXTERNAL REVIEW"
	case progress.PhaseFinalization:
		return "FINALIZATION"
	default:
		return strings.ToUpper(strings.ReplaceAll(sanitizeSingleLine(string(kind)), "_", " "))
	}
}

func stepKindDisplayName(kind work.ReviewStepKind) string {
	switch kind {
	case work.ReviewCheck:
		return "check"
	case work.ReviewAgent:
		return "agent review"
	case work.ReviewManual:
		return "manual"
	default:
		return strings.ReplaceAll(sanitizeSingleLine(string(kind)), "_", " ")
	}
}

func formatStepHeading(step progress.Step) string {
	parts := make([]string, 0, 5)
	if step.Position > 0 && step.Total > 0 {
		parts = append(parts, fmt.Sprintf("%d/%d", step.Position, step.Total))
	}
	if name := sanitizeSingleLine(step.Name); name != "" {
		parts = append(parts, name)
	}
	if kind := stepKindDisplayName(step.Kind); kind != "" {
		parts = append(parts, kind)
	}
	if reviewer := sanitizeSingleLine(step.Reviewer); reviewer != "" {
		parts = append(parts, reviewer)
	}
	if step.Attempt > 1 {
		parts = append(parts, fmt.Sprintf("attempt %d", step.Attempt))
	}
	return strings.Join(parts, " · ")
}

func formatProgressDuration(d time.Duration) string {
	if d < time.Second {
		return "(<1s)"
	}
	totalSeconds := int64(d / time.Second)
	hours := totalSeconds / 3600
	minutes := (totalSeconds % 3600) / 60
	seconds := totalSeconds % 60
	if hours > 0 {
		return fmt.Sprintf("(%dh %02dm %02ds)", hours, minutes, seconds)
	}
	if minutes > 0 {
		return fmt.Sprintf("(%dm %02ds)", minutes, seconds)
	}
	return fmt.Sprintf("(%ds)", seconds)
}

func maxContentWidth(totalWidth, prefixWidth int) int {
	if totalWidth <= 0 {
		return 0
	}
	remaining := totalWidth - prefixWidth
	if remaining < 1 {
		return 1
	}
	return remaining
}

func sanitizeSingleLine(value string) string {
	cleaned := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(value)
	return expandTailTabs(sanitizeTailText(cleaned))
}

func joinPlainSpans(spans []progressTextSpan) string {
	var b strings.Builder
	for _, span := range spans {
		b.WriteString(span.text)
	}
	return b.String()
}

// formatProgressSpans splits a Go fmt template into literal and emphasized
// parameter spans so styling can highlight dynamic values without scanning
// already-formatted sentences.
func formatProgressSpans(format string, args []any) []progressTextSpan {
	if len(args) == 0 && !strings.Contains(format, "%%") {
		return []progressTextSpan{{text: format}}
	}
	var spans []progressTextSpan
	var literal strings.Builder
	flushLiteral := func() {
		if literal.Len() == 0 {
			return
		}
		spans = append(spans, progressTextSpan{text: literal.String()})
		literal.Reset()
	}

	argIdx := 0
	for i := 0; i < len(format); {
		if format[i] != '%' {
			literal.WriteByte(format[i])
			i++
			continue
		}
		end, consumed, escaped, valid := scanProgressFormatVerb(format, i)
		if escaped {
			literal.WriteByte('%')
			i = end
			continue
		}
		if !valid || argIdx+consumed > len(args) {
			literal.WriteString(format[i:end])
			i = end
			continue
		}
		flushLiteral()
		formatted := fmt.Sprintf(format[i:end], args[argIdx:argIdx+consumed]...)
		spans = append(spans, progressTextSpan{text: formatted, style: progressSpanBold})
		argIdx += consumed
		i = end
	}
	if argIdx < len(args) {
		flushLiteral()
		spans = append(spans, progressTextSpan{text: fmt.Sprint(args[argIdx:]...), style: progressSpanBold})
	} else {
		flushLiteral()
	}
	return spans
}

func scanProgressFormatVerb(format string, start int) (end, consumed int, escaped, valid bool) {
	i := start + 1
	if i >= len(format) {
		return len(format), 0, false, false
	}
	if format[i] == '%' {
		return i + 1, 0, true, true
	}
	for i < len(format) && strings.IndexByte("+-# 0", format[i]) >= 0 {
		i++
	}
	extra := 0
	i, extra = scanFormatWidthOrPrecision(format, i, extra)
	if i < len(format) && format[i] == '.' {
		i, extra = scanFormatWidthOrPrecision(format, i+1, extra)
	}
	if i < len(format) && isASCIIAlpha(format[i]) {
		return i + 1, 1 + extra, false, true
	}
	return i, 0, false, false
}

func scanFormatWidthOrPrecision(format string, i, extra int) (int, int) {
	if i < len(format) && format[i] == '*' {
		return i + 1, extra + 1
	}
	for i < len(format) && format[i] >= '0' && format[i] <= '9' {
		i++
	}
	return i, extra
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// wrapProgressSpans sanitizes control sequences, expands tabs, and wraps styled
// spans by terminal display width without truncating any identifier runes.
func wrapProgressSpans(spans []progressTextSpan, firstWidth, contWidth int) [][]progressTextSpan {
	var lines [][]progressTextSpan
	var current []progressTextSpan
	cells := 0
	limit := firstWidth

	flush := func() {
		lines = append(lines, current)
		current = nil
		cells = 0
		limit = contWidth
	}
	appendRune := func(r rune, style progressSpanStyle) {
		size := runewidth.RuneWidth(r)
		if limit > 0 && cells+size > limit && cells > 0 {
			flush()
		}
		if n := len(current); n > 0 && current[n-1].style == style {
			current[n-1].text += string(r)
		} else {
			current = append(current, progressTextSpan{text: string(r), style: style})
		}
		cells += size
	}

	for _, span := range spans {
		parts := strings.Split(span.text, "\n")
		for idx, rawPart := range parts {
			if idx > 0 {
				flush()
			}
			for _, r := range sanitizeTailText(rawPart) {
				if r != '\t' {
					appendRune(r, span.style)
					continue
				}
				spaces := tailTabWidth - cells%tailTabWidth
				for range spaces {
					appendRune(' ', span.style)
				}
			}
		}
	}
	lines = append(lines, current)
	return lines
}

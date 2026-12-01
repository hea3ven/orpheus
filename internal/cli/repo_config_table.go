package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/mattn/go-runewidth"
)

func displayRepoConfigValue(value any) string {
	switch value := value.(type) {
	case nil:
		return "(not set)"
	case repoSummaryGuidance:
		return value.Style + "\n" + value.Instructions
	default:
		return fmt.Sprint(value)
	}
}

func renderRepoConfigText(output io.Writer, terminal TerminalCapabilities, single bool, settings []repoConfigSetting) error {
	width, ok := terminal.withDefaults().OutputWidth(output)
	if !ok || width <= 0 {
		width = 120
	}
	if single {
		return renderRepoConfigDetail(output, width, settings[0])
	}
	return renderRepoConfigTable(output, width, settings)
}

func renderRepoConfigDetail(output io.Writer, width int, setting repoConfigSetting) error {
	var out strings.Builder
	out.WriteString(strings.Join(wrapRepoConfigText(setting.Name, width), "\n") + "\n")
	for _, field := range []struct{ label, value string }{
		{"Stored", displayRepoConfigValue(setting.Stored)},
		{"Effective", displayRepoConfigValue(setting.Effective)},
		{"Origin", setting.Origin},
		{"Description", setting.Description},
	} {
		out.WriteString(strings.Join(wrapRepoConfigText(field.label+": "+field.value, width), "\n") + "\n")
	}
	_, err := io.WriteString(output, out.String())
	return err
}

// Keep the table even when the terminal is narrower than four two-cell columns.
func renderRepoConfigTable(output io.Writer, width int, settings []repoConfigSetting) error {
	width = max(width, 14)
	rows := make([][]string, 0, len(settings))
	for _, setting := range settings {
		rows = append(rows, []string{setting.Name, displayRepoConfigValue(setting.Stored), displayRepoConfigValue(setting.Effective), setting.Origin})
	}
	headers := []string{"CONFIG", "STORED", "EFFECTIVE", "ORIGIN"}
	widths := repoConfigColumnWidths(width, rows)
	inlineDescription := len(widths) > len(headers)
	if inlineDescription {
		headers = append(headers, "DESCRIPTION")
	}
	if err := renderWrappedRepoConfigRow(output, headers, widths); err != nil {
		return err
	}
	for i, row := range rows {
		description := settings[i].Description
		if inlineDescription {
			row = append(row, description)
		}
		if err := renderWrappedRepoConfigRow(output, row, widths); err != nil {
			return err
		}
		if !inlineDescription {
			if _, err := io.WriteString(output, strings.Join(wrapRepoConfigText(description, width), "\n")+"\n\n"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Wrap value columns rather than making room for the longest template or guidance.
// Give descriptions their own column only when it has room for prose.
func repoConfigColumnWidths(width int, rows [][]string) []int {
	const (
		gapWidth         = 2
		descriptionWidth = 30
	)
	widths := []int{6, 6, 9, 6}
	limits := []int{36, 18, 24, 10}
	for _, row := range rows {
		for col, value := range row {
			for _, line := range wrapRepoConfigText(value, 0) {
				widths[col] = min(limits[col], max(widths[col], displayWidth(line)))
			}
		}
	}
	available := width - gapWidth*(len(widths)-1)
	for _, colWidth := range widths {
		available -= colWidth
	}
	if available >= gapWidth+descriptionWidth {
		return append(widths, available-gapWidth)
	}
	for available < 0 {
		// Shrink the widest column first. Every column remains present.
		widths[slices.Index(widths, slices.Max(widths))]--
		available++
	}
	return widths
}

func renderWrappedRepoConfigRow(output io.Writer, row []string, widths []int) error {
	columns := make([][]string, len(row))
	height := 1
	for col, value := range row {
		columns[col] = wrapRepoConfigText(value, widths[col])
		height = max(height, len(columns[col]))
	}
	cells := make([]string, len(row))
	for i := range height {
		clear(cells)
		for col, lines := range columns {
			if i < len(lines) {
				cells[col] = lines[i]
			}
		}
		last := len(widths) - 1
		for last > 0 && cells[last] == "" {
			last--
		}
		if err := renderTableRow(output, cells[:last+1], widths[:last+1]); err != nil {
			return err
		}
	}
	return nil
}

// Wrap at word boundaries where possible, retaining explicit line breaks and
// hard-wrapping long identifiers without losing their text or splitting graphemes.
func wrapRepoConfigText(value string, width int) []string {
	var lines []string
	for _, paragraph := range strings.Split(value, "\n") {
		paragraph = expandTailTabs(sanitizeTailText(paragraph))
		for width > 0 {
			prefix := runewidth.Truncate(paragraph, width, "")
			if prefix == "" || len(prefix) == len(paragraph) {
				break
			}
			cut := len(prefix)
			if paragraph[cut] != ' ' {
				if space := strings.LastIndexByte(prefix, ' '); space > 0 && strings.TrimSpace(prefix[:space]) != "" {
					cut = space
				}
			}
			lines = append(lines, paragraph[:cut])
			paragraph = strings.TrimLeft(paragraph[cut:], " ")
		}
		lines = append(lines, paragraph)
	}
	return lines
}

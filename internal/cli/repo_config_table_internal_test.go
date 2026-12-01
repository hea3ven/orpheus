package cli

import (
	"io"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepoConfigTableKeepsAlignedValuesAndCompleteDescriptionsAcrossWidths(t *testing.T) {
	const description = "Shows the complete instructions agents follow when writing the commit subject."
	const guidance = "Start with 日本語 and cover the outcome.\n\nThen explain why the change matters."
	settings := []repoConfigSetting{
		{Name: "summary-guidance", Stored: guidance, Effective: repoSummaryGuidance{Style: "custom", Instructions: guidance}, Origin: "repository", Description: description},
		{Name: "pr-draft", Effective: false, Origin: "global", Description: "Controls draft pull requests."},
	}
	for _, tc := range []struct {
		name        string
		width       int
		description bool
	}{
		{"wide", 128, true},
		{"narrow", 60, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output strings.Builder
			require.NoError(t, renderRepoConfigTable(&output, tc.width, settings))
			lines := strings.Split(output.String(), "\n")
			assertRepoConfigWidth(t, lines, tc.width)
			header := lines[0]
			wantHeaders := []string{"CONFIG", "STORED", "EFFECTIVE", "ORIGIN"}
			if tc.description {
				wantHeaders = append(wantHeaders, "DESCRIPTION")
			}
			require.Equal(t, wantHeaders, strings.Fields(header))
			starts := make([]int, 0, len(wantHeaders))
			for _, label := range wantHeaders {
				starts = append(starts, strings.Index(header, label))
			}
			draft := 1
			for draft < len(lines) && !strings.HasPrefix(lines[draft], "pr-draft ") {
				draft++
			}
			require.Less(t, draft, len(lines), "missing pr-draft row")
			row := lines[1:draft]
			originEnd := tc.width
			if tc.description {
				originEnd = starts[4]
				assert.Equal(t, description, repoConfigTestColumn(row, starts[4], tc.width))
			} else {
				var descriptionRow int
				for i, line := range row {
					if strings.HasPrefix(line, "Shows the complete instructions") {
						descriptionRow = i
						break
					}
				}
				require.Positive(t, descriptionRow, "description should follow the table cells at full width")
				assert.Equal(t, description, strings.Join(strings.Fields(strings.Join(row[descriptionRow:], "\n")), " "))
				row = row[:descriptionRow]
			}
			assert.Equal(t, "summary-guidance", strings.ReplaceAll(repoConfigTestColumn(row, starts[0], starts[1]), " ", ""))
			assert.Equal(t, strings.Join(strings.Fields(guidance), " "), repoConfigTestColumn(row, starts[1], starts[2]))
			assert.Equal(t, "custom "+strings.Join(strings.Fields(guidance), " "), repoConfigTestColumn(row, starts[2], starts[3]))
			assert.Equal(t, "repository", repoConfigTestColumn(row[:1], starts[3], originEnd))
			assert.Equal(t, "(not set)", repoConfigTestColumn(lines[draft:draft+1], starts[1], starts[2]))
			assert.Equal(t, "false", repoConfigTestColumn(lines[draft:draft+1], starts[2], starts[3]))
			assert.Equal(t, "global", repoConfigTestColumn(lines[draft:draft+1], starts[3], originEnd))
		})
	}
}

func TestRepoConfigDetailWrapsLongGuidanceWithoutLosingText(t *testing.T) {
	const width = 32
	identifier := strings.Repeat("界", 40) + "e\u0301"
	instructions := "Use this identifier:\n" + identifier + "\n\nThen describe the outcome."
	setting := repoConfigSetting{
		Name: "summary-guidance", Effective: repoSummaryGuidance{Style: "custom", Instructions: instructions},
		Description: "Instructs agents how to write the commit subject.", Origin: "global",
	}
	terminal := TerminalCapabilities{OutputWidth: func(io.Writer) (int, bool) { return width, true }}
	var output strings.Builder
	require.NoError(t, renderRepoConfigText(&output, terminal, true, []repoConfigSetting{setting}))
	lines := strings.Split(output.String(), "\n")
	assertRepoConfigWidth(t, lines, width)
	assert.Contains(t, output.String(), "Effective: custom\nUse this identifier:\n")
	assert.Contains(t, output.String(), "e\u0301\n\nThen describe the outcome.")
	assert.Contains(t, strings.Join(lines, ""), identifier, "long identifier was broken or truncated")
	assert.Contains(t, strings.Join(strings.Fields(output.String()), " "), "Description: Instructs agents how to write the commit subject.")
}

func assertRepoConfigWidth(t *testing.T, lines []string, width int) {
	t.Helper()
	for _, line := range lines {
		assert.LessOrEqual(t, runewidth.StringWidth(line), width, "line: %q", line)
	}
}

func repoConfigTestColumn(lines []string, start, end int) string {
	var column strings.Builder
	for _, line := range lines {
		cell := 0
		for _, r := range line {
			if cell >= end {
				break
			}
			if cell >= start {
				column.WriteRune(r)
			}
			cell += runewidth.RuneWidth(r)
		}
		column.WriteByte(' ')
	}
	return strings.Join(strings.Fields(column.String()), " ")
}

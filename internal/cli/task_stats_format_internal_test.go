package cli

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstats"
)

func TestTaskStatsCohortPresentationDistinguishesUnknownKnownAndZero(t *testing.T) {
	for _, test := range []struct {
		name                 string
		known, samples       int
		hasTotal             bool
		tokens, cost         int64
		wantTokens, wantCost string
	}{
		{"partial", 0, 1, true, 150, 625, "150", "$0.000625"},
		{"unknown", 0, 1, false, 0, 0, "-", "-"},
		{"known zero", 1, 1, true, 0, 0, "0", "$0.000000"},
		{"partial zero", 0, 1, true, 0, 0, "0", "$0.000000"},
	} {
		t.Run(test.name, func(t *testing.T) {
			gotTokens := formatTaskStatsTotalTokens(taskstats.IntCohort{Known: test.known, Samples: test.samples, HasTotal: test.hasTotal, Total: int(test.tokens)})
			gotCost := formatTaskStatsTotalCost(taskstats.CostCohort{Known: test.known, Samples: test.samples, HasTotal: test.hasTotal, TotalMicroUSD: test.cost})
			if gotTokens != test.wantTokens || gotCost != test.wantCost {
				t.Fatalf("tokens/cost = %q / %q, want %q / %q", gotTokens, gotCost, test.wantTokens, test.wantCost)
			}
		})
	}
}

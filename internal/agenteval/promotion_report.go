package agenteval

import (
	"fmt"
	"strings"
)

func (d *decision) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Prompt promotion\n\n**%s** · %s · %d tasks × %d repetitions\n\n", d.Outcome, d.Nominee, d.Tasks, d.Repetitions)
	if len(d.Comparisons) == 0 {
		fmt.Fprintf(&b, "The comparison stopped before scoring. The incumbent stays selected.\n\n%s\n\nReported cost $%.4f. [Partial report](report.html)\n", strings.Join(d.Reasons, "\n"), d.Cost)
		return b.String()
	}
	fmt.Fprintf(&b, "Original workflows passed %d/%d. Proposed workflows passed %d/%d.\n\n", d.Original, len(d.Comparisons), d.Proposed, len(d.Comparisons))
	b.WriteString("| Paired result | Estimate | 95% task bootstrap interval |\n|---|---:|---:|\n")
	row := func(label string, x interval) {
		fmt.Fprintf(&b, "| %s | %+.2f pp | %+.2f to %+.2f pp |\n", label, 100*x.Estimate, 100*x.Lower, 100*x.Upper)
	}
	row("Net wins", d.Advantage)
	row("Workflow completion change", d.Completion)
	row("Visual contribution", d.Visual)
	b.WriteString("\nA completed workflow beats a failed one. Two failures tie. When both pass, the judges split one vote equally. Net wins are proposed wins minus original wins as a share of all pairs. The lower confidence bound must exceed +5 percentage points.\n\n")
	b.WriteString("| Visual judge | Original | Proposed | Ties |\n|---|---:|---:|---:|\n")
	for _, j := range d.Judges {
		fmt.Fprintf(&b, "| %s | %d | %d | %d |\n", j.Family, j.Original, j.Proposed, j.Ties)
	}
	b.WriteString("\n| Task | Original completed | Proposed completed | Net wins |\n|---|---:|---:|---:|\n")
	for start := 0; start < len(d.Comparisons); start += d.Repetitions {
		original, proposed, net := 0, 0, 0.0
		for _, trial := range d.Comparisons[start : start+d.Repetitions] {
			if trial.Original {
				original++
			}
			if trial.Proposed {
				proposed++
			}
			net += trial.Advantage
		}
		fmt.Fprintf(&b, "| %s | %d/%d | %d/%d | %+.1f pp |\n", d.Comparisons[start].Case, original, d.Repetitions, proposed, d.Repetitions, 100*net/float64(d.Repetitions))
	}
	if len(d.Reasons) > 0 {
		b.WriteString("\n## Why the incumbent stayed selected\n\n")
		for _, reason := range d.Reasons {
			fmt.Fprintf(&b, "- %s\n", reason)
		}
	}
	fmt.Fprintf(&b, "\nReported cost $%.4f. [Browser report](report.html) · [Frozen plan](plan.json) · [Paired outcomes and judge reasons](decision.json)\n", d.Cost)
	return b.String()
}

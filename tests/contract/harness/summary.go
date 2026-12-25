package harness

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Since returns the results of tests that started at or after a point in time.
// The older ones are left over from other runs.
func Since(results []Result, start time.Time) []Result {
	return slices.DeleteFunc(slices.Clone(results), func(r Result) bool { return r.StartedAt.Before(start) })
}

// Summary describes the results as Markdown. ok is false when a deviation has no
// disposition, or, with requireAll, when a test of the gate has no result.
func Summary(w io.Writer, results []Result, requireAll bool) (ok bool, err error) {
	ok = true
	var b strings.Builder
	b.WriteString("# Gateway contract tests\n\n")
	if len(results) > 0 {
		pin := results[0].Bifrost
		fmt.Fprintf(&b, "Bifrost %s, image digest `%s`.\n\n", pin.Version, pin.Digest)
		for _, name := range []string{"pricing.json", "model-parameters.json"} {
			fmt.Fprintf(&b, "- `%s` SHA-256 `%s`\n", name, pin.Datasheets[name])
		}
		b.WriteString("\n")
	}
	b.WriteString("| Test | Group | Title | Outcome | Checks | Seconds |\n|---|---|---|---|---|---|\n")
	for _, test := range Gate {
		i := slices.IndexFunc(results, func(r Result) bool { return r.Test == test.ID })
		if i < 0 {
			fmt.Fprintf(&b, "| %s | %s | %s | not run | | |\n", test.ID, test.Group, cell(test.Title))
			ok = ok && !requireAll
			continue
		}
		r := results[i]
		if !equalJSON(r.Bifrost, results[0].Bifrost) {
			return false, fmt.Errorf("%s and %s were recorded with different pins: run the suite again", r.Test, results[0].Test)
		}
		outcome := string(r.Outcome)
		if r.Outcome != Pass {
			if outcome = "**" + outcome + "**"; r.Dispositioned {
				outcome += ", dispositioned"
			} else {
				ok = false
			}
		}
		passed := 0
		for _, c := range r.Checks {
			if c.Outcome == Pass || c.Outcome == Observed {
				passed++
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %d of %d | %.1f |\n", r.Test, r.Group, cell(r.Title), outcome, passed, len(r.Checks), r.Seconds)
	}

	section(&b, results, "Deviations and undecided checks", "| Test | Check | Outcome | Expected | Observed | Consequence |\n|---|---|---|---|---|---|\n",
		func(r Result) (rows []string) {
			if r.Outcome != Pass && r.Reason != "" && !slices.ContainsFunc(r.Checks, func(c Check) bool { return c.Name == r.Reason }) {
				rows = append(rows, fmt.Sprintf("| %s | | %s | | %s | |", r.Test, r.Outcome, cell(r.Reason)))
			}
			for _, c := range r.Checks {
				if c.Outcome == Fail || c.Outcome == Inconclusive {
					consequence := c.Consequence
					if !c.Dispositioned {
						consequence = "**none recorded**"
					}
					rows = append(rows, fmt.Sprintf("| %s | %s | %s | %s | %s | %s |", r.Test, cell(c.Name), c.Outcome,
						cell(compact(c.Expected)), cell(compact(c.Observed)), cell(consequence)))
				}
			}
			return rows
		})
	section(&b, results, "Established behaviour", "| Test | What | Observed |\n|---|---|---|\n",
		func(r Result) (rows []string) {
			for _, c := range r.Checks {
				if c.Outcome == Observed {
					rows = append(rows, fmt.Sprintf("| %s | %s | %s |", r.Test, cell(c.Name), cell(compact(c.Observed))))
				}
			}
			return rows
		})
	section(&b, results, "Measurements", "| Test | What | Value |\n|---|---|---|\n",
		func(r Result) (rows []string) {
			for _, m := range r.Measurements {
				rows = append(rows, fmt.Sprintf("| %s | %s | %g %s |", r.Test, cell(m.Name), m.Value, m.Unit))
			}
			return rows
		})
	_, err = io.WriteString(w, b.String())
	return ok, err
}

func section(b *strings.Builder, results []Result, title, header string, rows func(Result) []string) {
	var all []string
	for _, r := range results {
		all = append(all, rows(r)...)
	}
	if len(all) > 0 {
		fmt.Fprintf(b, "\n## %s\n\n%s%s\n", title, header, strings.Join(all, "\n"))
	}
}

// cell makes text safe for a table cell.
func cell(text string) string {
	return strings.NewReplacer("|", "\\|", "\r", "", "\n", "<br>").Replace(text)
}

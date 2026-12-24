package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Outcome is the result of a test or of one of its checks.
type Outcome string

// The outcomes. Observed belongs to checks only.
const (
	Pass         Outcome = "pass"
	Fail         Outcome = "fail"
	Inconclusive Outcome = "inconclusive"
	Observed     Outcome = "observed" // A recorded fact without an expectation.
)

// Check is one named part of a test.
type Check struct {
	Name     string  `json:"name"`
	Outcome  Outcome `json:"outcome"`
	Control  bool    `json:"control,omitempty"` // Shows that the test is able to fail.
	Expected any     `json:"expected,omitempty"`
	Observed any     `json:"observed"`
	// Dispositioned says that the deviation is listed in dispositions.json.
	Dispositioned bool   `json:"dispositioned,omitempty"`
	Consequence   string `json:"consequence,omitempty"`
}

// Measurement is a measured value.
type Measurement struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// Result is the record of one contract test: tests/results/contract/<id>.json.
type Result struct {
	Test    string  `json:"test"`
	Group   string  `json:"group"`
	Title   string  `json:"title"`
	Outcome Outcome `json:"outcome"`
	// Dispositioned says that every deviation of this test is a recorded one.
	Dispositioned bool          `json:"dispositioned,omitempty"`
	Reason        string        `json:"reason,omitempty"`
	Bifrost       Pin           `json:"bifrost"`
	StartedAt     time.Time     `json:"started_at"`
	Seconds       float64       `json:"seconds"`
	Checks        []Check       `json:"checks"`
	Measurements  []Measurement `json:"measurements"`
}

// Disposition accepts one known deviation from the design. The deviation still
// counts as a failure in the result; the Go test passes only while the gateway
// deviates in exactly the recorded way.
type Disposition struct {
	Check string `json:"check"`
	// Outcome is "fail" or "inconclusive".
	Outcome  Outcome `json:"outcome"`
	Observed any     `json:"observed"`
	// Consequence is what the deviation changes in the design.
	Consequence string `json:"consequence"`
	// Basis is "predefined" for a consequence of ARCHITECTURE.md B.3, otherwise
	// "proposed": the owner has not approved it yet.
	Basis string `json:"basis"`
}

func loadDispositions(path string) (map[string][]Disposition, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: a fixed file of this repository.
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var all map[string][]Disposition
	if err := dec.Decode(&all); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for id, list := range all {
		if _, err := gateTest(id); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		seen := map[string]bool{}
		for _, d := range list {
			switch {
			case d.Check == "" || d.Consequence == "" || d.Observed == nil:
				err = errors.New("check, observed and consequence are mandatory")
			case d.Outcome != Fail && d.Outcome != Inconclusive:
				err = fmt.Errorf("outcome %q is not fail or inconclusive", d.Outcome)
			case d.Basis != "predefined" && d.Basis != "proposed":
				err = fmt.Errorf("basis %q is not predefined or proposed", d.Basis)
			case seen[d.Check]:
				err = errors.New("listed twice")
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %s %q: %w", path, id, d.Check, err)
			}
			seen[d.Check] = true
		}
	}
	return all, nil
}

// Recorder collects the checks of one contract test and writes its result.
// Its methods may be called from parallel subtests.
type Recorder struct {
	t            testing.TB
	dir          string
	dispositions map[string]Disposition

	mu       sync.Mutex
	result   Result
	reported bool // A check made the test fail.
}

// Record starts the record of a contract test. Call it first in the test: the
// result is written when the test and its cleanups are over. Until then the file
// says "inconclusive", so that a test that is cut off leaves no wrong outcome.
func Record(t testing.TB, id string) *Recorder {
	t.Helper()
	return newRecorder(t, id, current.pin, current.dispositions[id], ResultsDir())
}

func newRecorder(t testing.TB, id string, pin Pin, dispositions []Disposition, dir string) *Recorder {
	t.Helper()
	test, err := gateTest(id)
	if err != nil {
		t.Fatal(err)
	}
	r := &Recorder{
		t: t, dir: dir, dispositions: map[string]Disposition{},
		result: Result{
			Test: test.ID, Group: test.Group, Title: test.Title, Bifrost: pin,
			Outcome: Inconclusive, Reason: "the test did not finish",
			StartedAt: time.Now().UTC(), Checks: []Check{}, Measurements: []Measurement{},
		},
	}
	for _, d := range dispositions {
		r.dispositions[d.Check] = d
	}
	if err := r.write(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.finish)
	return r
}

// Expect records whether the gateway behaves as the design needs. The observed
// value must be the same in every run: no ids, no times. A disposition is
// compared with it.
func (r *Recorder) Expect(name string, ok bool, expected string, observed any) bool {
	r.t.Helper()
	return r.expect(name, ok, expected, observed)
}

// Equal is Expect for a value that must be equal to want, compared as JSON.
func (r *Recorder) Equal(name string, want, observed any) bool {
	r.t.Helper()
	return r.expect(name, equalJSON(want, observed), want, observed)
}

func (r *Recorder) expect(name string, ok bool, expected, observed any) bool {
	r.t.Helper()
	outcome := Pass
	if !ok {
		outcome = Fail
	}
	r.add(Check{Name: name, Outcome: outcome, Expected: expected, Observed: observed})
	return ok
}

// Observe records behaviour that the test establishes and on which the design
// does not rely in one way or the other.
func (r *Recorder) Observe(name string, observed any) {
	r.t.Helper()
	r.add(Check{Name: name, Outcome: Observed, Observed: observed})
}

// Control records that the expectation is able to fail: under a changed
// configuration or request, the opposite was seen. A failed control makes the
// test inconclusive and cannot be dispositioned.
func (r *Recorder) Control(name string, ok bool, expected string, observed any) {
	r.t.Helper()
	outcome := Pass
	if !ok {
		outcome = Inconclusive
	}
	r.add(Check{Name: name, Outcome: outcome, Control: true, Expected: expected, Observed: observed})
}

// Inconclusive records an expectation that could not be decided, and why. It
// counts as a failure of the gate.
func (r *Recorder) Inconclusive(name, expected, reason string) {
	r.t.Helper()
	r.add(Check{Name: name, Outcome: Inconclusive, Expected: expected, Observed: reason})
}

// Measure records a value with its unit, for example 12.5 "ms".
func (r *Recorder) Measure(name string, value float64, unit string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.result.Measurements = append(r.result.Measurements, Measurement{name, value, unit})
}

// MeasureDuration records a duration in milliseconds.
func (r *Recorder) MeasureDuration(name string, d time.Duration) {
	r.Measure(name, float64(d.Round(100*time.Microsecond).Microseconds())/1000, "ms")
}

func (r *Recorder) add(c Check) {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, other := range r.result.Checks {
		if other.Name == c.Name {
			r.reported = true
			r.t.Errorf("the check %q is recorded twice", c.Name)
		}
	}
	if c.Outcome == Fail || c.Outcome == Inconclusive {
		known, listed := r.dispositions[c.Name]
		if listed && !c.Control && known.Outcome == c.Outcome && equalJSON(known.Observed, c.Observed) {
			c.Dispositioned, c.Consequence = true, known.Consequence
			r.t.Logf("%s %s: %s, as dispositioned: %s", r.result.Test, c.Name, c.Outcome, compact(c.Observed))
		} else {
			r.reported = true
			r.t.Errorf("%s %s: %s\n  expected: %s\n  observed: %s", r.result.Test, c.Name, c.Outcome, compact(c.Expected), compact(c.Observed))
			if listed {
				r.t.Errorf("  the recorded disposition is for: %s %s", known.Outcome, compact(known.Observed))
			}
		}
	}
	r.result.Checks = append(r.result.Checks, c)
}

// finish decides the outcome and writes the result.
func (r *Recorder) finish() {
	r.mu.Lock()
	defer r.mu.Unlock()
	open := false // An outcome that no disposition covers.
	result := &r.result
	result.Outcome, result.Reason = Pass, ""
	set := func(outcome Outcome, reason string) {
		if result.Outcome != Fail && (result.Outcome == Pass || outcome == Fail) {
			result.Outcome, result.Reason = outcome, reason
		}
	}
	// Parallel subtests record in any order.
	slices.SortStableFunc(result.Checks, func(a, b Check) int { return strings.Compare(a.Name, b.Name) })
	slices.SortStableFunc(result.Measurements, func(a, b Measurement) int { return strings.Compare(a.Name, b.Name) })
	expectations, matched := 0, map[string]bool{}
	for _, c := range result.Checks {
		if c.Outcome != Observed && !c.Control {
			expectations++
		}
		if c.Outcome == Fail || c.Outcome == Inconclusive {
			set(c.Outcome, c.Name)
			open = open || !c.Dispositioned
		}
		matched[c.Name] = c.Dispositioned
	}
	for name := range r.dispositions {
		if !matched[name] {
			open = true
			if !r.t.Failed() {
				r.t.Errorf("%s %s: the disposition does not apply any more; remove it from dispositions.json", result.Test, name)
			}
			set(Inconclusive, "a disposition did not apply: "+name)
		}
	}
	switch {
	case expectations == 0:
		set(Inconclusive, "the test recorded no expectation")
		r.t.Errorf("%s: no expectation was recorded", result.Test)
		open = true
	case r.t.Skipped():
		set(Inconclusive, "the test was skipped")
		open = true
	case r.t.Failed() && !r.reported:
		set(Inconclusive, "the test was aborted by an error outside its checks")
		open = true
	}
	result.Dispositioned = result.Outcome != Pass && !open
	result.Seconds = time.Since(result.StartedAt).Round(100 * time.Millisecond).Seconds()
	if err := r.write(); err != nil {
		r.t.Error(err)
	}
}

func (r *Recorder) write() error {
	if err := os.MkdirAll(r.dir, 0o755); err != nil { //nolint:gosec // G301: test output without secrets.
		return err
	}
	data, err := json.MarshalIndent(r.result, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.dir, r.result.Test+".json"), append(data, '\n'), 0o644) //nolint:gosec // G306: as above.
}

// ReadResults returns the recorded results in the order of the gate. A test
// without a record is absent.
func ReadResults(dir string) ([]Result, error) {
	var results []Result
	for _, test := range Gate {
		data, err := os.ReadFile(filepath.Join(dir, test.ID+".json")) //nolint:gosec // G304: the directory of the results.
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var result Result
		if err := json.Unmarshal(data, &result); err != nil {
			return nil, fmt.Errorf("%s: %w", test.ID, err)
		}
		results = append(results, result)
	}
	return results, nil
}

func equalJSON(a, b any) bool {
	x, errX := toJSON(a)
	y, errY := toJSON(b)
	return errX == nil && errY == nil && reflect.DeepEqual(x, y)
}

func compact(v any) string {
	if text, ok := v.(string); ok {
		return text
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(data)
}

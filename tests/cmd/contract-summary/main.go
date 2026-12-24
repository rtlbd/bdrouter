// Command contract-summary turns the results of the gateway contract tests into
// tests/results/contract/summary.md and prints it. It exits with 1 when a
// deviation has no disposition and, with -all, when a test of the gate has no
// result.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
)

func main() {
	all := flag.Bool("all", false, "require a result for every test of the gate")
	since := flag.String("since", "", "ignore results of tests that started before this RFC 3339 `time`")
	flag.Parse()
	ok, err := run(harness.ResultsDir(), *all, *since)
	if err != nil {
		fmt.Fprintln(os.Stderr, "contract-summary:", err)
	}
	if err != nil || !ok {
		os.Exit(1)
	}
}

func run(dir string, all bool, since string) (bool, error) {
	results, err := harness.ReadResults(dir)
	if err != nil {
		return false, err
	}
	if since != "" {
		start, err := time.Parse(time.RFC3339, since)
		if err != nil {
			return false, err
		}
		results = harness.Since(results, start)
	}
	var out bytes.Buffer
	ok, err := harness.Summary(&out, results, all)
	if err != nil {
		return false, err
	}
	if _, err := os.Stdout.Write(out.Bytes()); err != nil {
		return false, err
	}
	return ok, os.WriteFile(filepath.Join(dir, "summary.md"), out.Bytes(), 0o644) //nolint:gosec // G306: test output without secrets.
}

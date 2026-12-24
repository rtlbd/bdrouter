// Command bifrost-lint checks Bifrost configuration files against the BDRouter
// deployment hardening profile. It exits with status 1 when a file violates the
// profile and with status 2 when a file cannot be read or parsed.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/rtlbd/bdrouter/tests/bifrostlint"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(files []string, stdout, stderr io.Writer) int {
	if len(files) == 0 {
		fmt.Fprintln(stderr, "usage: bifrost-lint <config.json>...")
		return 2
	}
	status := 0
	for _, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // the operator names the file to check
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		findings, err := bifrostlint.Check(data)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", file, err)
			return 2
		}
		for _, finding := range findings {
			fmt.Fprintf(stdout, "%s: %s\n", file, finding)
			status = 1
		}
		if len(findings) == 0 {
			fmt.Fprintf(stdout, "%s: ok\n", file)
		}
	}
	return status
}

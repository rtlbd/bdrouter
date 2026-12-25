package main

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/admin"
	"github.com/rtlbd/bdrouter/apps/core/internal/inference"
	"github.com/rtlbd/bdrouter/apps/core/internal/management"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

// TestRoutesMatchOpenAPI keeps the server and its published contract in step.
func TestRoutesMatchOpenAPI(t *testing.T) {
	for _, surface := range []httpserver.Surface{inferenceSurface(&inference.Service{}), managementSurface(&management.API{}), adminSurface(&admin.API{})} {
		t.Run(surface.Name, func(t *testing.T) {
			document, err := os.ReadFile("../../api/openapi/" + surface.Name + ".yaml")
			if err != nil {
				t.Fatal(err)
			}
			served := []string{}
			for _, route := range surface.Routes {
				served = append(served, strings.ReplaceAll(route.Pattern, "...}", "}"))
			}
			slices.Sort(served)
			if documented := operations(string(document)); !slices.Equal(served, documented) {
				t.Errorf("served %q, documented %q", served, documented)
			}
		})
	}
}

var (
	pathLine   = regexp.MustCompile(`^  "?(/[^":]*)"?:`)
	methodLine = regexp.MustCompile(`^    (get|put|post|delete|options|head|patch|trace):`)
)

// operations lists the "METHOD /path" pairs of an OpenAPI file. It relies on the block
// style and two-space indentation of the files in api/openapi, which spares a YAML parser.
func operations(document string) []string {
	found := []string{}
	inPaths, path := false, ""
	for line := range strings.Lines(document) {
		if line[0] != ' ' && strings.TrimSpace(line) != "" {
			inPaths = strings.HasPrefix(line, "paths:")
		}
		if !inPaths {
			continue
		}
		if m := pathLine.FindStringSubmatch(line); m != nil {
			path = m[1]
		} else if m := methodLine.FindStringSubmatch(line); m != nil {
			found = append(found, strings.ToUpper(m[1])+" "+path)
		}
	}
	slices.Sort(found)
	return found
}

func TestOperations(t *testing.T) {
	const document = `openapi: 3.1.0
paths:
  /v1/things:
    post:
      responses: {}
    get:
      responses: {}

  "/v1/things/{id}":
    parameters: []
    delete:
      responses: {}
components:
  /not/a/path:
    get: {}
`
	want := []string{"DELETE /v1/things/{id}", "GET /v1/things", "POST /v1/things"}
	if got := operations(document); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

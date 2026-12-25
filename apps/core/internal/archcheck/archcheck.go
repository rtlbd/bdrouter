// Package archcheck enforces ADR-04: all knowledge of the AI gateway product lives in
// the adapter package, behind the port internal/aigateway. It also keeps the queries that cross
// organizations, the changes of prices and those of the settings away from everything but the Admin API.
package archcheck

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	module     = "github.com/rtlbd/bdrouter/apps/core"
	port       = "internal/aigateway"
	adapter    = port + "/bifrost"
	self       = "internal/archcheck" // this package has to name what it forbids
	wiringFile = "cmd/bdrouter/gateway.go"
)

// forStaff are the packages of what only staff may see and do, with the reason. Beside them, the Admin
// API and the package that wires the binary together may import them.
var forStaff = []struct{ dir, why string }{
	{"internal/backoffice", "whose queries cross organizations"},
	{"internal/pricebook", "which changes prices"},
	{"internal/control", "which changes the settings of the platform"},
}

// forbiddenImport matches the gateway's own Go modules. Core integrates over HTTP only
// (ADR-03), so not even the adapter may import them.
const forbiddenImport = "github.com/maximhq/"

// forbiddenText lists what only the adapter may mention: header names, virtual keys
// and the response extension block.
var forbiddenText = regexp.MustCompile(`(?i)x-bf-|x-bifrost|sk-bf-|extra_?fields|virtual[ _-]?key`)

// checkedFiles are the file types in which gateway knowledge could hide.
var checkedFiles = map[string]bool{".go": true, ".sql": true, ".yaml": true, ".yml": true, ".json": true}

// Violation is one broken rule.
type Violation struct {
	File string
	Line int
	Rule string
}

func (v Violation) String() string { return fmt.Sprintf("%s:%d: %s", v.File, v.Line, v.Rule) }

// Check examines the source tree of the Core module, tests included.
func Check(tree fs.FS) ([]Violation, error) {
	var found []Violation
	err := fs.WalkDir(tree, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == self || entry.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !checkedFiles[path.Ext(name)] {
			return nil
		}
		source, err := fs.ReadFile(tree, name)
		if err != nil {
			return err
		}
		if !within(name, adapter) {
			found = append(found, checkText(name, string(source))...)
		}
		if path.Ext(name) == ".go" {
			violations, err := checkImports(name, source)
			if err != nil {
				return err
			}
			found = append(found, violations...)
		}
		return nil
	})
	return found, err
}

func checkText(name, source string) []Violation {
	var found []Violation
	for i, line := range strings.Split(source, "\n") {
		if text := forbiddenText.FindString(line); text != "" {
			found = append(found, Violation{name, i + 1, fmt.Sprintf("only %s may mention %q", adapter, text)})
		}
	}
	return found
}

func checkImports(name string, source []byte) ([]Violation, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, name, source, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	// The port may import its adapter. In practice the adapter imports the port, so the
	// one file that wires the binary together is the place that names the adapter.
	mayImportAdapter := path.Dir(name) == port || within(name, adapter) || name == wiringFile
	var found []Violation
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		line := files.Position(spec.Pos()).Line
		if strings.HasPrefix(imported, forbiddenImport) {
			found = append(found, Violation{name, line, "Core talks to the gateway over HTTP only and must not import " + imported})
		}
		if within(imported, module+"/"+adapter) && !mayImportAdapter {
			found = append(found, Violation{name, line, "only " + port + " and " + wiringFile + " may import the gateway adapter"})
		}
		for _, p := range forStaff {
			if within(imported, module+"/"+p.dir) && !slices.Contains([]string{p.dir, "internal/admin", "cmd/bdrouter"}, path.Dir(name)) {
				found = append(found, Violation{name, line, "only internal/admin may import " + p.dir + ", " + p.why})
			}
		}
	}
	return found, nil
}

// within reports whether name is dir or lies below it.
func within(name, dir string) bool { return name == dir || strings.HasPrefix(name, dir+"/") }

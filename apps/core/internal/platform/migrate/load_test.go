package migrate

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/rtlbd/bdrouter/apps/core/migrations"
)

func files(contents map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, content := range contents {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return fsys
}

func TestLoadOrdersAndIgnoresOtherFiles(t *testing.T) {
	got, err := Load(files(map[string]string{
		"0002_second.sql": "SELECT 2", "0001_first_one.sql": "SELECT 1", "embed.go": "package x",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "first_one" || got[1].Version != 2 || got[1].SQL != "SELECT 2" {
		t.Errorf("got %+v", got)
	}
	if len(got[0].Checksum) != 64 || got[0].Checksum == got[1].Checksum {
		t.Errorf("checksums %q and %q", got[0].Checksum, got[1].Checksum)
	}
}

func TestLoadRejects(t *testing.T) {
	cases := map[string]map[string]string{
		"a bad name":          {"1_first.sql": ""},
		"a gap":               {"0001_first.sql": "", "0003_third.sql": ""},
		"a duplicate version": {"0001_first.sql": "", "0001_other.sql": ""},
		"a start above one":   {"0002_second.sql": ""},
	}
	for name, contents := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(files(contents)); err == nil || !strings.Contains(err.Error(), ".sql") {
				t.Errorf("got %v, want an error that names the file", err)
			}
		})
	}
}

func TestEmbeddedMigrationsLoad(t *testing.T) {
	if _, err := Load(migrations.FS); err != nil {
		t.Error(err)
	}
}

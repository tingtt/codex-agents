package architecture_test

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const modulePath = "github.com/tingtt/codex-agents"

type listedPackage struct {
	ImportPath  string
	Imports     []string
	TestImports []string
}

func TestPackageDependenciesFollowBoundaries(t *testing.T) {
	command := exec.Command("go", "list", "-json", "./...")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("list packages: %v", err)
	}

	decoder := json.NewDecoder(strings.NewReader(string(output)))
	for decoder.More() {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); err != nil {
			t.Fatalf("decode package list: %v", err)
		}
		checkImports(t, pkg.ImportPath, pkg.Imports, false)
		checkImports(t, pkg.ImportPath, pkg.TestImports, true)
	}
}

func checkImports(t *testing.T, importer string, imports []string, testOnly bool) {
	t.Helper()
	for _, imported := range imports {
		if !strings.HasPrefix(imported, modulePath+"/") {
			continue
		}
		if !testOnly && strings.HasPrefix(imported, modulePath+"/internal/testkit") {
			t.Errorf("production package %s imports testkit package %s", importer, imported)
		}
		if slices.Contains(forbiddenImports(importer), imported) {
			t.Errorf("package boundary forbids %s importing %s", importer, imported)
		}
	}
}

func forbiddenImports(importer string) []string {
	tui := modulePath + "/internal/tui"
	supervisor := modulePath + "/internal/supervisor"

	switch {
	case strings.HasPrefix(importer, tui):
		return []string{supervisor}
	case strings.HasPrefix(importer, modulePath+"/internal/protocol"),
		strings.HasPrefix(importer, modulePath+"/internal/pty"),
		strings.HasPrefix(importer, modulePath+"/internal/appserver"),
		strings.HasPrefix(importer, modulePath+"/internal/session"),
		strings.HasPrefix(importer, modulePath+"/internal/runtime"),
		strings.HasPrefix(importer, modulePath+"/internal/process"):
		return []string{tui, supervisor}
	default:
		return nil
	}
}

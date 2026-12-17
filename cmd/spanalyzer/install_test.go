package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

// GOWORK=off go build still honors replacements in the main module.
// A versioned go install has no main module and rejects these directives.
func TestCommandModuleInstallDirectives(t *testing.T) {
	cmd := exec.Command("go", "mod", "edit", "-json", "../go.mod")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go mod edit -json: %v", err)
	}
	var mod struct {
		Replace []json.RawMessage
		Exclude []json.RawMessage
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatal(err)
	}
	if len(mod.Replace) != 0 || len(mod.Exclude) != 0 {
		t.Fatalf("cmd/go.mod must permit go install at a revision, found %d replace and %d exclude directives", len(mod.Replace), len(mod.Exclude))
	}
}

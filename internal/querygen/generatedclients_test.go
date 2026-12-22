//go:build generatedclients

package querygen

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestGeneratedClients runs a real consumer in an isolated module. Download
// its pinned dependencies separately so a missing dependency fails offline.
func TestGeneratedClients(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/clients")); err != nil {
		t.Fatal(err)
	}
	for _, client := range []string{"bigquery", "spanner", "shared"} {
		pkg := filepath.Join(dir, client)
		path := filepath.Join(pkg, "config.yaml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		config, err := ParseQueryCodegenConfigYAML(data)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		// Resolve schema inputs against the source fixture so it can reuse
		// repository descriptor sets. Emit Go only in the temporary module.
		code, err := GenerateQueryCode(config, filepath.Join("testdata", "clients", client))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		writeTestFile(t, filepath.Join(pkg, "generated.go"), code)
	}
	cmd := exec.CommandContext(t.Context(), "go", "test", "-mod=readonly", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GONOPROXY=none", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("test generated clients: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}

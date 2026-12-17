package runtimepins

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v5"
)

func TestImageForPlatform(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		kind     string
		platform string
		contains string
	}{
		{name: "emulator amd64", kind: "emulator", platform: "linux/amd64", contains: "emulator:1.5.59@sha256:f9212d"},
		{name: "emulator arm64", kind: "emulator", platform: "linux/arm64", contains: "emulator:1.5.59@sha256:969af6"},
		{name: "omni amd64", kind: "omni", platform: "linux/amd64", contains: "spanner-omni:2026.r4-lts.3@sha256:d067a8"},
		{name: "omni arm64", kind: "omni", platform: "linux/arm64", contains: "spanner-omni:2026.r4-lts.3@sha256:e1ee15"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ImageForPlatform(root, test.kind, test.platform)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, test.contains) {
				t.Fatalf("ImageForPlatform() = %q, want substring %q", got, test.contains)
			}
		})
	}
}

func TestRuntimeTargetsSatisfyJSONSchema(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	schemaData, err := os.ReadFile(filepath.Join(root, "schemas", "runtime-targets.v0alpha1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	documentData, err := os.ReadFile(filepath.Join(root, "runtime_targets.json"))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	const schemaURL = "file:///runtime-targets.v0alpha1.schema.json"
	if err := compiler.AddResource(schemaURL, bytes.NewReader(schemaData)); err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile(schemaURL)
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(documentData, &document); err != nil {
		t.Fatal(err)
	}
	if err := compiled.Validate(document); err != nil {
		t.Fatal(err)
	}
}

func TestImageForPlatformRejectsUnknownTarget(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ImageForPlatform(root, "unknown", "linux/arm64"); err == nil {
		t.Fatal("ImageForPlatform() error = nil")
	}
}

func TestEmulatorAlternative(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	for platform, digest := range map[string]string{"linux/amd64": "75b3e9", "linux/arm64": "8d5a3e"} {
		image, err := ImageForVersion(root, "emulator", "1.5.62", platform)
		if err != nil || !strings.Contains(image, "emulator:1.5.62@sha256:"+digest) {
			t.Errorf("alternative for %s: %s, %v", platform, image, err)
		}
	}
	if _, err := ImageForVersion(root, "emulator", "latest", "linux/amd64"); err == nil {
		t.Error("unexpected fallback to default")
	}
}

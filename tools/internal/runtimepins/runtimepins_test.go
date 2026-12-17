package runtimepins

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageForPlatform(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	image, err := ImageForPlatform(root, "omni", "linux/arm64")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(image, "spanner-omni:2026.r4-lts.3@sha256:e1ee15") {
		t.Fatalf("ImageForPlatform() = %q", image)
	}
}

func TestModuleLocalLoadersStayIdentical(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		filepath.Join(root, "tools", "internal", "runtimepins", "runtimepins.go"),
		filepath.Join(root, "survey", "internal", "runtimepins", "runtimepins.go"),
		filepath.Join(root, "cmd", "internal", "runtimepins", "runtimepins.go"),
	}
	var baseline []byte
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if baseline == nil {
			baseline = data
			continue
		}
		if !bytes.Equal(data, baseline) {
			t.Fatalf("module-local runtime pin loader %q diverged from %q", path, paths[0])
		}
	}
}

func TestBundledCLIPinsMatchCanonicalRegistry(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := os.ReadFile(filepath.Join(root, "runtime_targets.json"))
	if err != nil {
		t.Fatal(err)
	}
	bundled, err := os.ReadFile(filepath.Join(root, "cmd/internal/runtimepins/pins.generated.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(canonical, bundled) {
		t.Fatal("bundled CLI runtime pins are stale; run go generate ./internal/runtimepins from cmd")
	}
}

func TestImageForVersionKeepsDefaultAndAlternativeSeparate(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"linux/amd64", "linux/arm64"} {
		for _, version := range []string{"2026.r5.2", "2026.r6"} {
			alternative, err := ImageForVersion(root, "omni", version, platform)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(alternative, ":"+version+"@sha256:") {
				t.Fatalf("alternative for %s on %s = %q", version, platform, alternative)
			}
		}
		defaultImage, err := ImageForPlatform(root, "omni", platform)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(defaultImage, ":2026.r4-lts.3@sha256:") {
			t.Fatalf("default after alternative lookup = %q", defaultImage)
		}
	}
	if _, err := ImageForVersion(root, "omni", "unregistered", "linux/arm64"); err == nil {
		t.Fatal("unregistered version must not fall back to the default")
	}
}

func TestInvalidAlternativeCannotBeIgnoredByDefaultLookup(t *testing.T) {
	root, err := FindRepositoryRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, registryFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, old, replacement string }{
		{"duplicate version", `"2026.r5.2"`, `"2026.r4-lts.3"`},
		{"invalid alternative digest", "sha256:7b8bcc80c16693536016fb75ea5d9a344119f3709364e06161ecbdd6f255bf21", "sha256:invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if strings.Count(string(data), test.old) != 1 {
				t.Fatal("test replacement is not unique")
			}
			dir := t.TempDir()
			invalid := strings.Replace(string(data), test.old, test.replacement, 1)
			if err := os.WriteFile(filepath.Join(dir, registryFile), []byte(invalid), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ImageForPlatform(dir, "omni", "linux/arm64"); err == nil {
				t.Fatal("invalid alternative must fail the registry validation")
			}
		})
	}
}

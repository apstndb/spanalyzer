package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssetsGateEvidence(t *testing.T) {
	const (
		dir      = "knowledge/research/runtime-verification/evidence/"
		manifest = dir + "artifact-sha256.json"
		file     = "batch/sample.json"
		abc      = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
		entry    = `"batch/sample.json":"` + abc + `"`
		valid    = `{"files":{` + entry + `}}`
	)
	root := newPublicationTestRepository(t, map[string]string{
		assetInventoryPath: "---\nasset_families:\n  - id: schema\n    paths: [schema.json]\n---\n",
		"schema.json":      "{}",
		".gitignore":       "*.tmp\n",
		manifest:           valid,
		dir + file:         "abc",
	})
	check := func(t *testing.T, wants ...string) {
		t.Helper()
		err := run([]string{"--repo-root", root, "--gate", "assets", "--repository", "spanalyzer-research"})
		if len(wants) == 0 {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		if err == nil {
			t.Fatalf("assets gate passed, want %q", wants)
		}
		for _, want := range append(wants, "artifact-sha256.json") {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("assets gate: %v, want %q", err, want)
			}
		}
	}

	writeTestFile(t, root, dir+"ignored.tmp", "scratch")
	writeTestFile(t, root, "other/evidence/local.txt", "outside this manifest")
	check(t)
	for _, tc := range []struct {
		name, data string
		want       []string
	}{
		{"unregistered", `{"files":{}}`, []string{"unregistered", file}},
		{"stale", `{"files":{` + entry + `,"gone.json":"` + abc + `"}}`, []string{"stale", "gone.json"}},
		{"wrong digest", `{"files":{"batch/sample.json":"bad"}}`, []string{"mismatch", file, abc}},
		{"duplicate", `{"files":{` + entry + `,` + entry + `}}`, []string{"duplicate", file}},
		{"case-sensitive files", `{"Files":{` + entry + `}}`, []string{"files"}},
		{"multiple omissions", `{"files":{"gone.json":"` + abc + `"}}`, []string{"stale", "gone.json", "unregistered", file}},
		{"self reference", `{"files":{` + entry + `,"artifact-sha256.json":"` + abc + `"}}`, []string{"stale entry"}},
		{"missing files", `{}`, []string{"files"}},
		{"invalid JSON", `{"files":`, []string{"decode"}},
		{"outside path", `{"files":{` + entry + `,"../outside":"` + abc + `"}}`, []string{"stale", "../outside"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTestFile(t, root, manifest, tc.data)
			check(t, tc.want...)
		})
	}
	writeTestFile(t, root, manifest, valid)
	writeTestFile(t, root, dir+file, "abc\n")
	check(t, "mismatch", file)
	writeTestFile(t, root, dir+file, "abc")
	// Inspect new evidence both before staging and in the index, including
	// paths Git would normally quote in human-readable output.
	const added = " new é.txt"
	writeTestFile(t, root, dir+added, "abc")
	check(t, "unregistered", added)
	runGitTestCommand(t, root, "add", "--", dir+added)
	check(t, "unregistered", added)
	writeTestFile(t, root, manifest, `{"files":{`+entry+`," new é.txt":"`+abc+`"}}`)
	check(t)
	if err := os.Remove(filepath.Join(root, dir, file)); err != nil {
		t.Fatal(err)
	}
	// A missing tracked file must not hide other problems.
	writeTestFile(t, root, dir+added, "changed")
	check(t, file, "mismatch", added)
	writeTestFile(t, root, dir+file, "abc")
	if err := os.Remove(filepath.Join(root, manifest)); err != nil {
		t.Fatal(err)
	}
	check(t, "artifact-sha256.json")
}

func TestEvidenceDoesNotFollowSymlink(t *testing.T) {
	root := newPublicationTestRepository(t, map[string]string{evidenceManifest: `{"files":{}}`})
	name := filepath.Join(root, evidencePrefix, "link")
	if err := os.Symlink("artifact-sha256.json", name); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := checkEvidence(root); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("got %v, want regular file error", err)
	}
}

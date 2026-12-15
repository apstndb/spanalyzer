package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResearchPublicationUsesCheckedInventoryAndRepository(t *testing.T) {
	const doc = "knowledge/index.md"
	inv := publicationInventory{Repository: string(researchProfile), SchemaVersion: publicationSchemaVersion, Entries: []publicationInventoryEntry{publicationIdentity(doc)}}
	data, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	root := newPublicationTestRepository(t, map[string]string{
		doc:                      "---\nokf_version: \"0.3\"\n---\n[Source](../README.md#start)\n",
		publicationInventoryPath: string(data),
		"README.md":              "# Start\n",
	})
	var manifest publicationManifest
	dst := filepath.Join(t.TempDir(), "publication.json")
	args := []string{"--repo-root", root, "--repository", "spanalyzer-research", "--gate", "publication", "--publication-manifest", dst, "--publication-require-clean"}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	want := "https://github.com/apstndb/spanalyzer-research"
	prefix := want + "/blob/" + manifest.SourceCommit + "/"
	if manifest.Repository != want || len(manifest.Documents) != 1 || manifest.Documents[0].SourceURL != prefix+doc || len(manifest.Documents[0].Links) != 1 || manifest.Documents[0].Links[0].Published != prefix+"README.md#start" {
		t.Fatalf("unexpected manifest: %s", raw)
	}
	if _, err := codeProfile.checkPublication(root, "", true); err == nil || !strings.Contains(err.Error(), "inventory provenance") {
		t.Fatalf("expected embedded inventory provenance mismatch, got %v", err)
	}
	if _, err := selectProfile("arbitrary"); err == nil {
		t.Fatal("unknown repository accepted")
	}
	runGitTestCommand(t, root, "update-index", "--assume-unchanged", publicationInventoryPath)
	writeTestFile(t, root, publicationInventoryPath, string(data)+"\n")
	if err := run(args); err == nil || !strings.Contains(err.Error(), "inventory provenance") {
		t.Fatalf("hidden inventory change: %v", err)
	}
}

func TestResearchInventoryRejectsMissingOrConflictingIdentity(t *testing.T) {
	for _, data := range []string{
		`{"schema_version":"spanalyzer.okf-publication/v0alpha1"}`,
		`{"schema_version":"spanalyzer.okf-publication/v0alpha1","repository":"https://github.com/apstndb/spanalyzer"}`,
		`{"schema_version":"spanalyzer.okf-publication/v0alpha1","repository":"","repository":"https://github.com/apstndb/spanalyzer-research"}`,
	} {
		if _, err := researchProfile.checkPublicationInventory(publicationInventory{}, []byte(data)); err == nil {
			t.Fatalf("accepted %q", data)
		}
	}
}

func TestResearchPoliciesUseArchiveFiles(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, legacyResearchBaselinePath, legacyResearchBaseline)
	writeTestFile(t, root, legacyResearchPlanvocabPath, legacyResearchPlanvocab)
	const local = "research/a.md\n"
	writeTestFile(t, root, activeLegacyPath, local)
	if got, err := researchAllowlist(root); err != nil || got != local {
		t.Fatalf("active paths = %q, %v", got, err)
	}
	writeTestFile(t, root, legacyResearchBaselinePath, "research/extra.md\n")
	if _, err := researchAllowlist(root); err == nil {
		t.Fatal("changed baseline accepted")
	}
	writeTestFile(t, root, "research/a.md", "# A")
	writeTestFile(t, root, researchEvidencePath, `["research/a.md"]`)
	got, err := researchPlanvocabEvidence(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["research/a.md"]; !ok || len(got) != 1 {
		t.Fatalf("evidence = %v", got)
	}
	for _, body := range []string{`null`, `[]`, `["research/missing.md"]`, `["research/a.md","research/a.md"]`, `["research/../research/a.md"]`, `["tools/okf-check/legacy-research-baseline.txt"]`} {
		writeTestFile(t, root, researchEvidencePath, body)
		if _, err := researchPlanvocabEvidence(root); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestExternalMigrationIsExactAndResearchOnly(t *testing.T) {
	root := t.TempDir()
	path := strings.TrimPrefix(importedSourceURL, publicationRepositoryURL+"/blob/")
	ref, name, _ := strings.Cut(path, "/")
	source := legacyResearchMigration{SourceRef: ref, LegacyPath: name, SourceBlob: "c09746452b36d11c13066cbbbb9511c671372028"}
	if err := researchProfile.checkLegacySourceObject(root, source); err != nil {
		t.Fatal(err)
	}
	if err := codeProfile.checkLegacySourceObject(root, source); err == nil {
		t.Fatal("spanalyzer must verify its own Git history")
	}
	for _, field := range []string{"path", "ref", "blob"} {
		bad := source
		switch field {
		case "path":
			bad.LegacyPath += ".bak"
		case "ref":
			bad.SourceRef = strings.Repeat("1", 40)
		case "blob":
			bad.SourceBlob = strings.Repeat("1", 40)
		}
		if err := researchProfile.checkLegacySourceObject(root, bad); err == nil {
			t.Fatalf("accepted changed %s", field)
		}
	}
}

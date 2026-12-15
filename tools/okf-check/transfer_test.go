package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestResearchTransfer(t *testing.T) {
	var inv publicationInventory
	if err := json.Unmarshal(publicationInventoryJSON, &inv); err != nil {
		t.Fatal(err)
	}
	if err := codeProfile.checkTransfer(inv.Transfer, nil); err != nil {
		t.Fatal(err)
	}
	if got := len(inv.Transfer.Paths); got != 107 {
		t.Fatalf("transferred %d paths, want 107", got)
	}
	if err := researchProfile.checkTransfer(inv.Transfer, nil); err == nil {
		t.Fatal("accepted a transfer back to the same repository")
	}
	if err := codeProfile.checkTransfer(nil, nil); err == nil {
		t.Fatal("lost transfer ledger")
	}
	for name, change := range map[string]func(*researchTransfer){
		"foreign":        func(r *researchTransfer) { r.Repository = "https://example.com/unrelated" },
		"other revision": func(r *researchTransfer) { r.Revision = strings.Repeat("1", 40) },
		"branch":         func(r *researchTransfer) { r.Revision = "main" },
		"missing":        func(r *researchTransfer) { r.Paths = r.Paths[1:] },
		"duplicate":      func(r *researchTransfer) { r.Paths[1] = r.Paths[0] },
		"parent":         func(r *researchTransfer) { r.Paths[0] = researchRoot + "../old.md" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := *inv.Transfer
			bad.Paths = slices.Clone(bad.Paths)
			change(&bad)
			if err := codeProfile.checkTransfer(&bad, nil); err == nil {
				t.Fatal("accepted invalid transfer")
			}
		})
	}
	entry := publicationIdentity(inv.Transfer.Paths[0])
	if err := codeProfile.checkTransfer(inv.Transfer, map[string]string{entry.EntryID: entry.Path}); err == nil {
		t.Fatal("transferred entry must not be active or retired locally")
	}
}

func TestResearchBoundary(t *testing.T) {
	for _, name := range []string{
		"research/example.md", researchRoot + "runtime-verification/evidence/case.json",
		"survey/docs/spanner-schema-diff-report-20260309.md", legacyMigrationPath, activeLegacyPath,
	} {
		t.Run(name, func(t *testing.T) {
			root := newPublicationTestRepository(t, map[string]string{
				"knowledge/index.md": "# Knowledge\n",
				"tools/research.go":  "package tools\n",
				".gitignore":         "research/*.tmp\n",
			})
			writeTestFile(t, root, "research/ignored.tmp", "scratch")
			if err := checkResearchBoundary(root); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, root, name, "unexpected")
			for _, stage := range []bool{false, true} {
				if stage {
					runGitTestCommand(t, root, "add", "--", name)
				}
				if err := checkResearchBoundary(root); err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("unexpected result for staged=%v: %v", stage, err)
				}
			}
		})
	}
}

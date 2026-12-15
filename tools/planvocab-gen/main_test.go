package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneratedCatalogIsCurrent(t *testing.T) {
	if err := run([]string{"--repo-root", "../..", "--check"}); err != nil {
		t.Fatal(err)
	}
}

func TestFindRepoRoot(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{
		root,
		filepath.Join(root, "tools"),
		filepath.Join(root, "tools", "planvocab-gen"),
	} {
		got, err := findRepoRoot(start)
		if err != nil {
			t.Fatalf("findRepoRoot(%q) error = %v", start, err)
		}
		if got != root {
			t.Fatalf("findRepoRoot(%q) = %q, want %q", start, got, root)
		}
	}
}

func TestCatalogInputPathsIncludesEveryDeclaredLocalEvidence(t *testing.T) {
	source := filepath.Join("..", "..", "plancontract", "planvocab", "catalog_source.json")
	doc, err := readSource(source)
	if err != nil {
		t.Fatal(err)
	}
	inputs := catalogInputPaths("plancontract/planvocab/catalog_source.json", doc.Info.LocalEvidence)
	seen := make(map[string]struct{}, len(inputs))
	for _, input := range inputs {
		seen[input] = struct{}{}
	}
	for _, evidence := range doc.Info.LocalEvidence {
		if _, ok := seen[evidence]; !ok {
			t.Errorf("declared local evidence %q is absent from catalog inputs", evidence)
		}
	}
}

// The original notes are pinned to their pre-split bytes. A current research
// checkout can legitimately contain later edits and is never a build input.
func TestHistoricalEvidence(t *testing.T) {
	const base = "../.."
	const sources = "plancontract/planvocab/research_sources.json"
	const families = "cmd/spanner-query-gen/testdata/observed_operator_families.json"
	doc, err := readSource(filepath.Join(base, "plancontract/planvocab/catalog_source.json"))
	if err != nil {
		t.Fatal(err)
	}
	inputs := make(map[string]bool)
	for _, name := range doc.Info.LocalEvidence {
		if strings.HasPrefix(name, "knowledge/research/") || strings.HasPrefix(name, "research/") {
			t.Errorf("catalog still requires research path %q", name)
		}
		inputs[name] = true
	}
	if !inputs[sources] || !inputs[families] {
		t.Fatal("missing catalog provenance inputs")
	}
	read := func(path string, target any) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(base, path))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, target); err != nil {
			t.Fatal(err)
		}
	}
	var snapshot struct {
		Repository string         `json:"repository"`
		Revision   string         `json:"revision"`
		Inputs     []catalogInput `json:"inputs"`
	}
	var observation struct {
		Source   string   `json:"source"`
		SHA256   string   `json:"source_sha256"`
		Families []string `json:"families"`
	}
	read(sources, &snapshot)
	read(families, &observation)
	if snapshot.Repository != "https://github.com/apstndb/spanalyzer" ||
		snapshot.Revision != "1fa18f6a0215037e0ddf290f91a8abcf079382a2" || len(snapshot.Inputs) != 16 {
		t.Fatal("expected all 16 original inputs at the pre-split commit")
	}
	// Recreating catalog.json also refreshes its input hashes. Verify the
	// frozen data independently of regeneration, even in a shallow clone.
	// The pre-split catalog supplied the sorted (path, SHA-256) pairs and
	// the Normalization Impact section supplied the families in list order.
	var lines []string
	found := false
	for _, input := range snapshot.Inputs {
		lines = append(lines, input.Path+"\t"+input.SHA256)
		if input.Path == "research/spanner-query-plan-shape/QUERY_EXECUTION_OPERATORS_OBSERVATIONS.md" {
			want := snapshot.Repository + "/blob/" + snapshot.Revision + "/" + input.Path + "#normalization-impact"
			found = observation.Source == want && observation.SHA256 == input.SHA256
		}
	}
	if !found {
		t.Fatal("operator family fixture does not match the historical source")
	}
	lines = append(lines, observation.Families...)
	digest := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	const original = "bd75c7164bf5b007161c0ed5f5819583c1e273d6250a07913c0ad045f7041be4"
	if fmt.Sprintf("%x", digest) != original {
		t.Fatal("historical study hashes or operator families differ from the original revision")
	}
}

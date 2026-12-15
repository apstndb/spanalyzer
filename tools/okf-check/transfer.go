package main

import (
	"crypto/sha256"
	"fmt"
	"path"
	"strings"
)

// A transfer keeps paths and entry IDs intact in a different repository.
// It is separate from retirement because it makes no claim about removing
// a remote catalog entry or about a not-yet-known merge commit.
type researchTransfer struct {
	Repository string   `json:"repository"`
	Revision   string   `json:"revision"`
	Paths      []string `json:"paths"`
}

func (profile bundleProfile) checkTransfer(transfer *researchTransfer, used map[string]string) error {
	if profile == researchProfile {
		if transfer != nil {
			return fmt.Errorf("research inventory cannot transfer entries to itself")
		}
		return nil
	}
	// This is the historical destination of the move. Later articles can
	// cite newer research commits without reassigning transferred IDs.
	if transfer == nil || transfer.Repository != string(researchProfile) ||
		transfer.Revision != "bb55d33460bcf39caf39e5a7a35653aea38c7bcf" {
		return fmt.Errorf("missing or unpinned research transfer")
	}
	for i, name := range transfer.Paths {
		if (name != legacyMigrationPath && !strings.HasPrefix(name, researchRoot)) ||
			!strings.HasSuffix(name, ".md") || path.Clean(name) != name ||
			strings.ContainsAny(name, "\\\r\n") || (i > 0 && name <= transfer.Paths[i-1]) {
			return fmt.Errorf("invalid or unordered research transfer path %q", name)
		}
		if existing, ok := used[publicationIdentity(name).EntryID]; ok {
			return fmt.Errorf("research transfer %q conflicts with %q", name, existing)
		}
	}
	// The 107 paths moved together at the split. Hash the original sorted
	// path list, one name per line, so even a clean deletion gets caught.
	// The path set comes from the publication inventory at 21563d8d0086.
	const original = "979c7b0c543d2aed7fab963ecd3e9666d711d87b39343f3f436fc73b65e4c1b3"
	sum := sha256.Sum256([]byte(strings.Join(transfer.Paths, "\n") + "\n"))
	if fmt.Sprintf("%x", sum) != original {
		return fmt.Errorf("research transfer differs from the 107 original paths")
	}
	return nil
}

// Check both tracked files and additions before git add. The code checkout
// must remain sufficient for building and testing all program modules.
func checkResearchBoundary(root string) error {
	names, err := gitOutput(root, "ls-files", "-z", "--cached", "--others", "--exclude-standard",
		"--", researchRoot, "research/", "survey/docs/spanner-schema-diff-report-*.md", legacyMigrationPath, activeLegacyPath)
	if err != nil {
		return fmt.Errorf("check research ownership: %w", err)
	}
	if names != "" {
		name, _, _ := strings.Cut(names, "\x00")
		return fmt.Errorf("%q belongs in %s", name, researchProfile)
	}
	return nil
}

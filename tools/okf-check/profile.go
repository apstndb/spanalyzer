package main

import (
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/apstndb/spanalyzer/tools/internal/strictjson"
)

// A pinned okf-check binary must be able to check a separate checkout without
// embedding that checkout's changing inventory or accepting arbitrary URL roots.
type bundleProfile string

const (
	codeProfile          bundleProfile = publicationRepositoryURL
	researchProfile      bundleProfile = publicationRepositoryURL + "-research"
	activeLegacyPath                   = "tools/okf-check/legacy-research-markdown.txt"
	researchEvidencePath               = "tools/okf-check/planvocab-evidence.json"
)

func selectProfile(name string) (bundleProfile, error) {
	switch name {
	case "spanalyzer":
		return codeProfile, nil
	case "spanalyzer-research":
		return researchProfile, nil
	default:
		return "", fmt.Errorf("unknown repository %q", name)
	}
}

func (profile bundleProfile) inventory(root string) ([]byte, error) {
	if profile == codeProfile {
		return publicationInventoryJSON, nil
	}
	return profileFile(root, publicationInventoryPath)
}

func profileFile(root, name string) ([]byte, error) {
	repo, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = repo.Close() }()
	return readEvidence(repo, name)
}

func (profile bundleProfile) legacyAllowlist(root string) (string, error) {
	if profile == codeProfile {
		return legacyResearchMarkdown, nil
	}
	// The frozen inputs travel with the archive. Only the active allowlist
	// may shrink without a new checker version.
	for _, item := range []struct{ path, baseline string }{
		{legacyResearchBaselinePath, legacyResearchBaseline},
		{legacyResearchPlanvocabPath, legacyResearchPlanvocab},
	} {
		data, err := profileFile(root, item.path)
		if err != nil {
			return "", err
		}
		if string(data) != item.baseline {
			return "", fmt.Errorf("%s: immutable baseline changed", item.path)
		}
	}
	data, err := profileFile(root, activeLegacyPath)
	return string(data), err
}

func (profile bundleProfile) planvocabEvidence(root string) (map[string]struct{}, error) {
	if profile == codeProfile {
		return readPlanvocabLocalEvidence(root)
	}
	// The archive routes historical claims independently of today's executable catalog.
	data, err := profileFile(root, researchEvidencePath)
	if err != nil {
		return nil, err
	}
	var paths []string
	if err := strictjson.Decode(data, &paths, researchEvidencePath); err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s: empty evidence mapping", researchEvidencePath)
	}
	result := make(map[string]struct{}, len(paths))
	var previous string
	for _, name := range paths {
		if name <= previous || path.Clean(name) != name || strings.Contains(name, "\\") ||
			(!strings.HasPrefix(name, "research/") && !strings.HasPrefix(name, researchRoot)) {
			return nil, fmt.Errorf("%s: noncanonical or unordered evidence path %q", researchEvidencePath, name)
		}
		if _, err := profileFile(root, name); err != nil {
			return nil, fmt.Errorf("%s: %w", researchEvidencePath, err)
		}
		result[name] = struct{}{}
		previous = name
	}
	return result, nil
}

// This is the only completed move predating the split. Its source is in
// spanalyzer's history. Pin all three values, never trust a ledger-supplied
// repository or weaken the Git checks for subsequent moves in this checkout.
const importedSourceURL = "https://github.com/apstndb/spanalyzer/blob/ed36db1e144340a160a53e1f6ab5c7e628d2cffe/research/spanner-query-plan-shape/OMNI_R2_1_MANAGED_DIFF_2026-08-24.md"

func importedLegacySource(entry legacyResearchMigration) bool {
	return gitObjectIDPattern.MatchString(entry.SourceRef) &&
		publicationRepositoryURL+"/blob/"+entry.SourceRef+"/"+entry.LegacyPath == importedSourceURL &&
		entry.SourceBlob == "c09746452b36d11c13066cbbbb9511c671372028"
}

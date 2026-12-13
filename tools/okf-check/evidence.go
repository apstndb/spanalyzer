package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/apstndb/spanalyzer/tools/internal/strictjson"
)

const (
	evidencePrefix   = researchRoot + "runtime-verification/evidence/"
	evidenceManifest = evidencePrefix + "artifact-sha256.json"
)

// checkEvidence checks retained bytes, independently of asset discovery
// and the hashes of the original inputs recorded by individual producers.
func checkEvidence(root string) error {
	// Include new files before git add, but leave ignored local scratch alone.
	// Use Git paths, never manifest keys, to choose which files to open.
	// One working-tree path can have several index stages during a conflict.
	// The fixed prefix and final NUL protect filename whitespace from gitOutput's trim.
	names, err := gitOutput(root, "ls-files", "-z", "--deduplicate",
		"--cached", "--others", "--exclude-standard", "--", evidencePrefix)
	if err != nil {
		return fmt.Errorf("%s: list evidence: %w", evidenceManifest, err)
	}
	repo, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = repo.Close() }()
	data, err := readEvidence(repo, evidenceManifest)
	if err != nil {
		return err
	}
	// Match the exact "files" member used by the evidence consumers.
	// Metadata such as recorded_on does not attest to the measurements.
	var manifest map[string]json.RawMessage
	if err := strictjson.Decode(data, &manifest, evidenceManifest); err != nil {
		return err
	}
	var files map[string]string
	if err := json.Unmarshal(manifest["files"], &files); err != nil || files == nil {
		return fmt.Errorf("%s: expected files object mapping paths to SHA-256 strings", evidenceManifest)
	}

	var problems []string
	for name := range strings.SplitSeq(names, "\x00") {
		if name == "" || name == evidenceManifest {
			continue
		}
		key := strings.TrimPrefix(name, evidencePrefix)
		want, ok := files[key]
		delete(files, key)
		content, err := readEvidence(repo, name)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		got := fmt.Sprintf("%x", sha256.Sum256(content))
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("unregistered file %q (SHA-256 %s)", key, got))
		case want != got:
			problems = append(problems, fmt.Sprintf("SHA-256 mismatch for %q: recorded %q, computed %s", key, want, got))
		}
	}
	for key := range files {
		problems = append(problems, fmt.Sprintf("stale entry %q", key))
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s:\n%s", evidenceManifest, strings.Join(problems, "\n"))
	}
	return nil
}

func readEvidence(repo *os.Root, name string) ([]byte, error) {
	info, err := repo.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: expected a regular file", name)
	}
	return repo.ReadFile(name)
}

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
)

//go:generate go run skill_generate.go

type skillMatch struct {
	Status   string `json:"status"`
	Expected string `json:"expected_sha256"`
	Actual   string `json:"actual_sha256,omitempty"`
}

// Only inspect known entry points under the supplied root. Installed skills
// may be symlinks. Never expose local paths or the contents in diagnostics.
func checkSkills(dir string) (map[string]skillMatch, bool) {
	out := make(map[string]skillMatch, len(skillDigests))
	ok := true
	for name, want := range skillDigests {
		digest, state := skillDigest(filepath.Join(dir, name, "SKILL.md"))
		if state == "read" {
			state = "match"
			if digest != want {
				state = "different"
			}
		}
		out[name] = skillMatch{Status: state, Expected: want, Actual: digest}
		ok = ok && state == "match"
	}
	return out, ok
}

func skillDigest(path string) (string, string) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return "", "missing"
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", "unreadable"
	}
	f, err := os.Open(path)
	if err != nil {
		return "", "unreadable"
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", "unreadable"
	}
	return hex.EncodeToString(h.Sum(nil)), "read"
}

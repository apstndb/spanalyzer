// Command spanalyzer-bundle prepares a local preview archive from a clean checkout.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Keep the allowlist explicit. A new capture or an untracked file next to an
// example must not silently become distribution material.
var inputs = []string{
	"LICENSE",
	"skills/spanalyzer/SKILL.md",
	"skills/spanalyzer-codegen/SKILL.md",
	"skills/spanalyzer-experiment/SKILL.md",
	"skills/spanalyzer-mutations/SKILL.md",
	"skills/spanalyzer-plan/SKILL.md",
	"skills/spanalyzer-profile/SKILL.md",
	"skills/spanalyzer-schema/SKILL.md",
	"skills/spanalyzer-txn/SKILL.md",
	"testdata/order-proto-schema.sql",
	"testdata/protos/order_descriptors.pb",
	"testdata/querygen.yaml",
	"testdata/mutation-count/old-row.json",
	"testdata/mutation-count/schema.sql",
	"testdata/mutation-count/transaction-facts.json",
	"testdata/mutation-count/transaction.json",
	"testdata/mutation-count/transaction.sql",
	"testdata/mutation-count/update.json",
	"cmd/spanalyzer/testdata/profile_compare/omni_select_base_r4lts3.json",
	"cmd/spanalyzer/testdata/profile_compare/omni_select_renamed_r4lts3.json",
	"cmd/spanalyzer/testdata/profile_measurement/dense.json",
	"cmd/spanalyzer/testdata/profile_measurement/read.json",
	"cmd/spanalyzer/testdata/profile_measurement/sparse.json",
	"cmd/spanalyzer/testdata/scan_relationships/omni_index_back_join_r6.json",
}

func main() {
	output := flag.String("o", "", "new .tar.gz file for this host")
	flag.Parse()
	if *output == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := bundle(*output); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	return strings.TrimSpace(string(b)), err
}

func revision() (string, error) {
	prefix, err := git("rev-parse", "--show-prefix")
	if err != nil {
		return "", err
	}
	if prefix != "" {
		return "", fmt.Errorf("run from the repository root")
	}
	status, err := git("status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return "", err
	}
	if status != "" {
		return "", fmt.Errorf("a clean checkout is required")
	}
	return git("rev-parse", "--verify", "HEAD")
}

type manifest struct {
	Version  string `json:"version"`
	Revision string `json:"revision"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
}

func validateVersion(b []byte, commit string) error {
	var v struct {
		Module string `json:"module"`
		VCS    struct {
			Revision string `json:"revision"`
			Modified *bool  `json:"modified"`
		} `json:"vcs"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v.Module != "github.com/apstndb/spanalyzer/cmd" || v.VCS.Revision != commit ||
		v.VCS.Modified == nil || *v.VCS.Modified {
		return fmt.Errorf("spanalyzer version does not attest a clean build at %s", commit)
	}
	return nil
}

// A local clone excludes ignored source files and gives Go a real .git
// directory. In a nested linked worktree Go can stamp the outer checkout.
// Borrow objects only during the build. Never export checkout-specific Git
// variables to module downloads.
func snapshot(dst string) error {
	cmd := exec.Command("git", "clone", "--quiet", "--local", "--shared", "--no-tags", "--", ".", dst)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("copy committed sources: %w", err)
	}
	return nil
}

func build(bin, commit string) error {
	root := filepath.Join(filepath.Dir(bin), "source")
	if err := snapshot(root); err != nil {
		return err
	}
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=true", "-o", bin, "./cmd/spanalyzer")
	cmd.Dir = root
	// Empty GOFLAGS would fall back to a persisted go env setting, which
	// could inject build tags or an overlay into the matched binary.
	cmd.Env = append(cmd.Environ(), "GOWORK="+filepath.Join(root, "go.work"),
		"GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "GOFLAGS=-trimpath")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build spanalyzer: %w", err)
	}
	v, err := exec.Command(bin, "version").Output()
	if err != nil {
		return fmt.Errorf("spanalyzer version: %w", err)
	}
	return validateVersion(v, commit)
}

func bundle(dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%s already exists", dst)
	} else if !os.IsNotExist(err) {
		return err
	}
	commit, err := revision()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "spanalyzer-build-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	name := "spanalyzer"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(tmp, name)
	if err := build(bin, commit); err != nil {
		return err
	}
	if after, err := revision(); err != nil {
		return err
	} else if after != commit {
		return fmt.Errorf("HEAD changed during the build")
	}
	// Use the same immutable revision for all examples and skills.
	args := append([]string{"archive", "--format=tar", commit, "--"}, inputs...)
	archive := exec.Command("git", args...)
	archive.Stderr = os.Stderr
	src, err := archive.Output()
	if err != nil {
		return fmt.Errorf("read bundle inputs: %w", err)
	}
	out, err := os.CreateTemp(filepath.Dir(dst), ".spanalyzer-*.tar.gz")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(out.Name()) }()
	if err := pack(out, bin, commit, bytes.NewReader(src)); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	// Publish the complete file without overwriting a concurrent writer.
	if err := os.Link(out.Name(), dst); err != nil {
		return fmt.Errorf("publish archive with a hard link: %w", err)
	}
	return nil
}

func pack(out io.Writer, bin, commit string, src io.Reader) error {
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	var sums bytes.Buffer
	add := func(name string, mode, size int64, r io.Reader) error {
		h := &tar.Header{Name: "spanalyzer/" + name, Mode: mode, Size: size, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		hash := sha256.New()
		if _, err := io.CopyN(io.MultiWriter(tw, hash), r, size); err != nil {
			return err
		}
		if name != "SHA256SUMS" {
			fmt.Fprintf(&sums, "%x  %s\n", hash.Sum(nil), name)
		}
		return nil
	}

	f, err := os.Open(bin)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := add("bin/"+filepath.Base(bin), 0755, info.Size(), f); err != nil {
		return err
	}
	m, err := json.MarshalIndent(manifest{"spanalyzer.bundle/v0alpha1", commit, runtime.GOOS, runtime.GOARCH}, "", "  ")
	if err != nil {
		return err
	}
	m = append(m, '\n')
	if err := add("manifest.json", 0644, int64(len(m)), bytes.NewReader(m)); err != nil {
		return err
	}
	pending := make(map[string]bool, len(inputs))
	for _, path := range inputs {
		pending[path] = true
	}
	tr := tar.NewReader(src)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir || h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if h.Typeflag != tar.TypeReg || !pending[h.Name] {
			return fmt.Errorf("unexpected archive entry %q", h.Name)
		}
		delete(pending, h.Name)
		if err := add(h.Name, 0644, h.Size, tr); err != nil {
			return err
		}
	}
	for name := range pending {
		return fmt.Errorf("missing bundle input %q", name)
	}
	if err := add("SHA256SUMS", 0644, int64(sums.Len()), &sums); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestVersionGuard(t *testing.T) {
	const stamp = `{"module":"github.com/apstndb/spanalyzer/cmd","vcs":{"revision":"abc","modified":false}}`
	if err := validateVersion([]byte(stamp), "abc"); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{
		"{", "{}", strings.ReplaceAll(stamp, "/cmd", ""),
		strings.ReplaceAll(stamp, "abc", "other"),
		strings.ReplaceAll(stamp, "false", "true"),
		strings.ReplaceAll(stamp, "false", "null"),
		strings.ReplaceAll(stamp, `,"modified":false`, ""),
	} {
		if validateVersion([]byte(in), "abc") == nil {
			t.Fatalf("accepted stamp %s", in)
		}
	}
}

func inputTar(t *testing.T, names []string, symlink bool) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for i, name := range names {
		h := &tar.Header{Name: name, Mode: 0644, Size: int64(len(name)), Typeflag: tar.TypeReg}
		if symlink && i == 0 {
			h.Size, h.Typeflag, h.Linkname = 0, tar.TypeSymlink, "outside"
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := io.WriteString(w, name); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func TestBundle(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "spanalyzer")
	if err := os.WriteFile(bin, []byte("binary"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{inputs[1:], append(slices.Clone(inputs), inputs[1]), append(slices.Clone(inputs), "unrelated.sql")} {
		if err := pack(io.Discard, bin, "abc", inputTar(t, bad, false)); err == nil {
			t.Fatal("accepted missing, duplicate or unrelated input")
		}
	}
	if err := pack(io.Discard, bin, "abc", inputTar(t, inputs, true)); err == nil {
		t.Fatal("accepted symlink")
	}
	var out bytes.Buffer
	if err := pack(&out, bin, "abc", inputTar(t, inputs, false)); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var sums bytes.Buffer
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		name, ok := strings.CutPrefix(h.Name, "spanalyzer/")
		if !ok || seen[name] {
			t.Fatalf("bad entry %q", h.Name)
		}
		seen[name] = true
		if name != "SHA256SUMS" {
			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(b), name)
		}
		switch name {
		case "bin/spanalyzer":
			if h.Mode != 0755 || string(b) != "binary" {
				t.Fatalf("invalid binary %v", h)
			}
		case "manifest.json":
			var m manifest
			if json.Unmarshal(b, &m) != nil || m.Revision != "abc" || m.Version != "spanalyzer.bundle/v0alpha1" || m.OS == "" || m.Arch == "" {
				t.Fatalf("bad manifest %s", b)
			}
		case "SHA256SUMS":
			if string(b) != sums.String() || len(seen) != len(inputs)+3 {
				t.Fatal("bad checksum list")
			}
		default:
			if !slices.Contains(inputs, name) || string(b) != name || h.Mode != 0644 {
				t.Fatalf("unexpected input %s", name)
			}
		}
	}
	if len(seen) != len(inputs)+3 || !seen["SHA256SUMS"] {
		t.Fatalf("missing entries %v", seen)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := bundle(bin); err == nil {
		t.Fatal("existing output accepted")
	}
	if b, err := os.ReadFile(bin); err != nil || string(b) != "binary" {
		t.Fatalf("changed output: %q %v", b, err)
	}
}

func TestCheckoutInputs(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.work")); os.IsNotExist(err) {
		t.Skip("standalone tools module without the source workspace")
	}
	for _, name := range inputs {
		st, err := os.Lstat(filepath.Join(root, name))
		if err != nil || !st.Mode().IsRegular() {
			t.Errorf("missing or non-regular input %q: %v", name, err)
		}
	}
	skills, err := filepath.Glob(filepath.Join(root, "skills", "*", "SKILL.md"))
	if err != nil || len(skills) == 0 {
		t.Fatalf("no skills: %v", err)
	}
	for _, file := range skills {
		name, err := filepath.Rel(root, file)
		if err != nil || !slices.Contains(inputs, filepath.ToSlash(name)) {
			t.Errorf("unbundled skill %q: %v", file, err)
		}
	}
}

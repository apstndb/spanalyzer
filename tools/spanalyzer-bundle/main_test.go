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
	"os/exec"
	"path/filepath"
	"regexp"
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
	// Skills can grow supporting files or refer to additional examples.
	// Report drift for review, never add files to a release automatically.
	example := regexp.MustCompile(`(?:cmd/spanalyzer/)?testdata/[a-zA-Z0-9_./-]+`)
	err := filepath.WalkDir(filepath.Join(root, "skills"), func(file string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return err
		}
		name, err := filepath.Rel(root, file)
		if err != nil || !slices.Contains(inputs, filepath.ToSlash(name)) {
			t.Errorf("unbundled skill file %q: %v", file, err)
		}
		if d.Name() != "SKILL.md" {
			return nil
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		for _, path := range example.FindAllString(string(b), -1) {
			checkExample(t, root, name, strings.TrimSuffix(path, "."))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkExample(t *testing.T, root, skill, path string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		if !slices.Contains(inputs, path) {
			t.Errorf("%s needs unbundled example %s", skill, path)
		}
		return
	}
	// The experiment examples set a shell variable to a fixture directory.
	entries, err := os.ReadDir(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if !slices.Contains(inputs, path+"/"+entry.Name()) {
			t.Errorf("%s references a directory with an unbundled entry %s/%s", skill, path, entry.Name())
		}
	}
}

func TestCleanRevision(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	// Keep the fixture independent of global ignore files and commit hooks.
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"} {
		if _, ok := os.LookupEnv(key); ok {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Chdir(t.TempDir())
	run := func(args ...string) string {
		t.Helper()
		out, err := git(args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q", "--template=")
	write(".gitignore", "ignored.go\n")
	run("add", ".gitignore")
	run("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "fixture")
	write("ignored.go", "invalid")
	want := run("rev-parse", "HEAD")
	if got, err := revision(); err != nil || got != want {
		t.Fatalf("clean checkout got %s, %v", got, err)
	}
	dst := filepath.Join(t.TempDir(), "source")
	if err := snapshot(dst); err != nil {
		t.Fatal(err)
	}
	if got := run("-C", dst, "rev-parse", "HEAD"); got != want {
		t.Fatalf("snapshot got revision %s", got)
	}
	if _, err := os.Lstat(filepath.Join(dst, "ignored.go")); !os.IsNotExist(err) {
		t.Fatalf("snapshot should exclude ignored source: %v", err)
	}
	t.Run("subdirectory", func(t *testing.T) {
		if err := os.Mkdir("subdir", 0700); err != nil {
			t.Fatal(err)
		}
		t.Chdir("subdir")
		if _, err := revision(); err == nil || !strings.Contains(err.Error(), "root") {
			t.Errorf("subdirectory: %v", err)
		}
	})
	write("extra", "untracked")
	if _, err := revision(); err == nil {
		t.Fatal("accepted untracked file")
	}
	if err := os.Remove("extra"); err != nil {
		t.Fatal(err)
	}
	write(".gitignore", "new contents")
	if _, err := revision(); err == nil {
		t.Fatal("accepted dirty checkout")
	}
	run("add", ".gitignore")
	if _, err := revision(); err == nil {
		t.Fatal("accepted staged changes")
	}
}

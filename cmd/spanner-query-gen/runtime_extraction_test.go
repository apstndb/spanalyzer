package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apstndb/spanemuboost"
)

func TestUnusedOmniTag(t *testing.T) {
	deps := defaultPlanReportRuntimeDeps()
	deps.HostGOARCH = "amd64"
	deps.NewAttachedRuntime = nil
	deps.NewColdStartRuntime = nil
	deps.InspectOmniEndpoint = func() (bool, error) { return false, nil }
	opts := planReportOptions{OmniTag: "2026.r5.2"}
	if err := validateUnusedOmniTag(opts, deps); err != nil {
		t.Fatal(err)
	}
	if err := validateUnusedOmniTag(planReportOptions{OmniTag: "unknown-tag"}, deps); err == nil {
		t.Fatal("unknown pin accepted")
	}
	deps.InspectOmniEndpoint = func() (bool, error) { return true, nil }
	if err := validateUnusedOmniTag(opts, deps); err == nil {
		t.Fatal("accepted tag with attached runtime")
	}
	if err := validateUnusedOmniTag(planReportOptions{}, planReportRuntimeDeps{}); err != nil {
		t.Fatal(err)
	}
}

func TestOmniTagSelection(t *testing.T) {
	for _, arch := range []string{"arm64", "amd64"} {
		t.Run(arch, func(t *testing.T) {
			deps := defaultPlanReportRuntimeDeps()
			deps.HostGOARCH = arch
			deps.InspectOmniEndpoint = func() (bool, error) { return false, nil }
			calls := 0
			deps.NewColdStartRuntime = func(image string) (spanemuboost.RuntimeHandle, error) { calls++; return nil, nil }
			for _, tag := range []string{"2026.r5.2", "2026.r6"} {
				selected, err := selectPlanReportRuntime(planReportOptions{OmniTag: tag}, "", deps)
				if err != nil || selected.Identity.Version != tag || selected.Identity.ImageDigest == "" || !strings.HasSuffix(selected.Image, ":"+tag+"@"+selected.Identity.ImageDigest) {
					t.Fatalf("selected %+v, %v", selected, err)
				}
			}
			data, err := os.ReadFile("internal/runtimepins/pins.generated.json")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "custom.json")
			writeTestFile(t, path, strings.ReplaceAll(string(data), "2026.r5.2", "testbuild"))
			custom, err := selectPlanReportRuntime(planReportOptions{OmniTag: "testbuild", RuntimeTargets: path}, "", deps)
			if err != nil || custom.Identity.Version != "testbuild" {
				t.Fatalf("custom %+v, %v", custom, err)
			}
			for _, o := range []planReportOptions{
				{OmniTag: "latest"}, {OmniTag: "2026.r5.2", RuntimeTargets: path},
				{OmniTag: "2026.r5.2", Identity: planReportBackendIdentity{Version: "2026.r4-lts.3", Source: planReportIdentitySourceManual}},
			} {
				if _, err := selectPlanReportRuntime(o, "", deps); err == nil {
					t.Fatalf("accepted %+v", o)
				}
			}
			deps.InspectOmniEndpoint = func() (bool, error) { return true, nil }
			deps.NewAttachedRuntime = nil
			if _, err := selectPlanReportRuntime(planReportOptions{OmniTag: "2026.r5.2"}, "", deps); err == nil || !strings.Contains(err.Error(), "--omni-tag") {
				t.Fatalf("attached: %v", err)
			}
			if calls != 3 {
				t.Fatalf("started %d runtimes", calls)
			}
		})
	}
}

func TestProfileExtractionPreflight(t *testing.T) {
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	dir := t.TempDir()
	file := func(name, body string) string { p := filepath.Join(dir, name); writeTestFile(t, p, body); return p }
	work := file("work.json", `{"version":"v1alpha1","pairs":[{"case_id":"one","baseline_sql":"SELECT 1","candidate_sql":"SELECT 2","bindings":{}}]}`)
	fixture := file("seed.json", `{"version":"v1alpha1","ddl":["CREATE TABLE T (K INT64) PRIMARY KEY(K)"],"seed":[]}`)
	manifest := file("manifest.json", fmt.Sprintf(`{"version":"v1alpha1","origins":[{"target_id":"candidate/one","source":"file.sql","fidelity":"verbatim","sql_sha256":"%s"}]}`, planReportDigest("SELECT 1")))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--capture", work, "--database", "unused", "--extraction-manifest", manifest}, "digest does not match"},
		{[]string{"--capture", work, "--fixture", fixture, "--extraction-manifest", manifest}, "digest does not match"},
		{[]string{"--baseline", "a", "--candidate", "b", "--extraction-manifest", manifest}, "requires --capture or --cases"},
		{[]string{"--capture", work, "--database", "unused", "--omni-tag", "2026.r5.2"}, "requires --fixture"},
		{[]string{"--capture", work, "--fixture", fixture, "--omni-tag", "unknown-tag"}, "is not pinned"},
	} {
		var out bytes.Buffer
		err := run(append([]string{"profile-compare"}, tc.args...), &out, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("%v: %v, output=%d", tc.args, err, out.Len())
		}
	}
	e, err := loadExtraction(manifest)
	if err != nil {
		t.Fatal(err)
	}
	pairs := []preparedProfilePair{{profileWorkloadPair: profileWorkloadPair{CaseID: "one", Baseline: "SELECT 2", Candidate: "SELECT 1", CandidateExecution: "SELECT 2"}}}
	if err = e.checkWorkload(pairs); err != nil {
		t.Fatal(err)
	}
	if err = e.checkWorkload(append(pairs, pairs...)); err == nil {
		t.Fatal("accepted ambiguous case")
	}
}

func TestProfileExtractionSelectedTemplate(t *testing.T) {
	dir, config := profileConfigFixture(t)
	path := filepath.Join(dir, "cases.json")
	writeTestFile(t, path, `{"version":"v1alpha1","cases":[{"case_id":"a","target":"query/Filtered/variant/KG5vbmUp","values":{"min":"3"}}]}`)
	const sql = "SELECT Id FROM Samples WHERE Seq > @min /*?optional:payload*/ AND Payload = @payload /*?end*/"
	e := &extractionEvidence{extractionManifest: extractionManifest{Origins: []sqlOrigin{{TargetID: "query/Filtered", TemplateSHA256: planReportDigest(sql), OriginalSQL: sql}}}}
	runCases := func() error {
		_, _, err := profileConfigPairs(profileConfigInput{ConfigPath: config, Catalog: "app", CasesPath: path, Extraction: e}, filepath.Join(dir, "base.sql"), filepath.Join(dir, "indexed.sql"))
		return err
	}
	if err := runCases(); err != nil {
		t.Fatal(err)
	}
	e.Origins[0].OriginalSQL += " "
	if err := runCases(); err == nil {
		t.Fatal("accepted stale template")
	}
	e.Origins[0] = sqlOrigin{TargetID: "query/Payload", SQLSHA256: planReportDigest("SELECT Payload FROM Samples WHERE Seq = @seq")}
	if err := runCases(); err == nil {
		t.Fatal("accepted unselected target")
	}
}

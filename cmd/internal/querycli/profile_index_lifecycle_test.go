package querycli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// Check both README invocations without a runtime. As in the shell example,
// split the first fixture into a seed and a baseline for the schema matrix.
func TestProfileIndexLifecycleExample(t *testing.T) {
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	const dir = "../../spanner-query-gen/testdata/profile_index_lifecycle/"
	controls, err := prepareSeededProfiles(profileSeededOptions{
		FixturePath: dir + "existing.json", WorkloadPath: dir + "controls.json",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !controls.fixture.Analyze || len(controls.pairs) != 2 {
		t.Fatal("expected two controls on one analyzed fixture")
	}

	tmp := t.TempDir()
	base, sparse := filepath.Join(tmp, "existing.sql"), filepath.Join(tmp, "sparse.json")
	seed := controls.fixture.profileSeedFixture
	writeTestFile(t, base, strings.Join(seed.DDL, ";\n")+";\n")
	seed.DDL = nil
	data, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, sparse, string(data))

	for _, fixture := range []string{sparse, dir + "dense.json"} {
		candidates, err := prepareSchemaProfileComparisons(profileSchemaPairOptions{
			FixturePath: fixture, BaselineDDL: base, WorkloadPath: dir + "workload.json",
			Optimizer:          profileOptimizerRequest{Version: "9", Source: profileOptimizerSourceFlag},
			MeasureCommitStats: true, MutationScenariosPath: dir + "writes.json",
		}, []string{dir + "stored.sql", dir + "overlap.sql", dir + "replaced.sql"})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range candidates {
			if !c.fixture.Analyze || len(c.pairs) != 2 || c.eligible != 1 || len(c.scenarios) != 1 {
				t.Errorf("%s with %s: expected ANALYZE, a read, a commit probe and a Mutation API scenario", fixture, c.options.CandidateDDL)
			}
		}
	}
}

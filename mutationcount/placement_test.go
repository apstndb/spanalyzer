package mutationcount

import "testing"

func TestFinalPlacementAndTTL(t *testing.T) {
	const script = `CREATE TABLE P(Id INT64 NOT NULL, LastSeen TIMESTAMP) PRIMARY KEY(Id);
CREATE TABLE C(Id INT64 NOT NULL, Seq INT64 NOT NULL) PRIMARY KEY(Id,Seq), INTERLEAVE IN PARENT P;
ALTER TABLE P ADD ROW DELETION POLICY (OLDER_THAN(LastSeen, INTERVAL 10 DAY));
ALTER TABLE P REPLACE ROW DELETION POLICY (OLDER_THAN(LastSeen, INTERVAL 20 DAY));
ALTER TABLE P DROP ROW DELETION POLICY;
ALTER TABLE C SET ON DELETE CASCADE;`
	for _, tc := range []struct {
		sql string
		n   int
	}{{"", 1}, {"ALTER TABLE C SET INTERLEAVE IN P;", 0}, {"ALTER TABLE C SET ON DELETE NO ACTION;", 0}} {
		a := mutationTestAnalyzer(t, script+tc.sql)
		if got := a.schema.cascadeDescendants("P"); len(got) != tc.n {
			t.Fatalf("descendants after %s: %v", tc.sql, got)
		}
		r, err := a.AnalyzeDML([]string{"INSERT INTO P(Id) VALUES (1)"}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		assertMutationInterval(t, r.Bounds.Count, 1, mutationTestInt(1))
	}
}

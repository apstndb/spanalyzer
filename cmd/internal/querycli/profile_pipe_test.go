package querycli

import "testing"

func TestProfilePipeInputs(t *testing.T) {
	const sql = "@{OPTIMIZER_VERSION=7} FROM X |> ORDER BY K |> EXTEND K AS v"
	pair := profileWorkloadPair{CaseID: "pipe", Bindings: profileBindings{}, Baseline: "SELECT K FROM X", Candidate: sql}
	prepared, err := prepareProfilePair(pair, false)
	if err != nil || prepared.dml != "" {
		t.Fatalf("prepared %v, %v", prepared, err)
	}
	if hint, found, err := profileStatementHint(sql, "OPTIMIZER_VERSION"); err != nil || !found || hint != "7" {
		t.Fatalf("hint %q, %t, %v", hint, found, err)
	}
	for _, bad := range []string{"FROM X |> ORDER BY K; DELETE FROM X WHERE TRUE", "FROM X |> INSERT INTO T", "FROM X |> EXTEND @unbound AS v"} {
		pair.CandidateExecution = bad
		for _, writes := range []bool{false, true} {
			if _, err := prepareProfilePair(pair, writes); err == nil {
				t.Errorf("accepted %q, writes=%t", bad, writes)
			}
		}
	}
}

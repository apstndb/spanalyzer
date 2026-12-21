package mutationcount_test

import (
	"fmt"

	"github.com/apstndb/spanalyzer/mutationcount"
)

func ExampleAnalyzer_PredictBackingIndexes() {
	a, err := mutationcount.NewFromDDL(`
CREATE TABLE CodeDomain(Code STRING(12) NOT NULL) PRIMARY KEY(Code);
CREATE TABLE Events(Shard INT64 NOT NULL, Id INT64 NOT NULL, Code STRING(12),
  CONSTRAINT EventsCodeRef FOREIGN KEY(Code) REFERENCES CodeDomain(Code))
  PRIMARY KEY(Shard, Id);`)
	if err != nil {
		panic(err)
	}
	p := a.PredictBackingIndexes()
	for _, idx := range p.Indexes {
		fmt.Println(idx.Table, idx.Keys, idx.Implicit)
		fmt.Println(idx.Constraints, idx.Unique, idx.NullFiltered)
	}
	fmt.Println("Unresolved sides", len(p.Unresolved))
	// Output:
	// Events [Code] [Shard Id]
	// [EventsCodeRef:referencing] false true
	// Unresolved sides 0
}

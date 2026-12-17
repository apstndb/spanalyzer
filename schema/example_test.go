package schema_test

import (
	"fmt"

	"github.com/apstndb/spanalyzer/schema"
)

func ExampleIndex_ContainsColumns() {
	index := schema.Index{
		Keys:          []schema.Key{{Name: "Tenant"}, {Expression: "LOWER(Email)"}},
		Implicit:      []schema.Key{{Name: "Id"}},
		StoredColumns: []string{"CreatedAt"},
	}

	fmt.Println(index.ContainsColumns("Tenant", "Id", "CreatedAt"))
	fmt.Println(index.ContainsColumns("Email"))
	// Output:
	// true
	// false
}

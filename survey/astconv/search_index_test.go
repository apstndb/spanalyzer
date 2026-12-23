package astconv

import (
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/survey/infoschem"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

func searchIndexColumn(name, typ string, position *int64, ordering *string) *infoschem.IndexColumn {
	col := &infoschem.IndexColumn{TableName: "Albums", IndexName: "ByText", ColumnName: name, OrdinalPosition: position, ColumnOrdering: ordering}
	if typ != "" {
		col.SpannerType = new(typ)
	}
	return col
}

func TestSearchIndexFromLiveColumns(t *testing.T) {
	// Managed INDEX_COLUMNS reports an ordinal but no ordering for a TOKENLIST.
	// The AST-to-metadata round trip used to set an ordering and mask the bug.
	for _, tt := range []struct {
		name             string
		partition, order []string
		cols             []*infoschem.IndexColumn
		want             string
	}{
		{"plain", nil, nil, []*infoschem.IndexColumn{searchIndexColumn("Tokens", "TOKENLIST", new(int64(1)), nil)}, "CREATE SEARCH INDEX ByText ON Albums(Tokens)"},
		{"projected token without type", nil, nil, []*infoschem.IndexColumn{searchIndexColumn("Tokens", "", new(int64(1)), nil)}, "CREATE SEARCH INDEX ByText ON Albums(Tokens)"},
		{"multiple tokens, stored and physical keys", []string{"Tenant"}, []string{"Rank"}, []*infoschem.IndexColumn{
			searchIndexColumn("Tenant", "INT64", new(int64(3)), new("ASC")), searchIndexColumn("T2", "TOKENLIST", new(int64(2)), nil),
			searchIndexColumn("Body", "STRING(MAX)", nil, nil), searchIndexColumn("T1", "TOKENLIST", new(int64(1)), nil),
			searchIndexColumn("Rank", "INT64", new(int64(4)), new("DESC")),
		}, "CREATE SEARCH INDEX ByText ON Albums(T1, T2) STORING (Body) PARTITION BY Tenant ORDER BY Rank DESC"},
		{"raw reserved order key with direction", nil, []string{"Order DESC"}, []*infoschem.IndexColumn{
			searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Order", "INT64", new(int64(2)), new("DESC")),
		}, "CREATE SEARCH INDEX ByText ON Albums(T) ORDER BY `Order` DESC"},
		{"live explicit ASC normalizes to default", nil, []string{"Rank ASC"}, []*infoschem.IndexColumn{
			searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Rank", "INT64", new(int64(2)), new("ASC")),
		}, "CREATE SEARCH INDEX ByText ON Albums(T) ORDER BY Rank"},
		{"quoted ascending order key", nil, []string{"Order"}, []*infoschem.IndexColumn{
			searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Order", "INT64", new(int64(2)), new("ASC")),
		}, "CREATE SEARCH INDEX ByText ON Albums(T) ORDER BY `Order`"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			idx := &infoschem.Index{TableName: "Albums", IndexName: "ByText", IndexType: "SEARCH", SearchPartitionBy: tt.partition, SearchOrderBy: tt.order}
			schema := &Schema{Indexes: []*infoschem.Index{idx}, IndexColumns: tt.cols}
			got, err := schema.ToDDLStatements()
			if err != nil || len(got) != 1 {
				t.Fatalf("ToDDLStatements() returned %d statements, %v", len(got), err)
			}
			if sql := got[0].SQL(); sql != tt.want {
				t.Errorf("got %s\nwant %s", sql, tt.want)
			}
			sql, err := schema.ToDDLStrings()
			if err != nil || !slices.Equal(sql, []string{tt.want}) {
				t.Errorf("ToDDLStrings() = %q, %v; want %q", sql, err, tt.want)
			}
		})
	}
}

func TestSearchIndexTokenMetadataFromAST(t *testing.T) {
	ddl, err := memefish.ParseDDL("", "CREATE SEARCH INDEX ByText ON Albums(T) STORING (Body)")
	if err != nil {
		t.Fatal(err)
	}
	schema, err := FromDDLStatements([]ast.DDL{ddl})
	if err != nil {
		t.Fatal(err)
	}
	key, stored := schema.IndexColumns[0], schema.IndexColumns[1]
	if ptrStr(key.SpannerType) != "TOKENLIST" || key.OrdinalPosition == nil || *key.OrdinalPosition != 1 || key.ColumnOrdering != nil || stored.OrdinalPosition != nil {
		t.Fatalf("unexpected token and stored metadata: %+v, %+v", key, stored)
	}
}

func TestSearchIndexFromHistoricalASTMetadata(t *testing.T) {
	ddls, err := memefish.ParseDDLs("", `CREATE TABLE Albums (
		Id INT64 NOT NULL,
		Rank INT64 NOT NULL,
		Body STRING(MAX),
		Tokens TOKENLIST AS (TOKENIZE_FULLTEXT(Body)) HIDDEN,
	) PRIMARY KEY (Id);
	CREATE SEARCH INDEX ByText ON Albums(Tokens) STORING (Body) ORDER BY Rank`)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := FromDDLStatements(ddls)
	if err != nil {
		t.Fatal(err)
	}
	for _, idx := range schema.Indexes {
		if idx.IndexName == "ByText" {
			idx.SearchOrderBy = []string{"Rank"}
		}
	}
	for _, column := range schema.IndexColumns {
		if column.IndexName == "ByText" && column.ColumnName == "Tokens" {
			column.SpannerType = nil
			column.ColumnOrdering = new("ASC")
		}
	}
	got, err := schema.ToDDLStrings()
	if err != nil {
		t.Fatal(err)
	}
	want := ddls[1].SQL()
	if len(got) != 2 || got[1] != want {
		t.Fatalf("ToDDLStrings() = %q; want table followed by %q", got, want)
	}
}

func TestSearchIndexImplicitDirectionFromAST(t *testing.T) {
	const sql = "CREATE SEARCH INDEX ByText ON Albums(Tokens) STORING (Tenant, Rank) PARTITION BY Tenant ORDER BY Rank, Id DESC"
	ddl, err := memefish.ParseDDL("", sql)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := FromDDLStatements([]ast.DDL{ddl})
	if err != nil {
		t.Fatal(err)
	}
	if order := schema.Indexes[0].SearchOrderBy; !slices.Equal(order, []string{"Rank ASC", "Id DESC"}) {
		t.Errorf("AST must retain the default direction for a bare key, got %v", order)
	}
	if got, err := schema.ToDDLStrings(); err != nil || !slices.Equal(got, []string{sql}) {
		t.Errorf("ToDDLStrings() = %v, %v, want %q", got, err, sql)
	}
}

func TestSearchIndexInvalidPartitionRole(t *testing.T) {
	for _, name := range []string{"T", "Body"} {
		idx := &infoschem.Index{TableName: "Albums", IndexName: "ByText", IndexType: "SEARCH", SearchPartitionBy: []string{name}}
		schema := &Schema{Indexes: []*infoschem.Index{idx}, IndexColumns: []*infoschem.IndexColumn{
			searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil),
			searchIndexColumn("Body", "STRING(MAX)", nil, nil),
		}}
		if name == "Body" {
			schema.IndexColumns[1].ColumnOrdering = new("ASC")
		}
		if got, err := schema.ToDDLStatements(); err == nil || got != nil || !strings.Contains(err.Error(), idx.IndexName) {
			t.Errorf("partition role for %q returned %v, %v", name, got, err)
		}
	}
}

func TestSearchIndexIncompleteMetadata(t *testing.T) {
	for _, tc := range []struct {
		name  string
		order []string
		cols  []*infoschem.IndexColumn
	}{
		{"zero ordinal", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(0)), nil)}},
		{"negative ordinal", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(-1)), nil)}},
		{"tied ordinals", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("U", "TOKENLIST", new(int64(1)), nil)}},
		{"duplicate token", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("t", "TOKENLIST", new(int64(2)), nil)}},
		{"conflicting roles", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("T", "", nil, nil)}},
		{"missing token columns", nil, []*infoschem.IndexColumn{searchIndexColumn("Body", "STRING(MAX)", nil, nil)}},
		{"array of tokenlists as key", nil, []*infoschem.IndexColumn{searchIndexColumn("Parts", "ARRAY<TOKENLIST>", new(int64(1)), nil)}},
		{"projected scalar role lost", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Track", "", new(int64(2)), new("ASC"))}},
		{"only an ambiguous untyped ASC key", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "", new(int64(1)), new("ASC"))}},
		{"missing partition or order metadata", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Rank", "INT64", new(int64(2)), new("DESC"))}},
		{"bare order key without row", []string{"Rank"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil)}},
		{"stored order key", []string{"Rank"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Rank", "INT64", nil, new("DESC"))}},
		{"stored order key without ordering", []string{"Rank"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Rank", "INT64", nil, nil)}},
		{"stored column with ordering", nil, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Body", "STRING(MAX)", nil, new("ASC"))}},
		{"token order key", []string{"T DESC"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil)}},
		{"order key without direction", []string{"Rank"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Rank", "INT64", new(int64(2)), nil)}},
		{"two keys in one item", []string{"Rank, Extra"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil)}},
		{"order expression", []string{"Rank + 1"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil)}},
		{"order collation", []string{"Rank COLLATE 'und:ci'"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil)}},
		{"duplicate order column", []string{"Rank", "`rank`"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil)}},
		{"order with stray clause", []string{"Rank WHERE Rank IS NOT NULL"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil)}},
		{"conflicting order directions", []string{"Rank ASC"}, []*infoschem.IndexColumn{searchIndexColumn("T", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Rank", "INT64", new(int64(2)), new("DESC"))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := &infoschem.Index{TableName: "Albums", IndexName: "ByText", IndexType: "SEARCH_INDEX", SearchOrderBy: tc.order}
			schema := &Schema{Indexes: []*infoschem.Index{idx}, IndexColumns: tc.cols}
			got, err := schema.ToDDLStrings()
			if err == nil || got != nil || !strings.Contains(err.Error(), idx.IndexName) {
				t.Fatalf("got %v, %v; expected an error naming the index", got, err)
			}
		})
	}
}

func TestSearchIndexUnnestExport(t *testing.T) {
	// These two index definitions are verbatim from the November 27 managed GetDatabaseDdl receipt.
	plain := &infoschem.Index{TableName: "Albums", IndexName: "AlbumsPlain", IndexType: "SEARCH"}
	array := &infoschem.Index{TableName: "Albums", IndexName: "AlbumsByTrack", IndexType: "SEARCH", SearchUnnest: []string{"Tracks Track"}, SearchPartitionBy: []string{"Track"}}
	schema := &Schema{Indexes: []*infoschem.Index{plain, array}}
	for _, idx := range schema.Indexes {
		key := searchIndexColumn("Tokens", "TOKENLIST", new(int64(1)), nil)
		key.IndexName = idx.IndexName
		schema.IndexColumns = append(schema.IndexColumns, key)
	}
	alias := searchIndexColumn("Track", "STRING(MAX)", new(int64(2)), new("ASC"))
	alias.IndexName = array.IndexName
	schema.IndexColumns = append(schema.IndexColumns, alias)
	want := []string{
		"CREATE SEARCH INDEX AlbumsPlain ON Albums(Tokens)",
		"CREATE SEARCH INDEX AlbumsByTrack ON Albums(Tokens) UNNEST(Tracks) AS Track PARTITION BY Track",
	}
	got, err := schema.ToDDLStrings()
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ToDDLStrings() = %q, %v; want %q", got, err, want)
	}
	ddls, err := schema.ToDDLStatements()
	if err == nil || ddls != nil || !strings.Contains(err.Error(), array.IndexName) || !strings.Contains(err.Error(), "UNNEST") {
		t.Fatalf("typed export returned %v, %v; expected an explicit UNNEST error and no partial schema", ddls, err)
	}
}

func TestSearchIndexUnnestNamesAndClauses(t *testing.T) {
	// Clause position and separators follow the DDL reference. Quoted catalog
	// input exercises defensive decoding. The managed receipt has one bare pair.
	idx := &infoschem.Index{
		TableName: "Albums", IndexName: "ByText", IndexType: "SEARCH",
		SearchUnnest: []string{"`tag list` `tag value`", "groups Order"}, SearchPartitionBy: []string{"tag value", "Order"},
		SearchOrderBy: []string{"Rank"}, Filter: new("Rank IS NOT NULL"), ParentTableName: "Parent",
	}
	cols := []*infoschem.IndexColumn{
		searchIndexColumn("T)", "TOKENLIST", new(int64(1)), nil), searchIndexColumn("Track", "STRING(MAX)", nil, nil),
		searchIndexColumn("Rank", "INT64", new(int64(2)), new("DESC")),
	}
	schema := &Schema{Indexes: []*infoschem.Index{idx}, IndexColumns: cols, IndexOptions: []*infoschem.IndexOption{
		{TableName: "Albums", IndexName: "ByText", OptionName: "sort_order_sharding", OptionType: "BOOL", OptionValue: "true"},
	}}
	got, err := schema.ToDDLStrings()
	want := "CREATE SEARCH INDEX ByText ON Albums(`T)`) UNNEST(`tag list`) AS `tag value`, UNNEST(`groups`) AS `Order` STORING (Track) PARTITION BY `tag value`, `Order` ORDER BY Rank DESC WHERE Rank IS NOT NULL, INTERLEAVE IN Parent OPTIONS (sort_order_sharding = true)"
	if err != nil || !slices.Equal(got, []string{want}) {
		t.Fatalf("ToDDLStrings() = %q, %v; want %q", got, err, want)
	}
	for _, pair := range []string{"", "tags", "tags AS item", "tags item;", "tags.item", "tags/* gap */ item", "tags item -- extra", "`x``y`", "`broken item"} {
		t.Run(pair, func(t *testing.T) {
			idx.SearchUnnest = []string{"tags ok", pair}
			sql, err := schema.ToDDLStrings()
			if err == nil || sql != nil || !strings.Contains(err.Error(), "ByText") || !strings.Contains(err.Error(), "SEARCH_UNNEST") {
				t.Fatalf("malformed pair %q returned %v, %v", pair, sql, err)
			}
		})
	}
}

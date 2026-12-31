package querygen

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func externalFixture() []BigQuerySpannerExternalDatasetBinding {
	var binding BigQuerySpannerExternalDatasetBinding
	binding.BigQueryDatasetRef.Dataset = "ds"
	binding.BigQueryDatasetRef.Path = "project.ds"
	for _, name := range []string{"Target", "Other"} {
		binding.ProjectedTables = append(binding.ProjectedTables, BigQuerySpannerExternalDatasetTable{
			Name: "project.ds." + name, BigQueryTable: "project.ds." + name, SpannerTable: name, SourceTable: name, Visible: true,
			Columns: []BigQuerySpannerExternalDatasetColumn{{Name: "Ignored"}, {Name: "id", Visible: true}},
		})
	}
	return []BigQuerySpannerExternalDatasetBinding{binding}
}

func TestQueryReferenceControls(t *testing.T) {
	for _, tt := range []struct {
		name, sql                 string
		parameter, relation, star bool
	}{
		{"plain", "SELECT 1 FROM ds.Target", false, true, false},
		{"wildcard", "SELECT * FROM ds.Target", false, true, true},
		{"qualified", "SELECT x.* FROM ds.Target AS x", false, true, true},
		{"count", "SELECT COUNT(*) FROM ds.Target", false, true, false},
		{"multiply", "SELECT 2 * 3 FROM ds.Target", false, true, false},
		{"param", "SELECT @p FROM ds.Target", true, true, false},
		{"quoted-param", "SELECT @`p` FROM ds.Target", true, true, false},
		{"system", "SELECT @@p FROM ds.Target", false, true, false},
		{"hash", "SELECT 1 FROM ds.Target # * @p", false, true, false},
		{"dash", "SELECT 1 FROM ds.Target -- * @p", false, true, false},
		{"block", "SELECT 1 FROM ds.Target /* * @p */", false, true, false},
		{"escaped", "SELECT 'a\\' @p * b' FROM ds.Target", false, true, false},
		{"quoted", "SELECT 'a @p * b' FROM ds.Target", false, true, false},
		{"triple", "SELECT '''a' @p * b''' FROM ds.Target", false, true, false},
		{"hash-table", "SELECT 1 # ds.Target", false, false, false},
		{"prefix", "SELECT 1 FROM ds.Target_old", false, false, false},
		{"dot", "SELECT 1 FROM ds . Target", false, true, false},
		{"table-in-string", "SELECT 'a\\' ds.Target b'", false, false, false},
		{"triple-table", "SELECT '''a' ds.Target b'''", false, false, false},
		{"real-path", "SELECT 1 FROM `ds.Target`", false, true, false},
		{"no-table", "SELECT 1", false, false, false},
		{"like-name", "SELECT * FROM different.ds.Target", false, false, false},
		{"escaped-path", "SELECT * FROM `ds` . `Target`", false, true, true},
		{"mixed-case", "SELECT @P FROM PROJECT.DS.TARGET", true, true, false},
		{"from-subquery", "SELECT name.* FROM (SELECT * FROM ds.Target) name", false, true, true},
		{"inner-explicit", "SELECT * FROM (SELECT Id FROM ds.Target)", false, true, false},
		{"outer-explicit", "SELECT Id FROM (SELECT * FROM ds.Target)", false, true, false},
		{"exists", "SELECT 1 WHERE EXISTS (SELECT * FROM ds.Target WHERE id=@p)", true, true, false},
		{"dotted-cte", "WITH `ds.Target` AS (SELECT 1) SELECT * FROM ds.Target", false, true, true},
		{"pipe-filter", "FROM ds.Target |> WHERE id = @p", true, true, true},
		{"pipe-select", "FROM ds.Target |> SELECT id", false, true, false},
		{"pipe-aggregate", "FROM ds.Target |> AGGREGATE COUNT(*) AS n", false, true, false},
		{"pipe-narrow", "SELECT * FROM ds.Target |> SELECT id", false, true, false},
		{"pipe-expand", "FROM ds.Target |> SELECT *", false, true, true},
		{"pipe-as", "FROM ds.Target |> AS a |> SELECT a.*", false, true, true},
		{"pipe-no-recover", "SELECT id FROM ds.Target |> SELECT *", false, true, false},
		{"shadow-path", "WITH `ds.Target` AS (SELECT 1) SELECT * FROM `ds.Target`", false, false, false},
		{"nested-cte", "WITH x AS (SELECT * FROM ds.Target) SELECT * FROM (WITH x AS (SELECT 1) SELECT * FROM x)", false, true, false},
		{"cte", "WITH x AS (SELECT * FROM ds.Target) SELECT t.* FROM x t", false, true, true},
		{"cte-explicit", "WITH x AS (SELECT * FROM ds.Target) SELECT Id FROM x", false, true, false},
		{"union", "SELECT 1 UNION ALL SELECT * FROM ds.Target", false, true, true},
		{"struct-star", "SELECT x.info.* FROM ds.Target AS x", false, true, false},
		{"identifier-projection", "SELECT `ds.Target` AS name", false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			query := QueryCodegenQuery{Name: "Probe", Federated: QueryCodegenFederatedQuery{
				Connection: "conn", InnerSQL: "SELECT @p", OuterSQL: tt.sql,
			}, Params: []QueryCodegenParam{{Name: "p"}}}
			scopes, err := queryParamScopes(query)
			if tt.parameter {
				if err == nil || !strings.Contains(err.Error(), "scope is required") {
					t.Fatalf("expected ambiguous scope, got %v, %v", scopes, err)
				}
			} else if err != nil || !slices.Equal(scopes, []string{"inner"}) {
				t.Fatalf("scope = %v, %v", scopes, err)
			}
			rels, exp, err := externalDatasetProjection(tt.sql, externalFixture())
			if err != nil {
				t.Fatal(err)
			}
			if (len(rels) == 1) != tt.relation || len(rels) > 1 || (exp != nil) != tt.star {
				t.Fatalf("relations = %+v, expansion = %+v", rels, exp)
			}
			if tt.relation {
				got := rels[0]
				if got.SQLPath != "project.ds.Target" || !got.ProjectionLoss || got.Projection.SelectedOutputAffected != tt.star {
					t.Fatalf("relation = %+v", got)
				}
			}
		})
	}
}

func TestSelectStarOnlyExpandsItsSources(t *testing.T) {
	for _, tt := range []struct {
		sql     string
		omitted []string
	}{
		{"FROM ds.Target a |> JOIN ds.Other b USING(Id) |> SELECT b.*", []string{"Other.Ignored"}},
		{"SELECT Target.* FROM UNNEST(ARRAY(SELECT AS STRUCT * FROM ds.Target)), ds.Other AS Target", []string{"Other.Ignored"}},
		{"FROM ds.Other AS Target |> EXTEND (SELECT AS STRUCT * FROM ds.Target LIMIT 1) AS s |> SELECT Target.*", []string{"Other.Ignored"}},
		{"FROM ds.Target |> PIVOT(COUNT(*) FOR Id IN (1,2)) AS p |> CROSS JOIN ds.Other |> SELECT p.*", []string{"Target.Ignored"}},
		{"FROM ds.Target |> UNPIVOT (v FOR label IN (v1,v2)) AS p |> CROSS JOIN ds.Other |> SELECT p.*", []string{"Target.Ignored"}},
		{"FROM ds.Target |> PIVOT(COUNT(*) FOR Id IN (1,2)) |> AS p |> CROSS JOIN ds.Other |> SELECT p.*", []string{"Target.Ignored"}},
		{"SELECT a.* FROM ds.Target a JOIN ds.Other b USING(Id)", []string{"Target.Ignored"}},
		{"SELECT b.* EXCEPT (Secret) FROM ds.Target a CROSS JOIN ds.Other b", []string{"Other.Ignored"}},
		{"SELECT * REPLACE (1 AS Id) FROM ds.Target a JOIN ds.Other b USING(Id)", []string{"Other.Ignored", "Target.Ignored"}},
		{"SELECT x.* FROM (SELECT a.* FROM ds.Target a JOIN ds.Other b USING(Id)) x", []string{"Target.Ignored"}},
		{"SELECT * FROM ds.Other WHERE EXISTS (SELECT * FROM ds.Target)", []string{"Other.Ignored"}},
		{"WITH t AS (SELECT * FROM ds.Target) SELECT a.* FROM t a JOIN t b USING(Id), ds.Other", []string{"Target.Ignored"}},
	} {
		relations, exp, err := externalDatasetProjection(tt.sql, externalFixture())
		if err != nil || len(relations) != 2 || exp == nil || !slices.Equal(exp.OmittedColumns, tt.omitted) {
			t.Errorf("%s: relations=%+v, expansion=%+v, err=%v", tt.sql, relations, exp, err)
			continue
		}
		for _, rel := range relations {
			if !rel.ProjectionLoss || rel.Projection.SelectedOutputAffected != slices.Contains(tt.omitted, rel.OmittedColumns[0]) {
				t.Errorf("%s: %+v", tt.sql, rel)
			}
		}
	}
}

func TestSubqueryProjectionOwnership(t *testing.T) {
	for _, tt := range []struct {
		sql      string
		expanded bool
	}{
		{"SELECT ARRAY(SELECT AS STRUCT * FROM ds.Target) AS a", true},
		{"SELECT (SELECT AS STRUCT * FROM ds.Target LIMIT 1) AS a", true},
		{"SELECT * FROM UNNEST(ARRAY(SELECT AS STRUCT * FROM ds.Target))", true},
		{"SELECT a.* FROM UNNEST(ARRAY(SELECT AS STRUCT * FROM ds.Target)) AS a", true},
		{"SELECT 1 FROM UNNEST(ARRAY(SELECT AS STRUCT * FROM ds.Target))", false},
		{"SELECT ARRAY(SELECT id FROM ds.Target)", false},
		{"SELECT o.*, ARRAY(SELECT AS STRUCT * FROM ds.Target) FROM ds.Other o", true},
		{"SELECT * FROM (SELECT ARRAY(SELECT AS STRUCT * FROM ds.Target) a)", true},
		{"SELECT 1 FROM (SELECT ARRAY(SELECT AS STRUCT * FROM ds.Target) a)", false},
		{"FROM ds.Other |> SELECT ARRAY(SELECT AS STRUCT * FROM ds.Target)", true},
		{"FROM ds.Other |> SELECT ARRAY(SELECT AS STRUCT * FROM ds.Target) AS a |> SELECT 1", false},
		{"SELECT EXISTS (SELECT * FROM ds.Target)", false},
		{"SELECT Id IN (SELECT * FROM ds.Target) FROM ds.Other", false},
		{"SELECT * FROM ds.Other WHERE Id IN (SELECT * FROM ds.Target)", false},
		{"SELECT * FROM ds.Other WHERE Id NOT IN (SELECT * FROM ds.Target)", false},
		{"FROM ds.Other |> WHERE Id IN (SELECT * FROM ds.Target)", false},
		{"SELECT * FROM ds.Other WHERE x LIKE ANY (SELECT * FROM ds.Target)", false},
		{"SELECT * FROM ds.Other WHERE (SELECT AS STRUCT * FROM ds.Target LIMIT 1) IS NOT NULL", false},
		{"SELECT * FROM ds.Other a JOIN ds.Other b ON a.Id = (SELECT * FROM ds.Target LIMIT 1)", false},
		{"WITH `a.b` AS (SELECT * FROM ds.Target) SELECT `a.b`.* FROM `a.b`", true},
		{"WITH `a.b` AS (SELECT * FROM ds.Target) SELECT b.* FROM `a.b`", false},
		{"SELECT ds.Target.* FROM ds.Target", true},
		{"SELECT `ds.Target`.* FROM `ds.Target`", true},
		{"SELECT project.ds.Target.* FROM project.ds.Target", true},
		{"SELECT ds.Target.* FROM ds.Target AS ds", false},
		{"UPDATE db.T SET v=1 FROM ds.Target b WHERE T.Id=b.Id", false},
		{"MERGE INTO db.T a USING ds.Target b ON a.Id=b.Id WHEN MATCHED THEN DELETE", false},
		{"SELECT * FROM ML.PREDICT(MODEL db.m, TABLE ds.Target)", false},
		{"SELECT p.* FROM ds.Target PIVOT(COUNT(*) FOR Id IN (1,2)) AS p", true},
		{"WITH RECURSIVE a AS (SELECT * FROM b), b AS (SELECT * FROM ds.Target) SELECT * FROM a", true},
		{"WITH RECURSIVE a AS (SELECT * FROM ds.Target UNION ALL SELECT * FROM a) SELECT * FROM a", true},
		{"WITH RECURSIVE a AS (SELECT Id FROM b), b AS (SELECT * FROM ds.Target) SELECT * FROM a", false},
	} {
		t.Run(tt.sql, func(t *testing.T) {
			relations, exp, err := externalDatasetProjection(tt.sql, externalFixture())
			if err != nil {
				t.Fatal(err)
			}
			for _, rel := range relations {
				if rel.SQLPath == "project.ds.Target" {
					missing := exp != nil && slices.Contains(exp.OmittedColumns, "Target.Ignored")
					if rel.Projection.SelectedOutputAffected != tt.expanded || missing != tt.expanded {
						t.Errorf("affected=%t, omitted=%t, want %t for Target", rel.Projection.SelectedOutputAffected, missing, tt.expanded)
					}
					return
				}
			}
			t.Fatal("missing Target source")
		})
	}
}

func TestFederatedParsedScopes(t *testing.T) {
	q := QueryCodegenQuery{Name: "Probe", Federated: QueryCodegenFederatedQuery{
		Connection: "conn", InnerSQL: "SELECT @id, @both, @@outer_p # @outer_p", OuterSQL: "SELECT @`Outer_P`, @both, @@id FROM __external__",
	}, Params: []QueryCodegenParam{{Name: "Id"}, {Name: "Outer_p"}, {Name: "both", Scope: "OUTER"}, {Name: "unused"}}}
	if got, err := queryParamScopes(q); err != nil || !slices.Equal(got, []string{"inner", "outer", "outer", "inner"}) {
		t.Fatalf("scopes = %v, %v", got, err)
	}
	q.Federated.OuterSQL = "SELECT 'unfinished"
	if _, err := queryParamScopes(q); err == nil {
		t.Error("incomplete SQL inferred a scope")
	}
	if _, _, err := externalDatasetProjection("SELECT * FROM ds.Target WHERE (", externalFixture()); err == nil {
		t.Error("incomplete SQL produced a projection")
	}
}

func TestExternalProjectionUsesQueryCatalog(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "data.sql"), "CREATE TABLE Singers (Id INT64 NOT NULL, Secret INT64 AS (Id+1) STORED HIDDEN) PRIMARY KEY (Id);")
	writeTestFile(t, filepath.Join(dir, "other.sql"), "CREATE TABLE Singers (Id INT64 NOT NULL) PRIMARY KEY (Id);")
	schemas := []QueryCodegenSchema{
		{Name: "data", Dialect: "spanner", DDL: "data.sql"},
		{Name: "other", Dialect: "spanner", DDL: "other.sql"},
	}
	for _, name := range []string{"data", "other"} {
		schemas = append(schemas, QueryCodegenSchema{Name: "bq_" + name, Dialect: "bigquery", SpannerExternalDatasets: []QueryCodegenSpannerExternalDataset{{Dataset: "ds", SpannerSource: name}}})
	}
	plan, err := BuildQueryCodegenPlan(QueryCodegenConfig{Package: "db", Schemas: schemas, Queries: []QueryCodegenQuery{
		{Name: "CountSingers", Catalog: "bq_data", SQL: "SELECT COUNT(*) AS cnt FROM ds . Singers", ResultStruct: "CountRow"},
		{Name: "AllSingers", Catalog: "bq_other", SQL: "SELECT * FROM ds.Singers", ResultStruct: "AllRow"},
	}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	count, all := plan.Queries[0], plan.Queries[1]
	if len(count.Relations) != 1 || !count.Relations[0].ProjectionLoss || count.Relations[0].Projection.SelectedOutputAffected || count.StarExpansion != nil {
		t.Fatalf("count = %+v", count)
	}
	if len(all.Relations) != 1 || all.Relations[0].ProjectionLoss || all.StarExpansion == nil || all.StarExpansion.ProjectionLoss {
		t.Fatalf("all = %+v", all)
	}
}

func TestNestedProjectionReportsHiddenColumn(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "data.sql"), "CREATE TABLE Singers (Id INT64 NOT NULL, Secret INT64 AS (Id+1) STORED HIDDEN) PRIMARY KEY (Id); CREATE TABLE Others (Id INT64 NOT NULL) PRIMARY KEY (Id);")
	schemas := []QueryCodegenSchema{
		{Name: "data", Dialect: "spanner", DDL: "data.sql"},
		{Name: "bq", Dialect: "bigquery", SpannerExternalDatasets: []QueryCodegenSpannerExternalDataset{{Dataset: "ds", SpannerSource: "data"}}},
	}
	for _, tt := range []struct {
		sql      string
		affected bool
	}{
		{"SELECT ARRAY(SELECT AS STRUCT * FROM ds.Singers) AS a", true},
		{"SELECT (SELECT AS STRUCT * FROM ds.Singers LIMIT 1) AS a", true},
		{"SELECT * FROM ds.Others WHERE Id IN (SELECT * FROM ds.Singers)", false},
	} {
		plan, err := BuildQueryCodegenPlan(QueryCodegenConfig{Package: "db", Schemas: schemas, Queries: []QueryCodegenQuery{
			{Name: "Example", Catalog: "bq", SQL: tt.sql, ResultStruct: "Row"},
		}}, dir)
		if err != nil {
			t.Fatal(err)
		}
		exp := plan.Queries[0].StarExpansion
		if exp == nil || exp.Projection.SelectedOutputAffected != tt.affected || slices.Contains(exp.OmittedColumns, "Singers.Secret") != tt.affected {
			t.Errorf("%s: expansion=%+v", tt.sql, exp)
		}
	}
}

func TestFederatedPlaceholderSourceSpan(t *testing.T) {
	bq := QueryCodegenSchema{Dialect: "bigquery", ExternalQueryConnections: []QueryCodegenExternalSchema{{Connection: "conn", SpannerSource: "source"}}}
	render := func(sql string) (string, error) {
		return codegenFederatedQuerySQL(map[string]QueryCodegenSchema{"source": {Dialect: "spanner"}}, bq,
			QueryCodegenFederatedQuery{Connection: "conn", InnerSQL: "SELECT 1 AS id", OuterSQL: sql})
	}
	for _, sql := range []string{
		"SELECT '列 __external__', T.id FROM /* before */ __EXTERNAL__ AS T # __external__",
		"SELECT 'a\\' __external__' FROM __EXTERNAL__",
		"SELECT '''a' __external__''' FROM __EXTERNAL__",
		"SELECT t.id FROM ds.T t JOIN __EXTERNAL__ AS e USING (id)",
		"SELECT 1 FROM (SELECT * FROM __EXTERNAL__)",
	} {
		got, err := render(sql)
		if err != nil || strings.Replace(got, "EXTERNAL_QUERY('conn', 'SELECT 1 AS id')", "__EXTERNAL__", 1) != sql {
			t.Errorf("%s: rendered %q, %v", sql, got, err)
		}
	}
	for _, sql := range []string{
		"SELECT __external__", "SELECT 1 FROM ds.__external__", "SELECT * FROM `__external__`",
		"SELECT 1 # FROM __external__", "SELECT * FROM __external__ CROSS JOIN __external__",
		"SELECT * FROM __external__ WHERE (",
	} {
		if text, err := render(sql); err == nil {
			t.Errorf("%s: unexpected replacement %q", sql, text)
		}
	}
}

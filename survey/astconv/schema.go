package astconv

import (
	"fmt"

	"github.com/apstndb/spanalyzer/survey/infoschem"
	"github.com/cloudspannerecosystem/memefish/ast"
)

// Schema holds all INFORMATION_SCHEMA data needed for DDL reconstruction.
type Schema struct {
	Tables                 []*infoschem.Table
	Columns                []*infoschem.Column
	Indexes                []*infoschem.Index
	IndexColumns           []*infoschem.IndexColumn
	IndexOptions           []*infoschem.IndexOption
	TableConstraints       []*infoschem.TableConstraint
	CheckConstraints       []*infoschem.CheckConstraint
	ReferentialConstraints []*infoschem.ReferentialConstraint
	KeyColumnUsage         []*infoschem.KeyColumnUsage
	ConstraintColumnUsage  []*infoschem.ConstraintColumnUsage
	ConstraintTableUsage   []*infoschem.ConstraintTableUsage
	ColumnOptions          []*infoschem.ColumnOption
	ColumnColumnUsage      []*infoschem.ColumnColumnUsage
	Views                  []*infoschem.View
	ChangeStreams          []*infoschem.ChangeStream
	ChangeStreamTables     []*infoschem.ChangeStreamTable
	ChangeStreamColumns    []*infoschem.ChangeStreamColumn
	ChangeStreamOptions    []*infoschem.ChangeStreamOption
	Sequences              []*infoschem.Sequence
	SequenceOptions        []*infoschem.SequenceOption
	Models                 []*infoschem.Model
	ModelColumns           []*infoschem.ModelColumn
	ModelOptions           []*infoschem.ModelOption
	ModelColumnOptions     []*infoschem.ModelColumnOption
	PropertyGraphs         []*infoschem.PropertyGraph
	Placements             []*infoschem.Placement
	PlacementOptions       []*infoschem.PlacementOption
	Schemata               []*infoschem.Schema
	// DatabaseName is the AST-facing database identity used by ALTER DATABASE.
	// It is never recoverable from INFORMATION_SCHEMA; the loader fills it from
	// the Spanner client's database resource name.
	DatabaseName           string
	DatabaseOptions        []*infoschem.DatabaseOption
	SpannerStatistics      []*infoschem.SpannerStatistic
	Roles                  []*infoschem.Role
	RoleTableGrants        []*infoschem.RoleTableGrant
	RoleColumnGrants       []*infoschem.RoleColumnGrant
	RoleModelGrants        []*infoschem.RoleModelGrant
	RoleRoutineGrants      []*infoschem.RoleRoutineGrant
	RoleChangeStreamGrants []*infoschem.RoleChangeStreamGrant
	RoleGrantees           []*infoschem.RoleGrantee
	SchemaGrants           []*infoschem.SchemaGrant
	SequenceGrants         []*infoschem.SequenceGrant
	AllSchemaGrants        []*infoschem.AllSchemaGrant
	PlacementKeyColumns    []*infoschem.PlacementKeyColumn
	TableSynonyms          []*infoschem.TableSynonym
	Routines               []*infoschem.Routine
	RoutineOptions         []*infoschem.RoutineOption
	Parameters             []*infoschem.Parameter
	LocalityGroups         []*infoschem.LocalityGroup
	LocalityGroupOptions   []*infoschem.LocalityGroupOption
	TableOptions           []*infoschem.TableOption
	ProtoBundleTypes       []string // explicit proto type names; otherwise decoded from SCHEMATA.PROTO_BUNDLE
}

// ToDDLStatements converts all INFORMATION_SCHEMA data into DDL statements.
// Known object dependencies determine the output order, with the existing
// family/name order breaking ties. For example, sequences precede table defaults
// that use them, and SQL functions precede dependent views. Cycles are errors.
// References outside the supplied metadata remain external dependencies: this
// method also supports exporting a partial schema, not just an empty-DB restore.
// Use ToDDLStrings for search indexes with UNNEST, which the current memefish
// AST cannot represent.
func (s *Schema) ToDDLStatements() ([]ast.DDL, error) {
	return s.toDDLStatements(nil)
}

// ToDDLStrings reconstructs GoogleSQL statements in the same dependency order as
// ToDDLStatements. It also renders array-partitioned search indexes from SEARCH_UNNEST.
// An error discards the entire export.
func (s *Schema) ToDDLStrings() ([]string, error) {
	sqlOverrides := make(map[ast.DDL]string)
	ddls, err := s.toDDLStatements(sqlOverrides)
	if err != nil {
		return nil, err
	}
	statements := make([]string, 0, len(ddls))
	for _, ddl := range ddls {
		sql, ok := sqlOverrides[ddl]
		if !ok {
			sql = ddl.SQL()
		}
		statements = append(statements, sql)
	}
	return statements, nil
}

func (s *Schema) toDDLStatements(sqlOverrides map[ast.DDL]string) ([]ast.DDL, error) {
	var ddls []ast.DDL

	steps := []struct {
		name string
		fn   func() ([]ast.DDL, error)
	}{
		{"proto bundle", s.toProtoBundleDDL},
		{"named schemas", s.toSchemasDDL},
		{"database options", s.toDatabaseDDL},
		{"tables", s.toTablesDDL},
		{"indexes", func() ([]ast.DDL, error) { return s.toIndexesDDL(sqlOverrides) }},
		{"vector indexes", s.toVectorIndexesDDL},
		{"views", s.toViewsDDL},
		{"change streams", s.toChangeStreamsDDL},
		{"sequences", s.toSequencesDDL},
		{"models", s.toModelsDDL},
		{"property graphs", s.toGraphsDDL},
		{"placements", s.toPlacementsDDL},
		{"functions", s.toFunctionsDDL},
		{"locality groups", s.toLocalityGroupsDDL},
		{"roles & grants", s.toRolesDDL},
		{"statistics", s.toStatisticsDDL},
	}

	for _, step := range steps {
		out, err := step.fn()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", step.name, err)
		}
		ddls = append(ddls, out...)
	}

	return orderDDLDependencies(ddls)
}

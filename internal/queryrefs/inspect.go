// Package queryrefs collects the syntactic references shared by external
// dataset validation and federated query planning. It does not bind a catalog.
package queryrefs

import (
	"maps"
	"runtime"
	"strings"

	"github.com/goccy/go-googlesql"
)

const (
	Source   = "select_source"
	DML      = "dml_target"
	Metadata = "metadata_target"
)

// Statement owns only Go values. No AST nodes outlive the parser output.
type Statement struct {
	Parameters   map[string]bool
	Target       string
	TargetRole   string
	Placeholders []Placeholder
	relations    map[string]bool // presence records a source, true records a projected star
}

type Placeholder struct {
	Start, End int
	Table      bool
}

// Relation checks both the dataset-relative and fully qualified spelling.
// All parts must match, including the project when present.
func (s *Statement) Relation(dataset, qualified, table string) (role string, expanded bool) {
	for _, prefix := range []string{dataset, qualified} {
		if prefix == "" || table == "" {
			continue
		}
		path := strings.ToLower(prefix + "." + table)
		if path == s.Target {
			return s.TargetRole, false
		}
		if star, ok := s.relations[path]; ok {
			role, expanded = Source, expanded || star
		}
	}
	return role, expanded
}

func (s *Statement) MetadataIn(dataset, qualified string) bool {
	if s.TargetRole != Metadata {
		return false
	}
	for _, prefix := range []string{dataset, qualified} {
		// Require exactly one table or view name after the dataset. A bare
		// table or a different project's name can coincide with the dataset.
		name, ok := strings.CutPrefix(s.Target, strings.ToLower(prefix)+".")
		if ok && prefix != "" && name != "" && !strings.Contains(name, ".") {
			return true
		}
	}
	return false
}

// Inspect parses a complete statement. Never infer missing references from
// a partial parse. The caller handles dialect and catalog validation.
func Inspect(sql string) (*Statement, error) {
	if err := googlesql.Init(); err != nil {
		return nil, err
	}
	lang, err := googlesql.NewLanguageOptions()
	if err != nil {
		return nil, err
	}
	if err := lang.EnableMaximumLanguageFeaturesForDevelopment(); err != nil {
		return nil, err
	}
	opts, err := googlesql.NewParserOptions()
	if err != nil {
		return nil, err
	}
	if err := opts.SetLanguageOptions(lang); err != nil {
		return nil, err
	}
	out, err := googlesql.ParseStatement(sql, opts)
	if err != nil {
		return nil, err
	}
	defer runtime.KeepAlive(out)
	stmt, err := out.Statement()
	if err != nil {
		return nil, err
	}
	s := &Statement{Parameters: map[string]bool{}, relations: map[string]bool{}}
	if err := s.target(stmt); err != nil {
		return nil, err
	}
	if !strings.Contains(strings.ToLower(sql), "__external__") {
		sql = ""
	}
	output, err := s.walk(stmt, sql, scope{})
	if err != nil {
		return nil, err
	}
	s.markExpanded(output)
	return s, nil
}

// Only a top-level target is a write. A joined source stays read-only.
func (s *Statement) target(stmt googlesql.ASTStatementNode) error {
	var path *googlesql.ASTPathExpression
	var err error
	switch n := stmt.(type) {
	case *googlesql.ASTHintedStatement:
		inner, err := n.Statement()
		if err != nil {
			return err
		}
		return s.target(inner)
	case *googlesql.ASTInsertStatement:
		path, err = n.GetTargetPathForNonNested()
		s.TargetRole = DML
	case *googlesql.ASTUpdateStatement:
		path, err = n.GetTargetPathForNonNested()
		s.TargetRole = DML
	case *googlesql.ASTDeleteStatement:
		path, err = n.GetTargetPathForNonNested()
		s.TargetRole = DML
	case *googlesql.ASTMergeStatement:
		path, err = n.TargetPath()
		s.TargetRole = DML
	case *googlesql.ASTTruncateStatement:
		path, err = n.TargetPath()
		s.TargetRole = Metadata
	case *googlesql.ASTDropStatement:
		kind, e := n.SchemaObjectKind()
		if e != nil {
			return e
		}
		if kind != googlesql.SchemaObjectKindKTable && kind != googlesql.SchemaObjectKindKView {
			return nil
		}
		path, err = n.Name()
		s.TargetRole = Metadata
	case googlesql.ASTDdlStatementNode:
		switch n.(type) {
		case *googlesql.ASTCreateTableStatement, *googlesql.ASTAlterTableStatement,
			*googlesql.ASTCreateViewStatement, *googlesql.ASTAlterViewStatement,
			*googlesql.ASTCreateMaterializedViewStatement, *googlesql.ASTAlterMaterializedViewStatement, *googlesql.ASTDropMaterializedViewStatement:
			path, err = n.GetDdlTarget()
			s.TargetRole = Metadata
		default:
			return nil
		}
	default:
		return nil
	}
	if err != nil {
		return err
	}
	s.Target, err = pathName(path)
	return err
}

func pathName(path *googlesql.ASTPathExpression) (string, error) {
	count, err := path.NumNames()
	if err != nil {
		return "", err
	}
	names := make([]string, 0, count)
	for i := range count {
		id, err := path.Name(i)
		if err != nil {
			return "", err
		}
		name, err := id.GetAsString()
		if err != nil {
			return "", err
		}
		names = append(names, name)
	}
	// BigQuery also accepts a whole table path in one quoted identifier.
	return strings.ToLower(strings.Join(names, ".")), nil
}

// A reference keeps its CTE binding rather than copying all of its sources.
// This also handles forward edges and cycles in WITH RECURSIVE.
type source struct {
	path, alias, qualifier string
	via                    *cte
}

type cte struct{ output []source }
type scope map[string]*cte

func (s *Statement) markExpanded(output []source) {
	seen := map[*cte]bool{}
	for len(output) != 0 {
		last := len(output) - 1
		ref := output[last]
		output = output[:last]
		if ref.via == nil {
			s.relations[ref.path] = true
		} else if !seen[ref.via] {
			seen[ref.via] = true
			output = append(output, ref.via.output...)
		}
	}
}

func (s *Statement) table(path *googlesql.ASTPathExpression, ctes scope) (source, error) {
	name, err := pathName(path)
	if err != nil {
		return source{}, err
	}
	parts, err := path.NumNames()
	if err != nil {
		return source{}, err
	}
	// A one-part CTE name may contain a quoted dot. It cannot shadow
	// an actual two-part dataset.table path.
	if parts == 1 && ctes[name] != nil {
		return source{via: ctes[name], alias: name}, nil
	}
	s.relations[name] = false
	return source{path: name, alias: name[strings.LastIndexByte(name, '.')+1:], qualifier: name}, nil
}

// The caller cloned the scope on entry to this query. Only a recursive
// WITH makes its aliases visible before reading the defining queries.
func (s *Statement) with(n *googlesql.ASTWithClause, sql string, ctes scope) error {
	recursive, err := n.Recursive()
	if err != nil {
		return err
	}
	count, err := n.NumChildren()
	if err != nil {
		return err
	}
	names := make([]string, count)
	for i := range count {
		entry, err := n.Entries(i)
		if err != nil {
			return err
		}
		query, err := entry.AliasedQuery()
		if err != nil {
			return err
		}
		if query == nil { // GROUP_ROWS entries are not ordinary query bindings.
			continue
		}
		alias, err := query.Alias()
		if err != nil {
			return err
		}
		name, err := alias.GetAsString()
		if err != nil {
			return err
		}
		names[i] = strings.ToLower(name)
		if recursive {
			ctes[names[i]] = &cte{}
		}
	}
	for i, name := range names {
		entry, err := n.Entries(int32(i))
		if err != nil {
			return err
		}
		output, err := s.walk(entry, sql, ctes)
		if err != nil {
			return err
		}
		if name != "" {
			if !recursive {
				ctes[name] = &cte{}
			}
			ctes[name].output = output
		}
	}
	return nil
}

// Return only sources whose wildcard projection can reach the enclosing
// query. A relation may be read without any of its columns being expanded.
func (s *Statement) walk(node googlesql.ASTNode, sql string, ctes scope) ([]source, error) {
	switch n := node.(type) {
	case *googlesql.ASTQuery:
		ctes = maps.Clone(ctes)
	case *googlesql.ASTWithClause:
		return nil, s.with(n, sql, ctes)
	case *googlesql.ASTParameterExpr:
		id, err := n.Name()
		if err != nil || id == nil {
			return nil, err
		}
		name, err := id.GetAsString()
		if err != nil {
			return nil, err
		}
		s.Parameters[strings.ToLower(name)] = true
		return nil, nil
	case *googlesql.ASTIdentifier:
		if len(sql) > 0 {
			return nil, s.placeholder(n, sql)
		}
		return nil, nil
	}

	count, err := node.NumChildren()
	if err != nil {
		return nil, err
	}
	var inputs, selected []source
	var outputAlias *googlesql.ASTAlias
	for i := range count {
		child, err := node.Child(i)
		if err != nil {
			return nil, err
		}
		refs, err := s.walk(child, sql, ctes)
		if err != nil {
			return nil, err
		}
		// A SELECT list may itself return a struct or an array expanded
		// by an inner star, independent of the outer FROM sources.
		switch op := child.(type) {
		case *googlesql.ASTSelectList:
			selected = refs
		case *googlesql.ASTPivotClause:
			outputAlias, err = op.OutputAlias()
		case *googlesql.ASTUnpivotClause:
			outputAlias, err = op.OutputAlias()
		case *googlesql.ASTPipeSelect:
			// Apply the star to the preceding pipe input. A later projection
			// can discard all columns expanded by an earlier star.
			sel, e := op.Select()
			if e != nil {
				return nil, e
			}
			inputs, err = project(sel, inputs)
			inputs = append(inputs, refs...)
		case *googlesql.ASTPipeAggregate:
			inputs = refs
		case *googlesql.ASTPipeAs, *googlesql.ASTPipePivot, *googlesql.ASTPipeUnpivot:
			alias, e := pipeAlias(op)
			if e != nil {
				return nil, e
			}
			if alias != nil {
				inputs, err = asAlias(inputs, alias)
			}
		default:
			inputs = append(inputs, refs...)
		}
		if err != nil {
			return nil, err
		}
	}
	switch n := node.(type) {
	case *googlesql.ASTTableClause:
		// TABLE arguments are reads. A TVF's result schema is opaque.
		path, err := n.TablePath()
		if err != nil || path == nil {
			return nil, err
		}
		_, err = s.table(path, ctes)
		return nil, err
	case *googlesql.ASTTablePathExpression:
		path, err := n.PathExpr()
		if err != nil {
			return nil, err
		}
		// UNNEST has no path. Keep sources from its array subquery.
		if path != nil {
			ref, err := s.table(path, ctes)
			if err != nil {
				return nil, err
			}
			inputs = []source{ref}
		}
		if outputAlias == nil {
			outputAlias, err = n.Alias()
			if err != nil {
				return nil, err
			}
		}
	case *googlesql.ASTTableSubquery:
		if outputAlias == nil {
			outputAlias, err = n.Alias()
			if err != nil {
				return nil, err
			}
		}
		return asAlias(inputs, outputAlias)
	case *googlesql.ASTExpressionSubquery:
		modifier, err := n.Modifier()
		if err != nil || modifier == googlesql.ASTExpressionSubqueryEnums_ModifierExists {
			return nil, err
		}
		// The resulting value can carry an expanded struct across the
		// boundary, but its inner range names are out of scope there.
		return asAlias(inputs, nil)
	case *googlesql.ASTSelect:
		expanded, err := project(n, inputs)
		return append(expanded, selected...), err
	case *googlesql.ASTInExpression, *googlesql.ASTLikeExpression,
		*googlesql.ASTWhereClause, *googlesql.ASTOnClause, *googlesql.ASTHaving,
		*googlesql.ASTQualify, *googlesql.ASTOrderBy, *googlesql.ASTGroupBy,
		*googlesql.ASTWindowClause, *googlesql.ASTTVF,
		*googlesql.ASTUpdateStatement, *googlesql.ASTMergeStatement, *googlesql.ASTDeleteStatement:
		// These references were visited for provenance and parameters.
		// They do not contribute a wildcard to the enclosing projection.
		return nil, nil
	}
	if outputAlias != nil {
		return asAlias(inputs, outputAlias)
	}
	return inputs, nil
}

// Pipe PIVOT and UNPIVOT attach the alias to the inner clause, while
// their input rows belong to the enclosing pipe sequence.
func pipeAlias(op googlesql.ASTNode) (*googlesql.ASTAlias, error) {
	switch n := op.(type) {
	case *googlesql.ASTPipeAs:
		return n.Alias()
	case *googlesql.ASTPipePivot:
		clause, err := n.PivotClause()
		if err != nil || clause == nil {
			return nil, err
		}
		return clause.OutputAlias()
	case *googlesql.ASTPipeUnpivot:
		clause, err := n.UnpivotClause()
		if err != nil || clause == nil {
			return nil, err
		}
		return clause.OutputAlias()
	}
	return nil, nil
}

func asAlias(inputs []source, alias *googlesql.ASTAlias) ([]source, error) {
	var name string
	if alias != nil {
		text, err := alias.GetAsString()
		if err != nil {
			return nil, err
		}
		name = strings.ToLower(text)
	}
	for i := range inputs {
		inputs[i].alias = name
		inputs[i].qualifier = ""
	}
	return inputs, nil
}

func project(sel *googlesql.ASTSelect, inputs []source) ([]source, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	list, err := sel.SelectList()
	if err != nil || list == nil {
		return nil, err
	}
	count, err := list.NumChildren()
	if err != nil {
		return nil, err
	}
	aliases := map[string]bool{}
	for i := range count {
		col, err := list.Columns(i)
		if err != nil {
			return nil, err
		}
		expr, err := col.Expression()
		if err != nil {
			return nil, err
		}
		var lhs googlesql.ASTExpressionNode
		switch n := expr.(type) {
		case *googlesql.ASTStar, *googlesql.ASTStarWithModifiers:
			return inputs, nil
		case *googlesql.ASTDotStar:
			lhs, err = n.Expr()
		case *googlesql.ASTDotStarWithModifiers:
			lhs, err = n.Expr()
		default:
			continue
		}
		if err != nil {
			return nil, err
		}
		if path, ok := lhs.(*googlesql.ASTPathExpression); ok {
			name, err := pathName(path)
			if err != nil {
				return nil, err
			}
			aliases[name] = true
		}
	}
	var result []source
	for _, ref := range inputs {
		if aliases[ref.alias] || aliases[ref.qualifier] {
			result = append(result, ref)
		}
	}
	return result, nil
}

// Match only unquoted identifiers and preserve exact byte offsets for the
// replacement, even after non-ASCII text.
func (s *Statement) placeholder(id *googlesql.ASTIdentifier, sql string) error {
	name, err := id.GetAsString()
	if err != nil || !strings.EqualFold(name, "__external__") {
		return err
	}
	start, err := id.StartLocation()
	if err != nil {
		return err
	}
	offset, err := start.GetByteOffset()
	if err != nil {
		return err
	}
	lo := int(offset)
	hi := lo + len("__external__")
	if lo < 0 || hi > len(sql) || !strings.EqualFold(sql[lo:hi], "__external__") {
		return nil
	}
	parent, err := id.Parent()
	if err != nil {
		return err
	}
	var table bool
	if path, ok := parent.(*googlesql.ASTPathExpression); ok {
		names, err := path.NumNames()
		if err != nil {
			return err
		}
		owner, err := path.Parent()
		if err != nil {
			return err
		}
		_, ok := owner.(*googlesql.ASTTablePathExpression)
		table = ok && names == 1
	}
	s.Placeholders = append(s.Placeholders, Placeholder{lo, hi, table})
	return nil
}

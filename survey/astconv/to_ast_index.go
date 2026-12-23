package astconv

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/apstndb/spanalyzer/survey/infoschem"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

func qualifiedIndexKey(schema, table, index string) string {
	return schema + "\x00" + table + "\x00" + index
}

func (s *Schema) toIndexesDDL(sqlOverrides map[ast.DDL]string) ([]ast.DDL, error) {
	idxCols := groupBy(s.IndexColumns, func(ic *infoschem.IndexColumn) string {
		return qualifiedIndexKey(ic.TableSchema, ic.TableName, ic.IndexName)
	})
	idxOpts := groupBy(s.IndexOptions, func(io *infoschem.IndexOption) string {
		return qualifiedIndexKey(io.TableSchema, io.TableName, io.IndexName)
	})

	tableCols := groupBy(s.Columns, func(c *infoschem.Column) string {
		return qualifiedTableKey(c.TableSchema, c.TableName)
	})

	var ddls []ast.DDL
	for _, idx := range s.Indexes {
		if idx.IndexName == "PRIMARY_KEY" {
			continue
		}
		if idx.SpannerIsManaged {
			continue
		}
		if isVectorIndexType(idx.IndexType) {
			continue
		}
		if idx.IndexType != "INDEX" && idx.IndexType != "SEARCH" && idx.IndexType != "SEARCH_INDEX" {
			return nil, fmt.Errorf("unsupported index type %q for index %q", idx.IndexType, idx.IndexName)
		}
		// Skip system schema indexes, but never silently drop user DDL.
		if isSystemSchemaName(idx.TableSchema) {
			continue
		}
		// Spanner accepts a qualified index interleave target, but memefish
		// v0.8.1 cannot represent it. Emulator v1.5.55 resolves the only
		// representable, unqualified form in the default schema, so fail closed.
		// See the named-schema index boundary in UNSUPPORTED_DDL.md.
		isInterleaved := idx.ParentTableName != "" && idx.ParentTableName != idx.TableName
		if idx.TableSchema != "" && isInterleaved {
			return nil, fmt.Errorf(
				"unsupported named-schema interleaved index %q on table %q: interleave target %q cannot retain its schema",
				idx.IndexName,
				tableDisplayName(idx.TableSchema, idx.TableName),
				idx.ParentTableName,
			)
		}
		key := qualifiedIndexKey(idx.TableSchema, idx.TableName, idx.IndexName)
		cols := idxCols[key]
		opts := idxOpts[key]

		switch idx.IndexType {
		case "INDEX":
			// Emulator 1.5.59 exposes generated hidden expression columns but
			// omits their INDEX_COLUMNS rows and EXPRESSION metadata. Without
			// this guard reconstruction can emit an empty or truncated index.
			// See the Emulator boundary in UNSUPPORTED_DDL.md.
			for _, column := range s.Columns {
				if column.TableSchema != idx.TableSchema || column.TableName != idx.TableName || !column.IsHidden || column.GenerationExpression == nil {
					continue
				}
				position, matches := strings.CutPrefix(column.ColumnName, "_ExpressionIndex_"+idx.IndexName+"_")
				if !matches {
					continue
				}
				if _, err := strconv.ParseUint(position, 10, 32); err != nil {
					continue
				}
				found := false
				for _, keyColumn := range cols {
					found = found || keyColumn.ColumnName == column.ColumnName
				}
				if !found {
					return nil, fmt.Errorf("unsupported expression index %q on table %q: generated hidden column %q has no index-column metadata", idx.IndexName, tableDisplayName(idx.TableSchema, idx.TableName), column.ColumnName)
				}
			}
			ddl, err := buildCreateIndex(idx, cols, opts)
			if err != nil {
				return nil, err
			}
			ddls = append(ddls, ddl)
		case "SEARCH", "SEARCH_INDEX":
			if len(idx.SearchUnnest) > 0 && sqlOverrides == nil {
				return nil, fmt.Errorf("search index %q: memefish cannot represent UNNEST (use ToDDLStrings for SQL export)", idx.IndexName)
			}
			ddl, err := buildCreateSearchIndex(idx, cols, opts, tableCols[qualifiedTableKey(idx.TableSchema, idx.TableName)])
			if err != nil {
				return nil, err
			}
			if len(idx.SearchUnnest) > 0 {
				sql, err := searchIndexUnnestSQL(ddl, idx.SearchUnnest)
				if err != nil {
					return nil, fmt.Errorf("search index %q: %w", idx.IndexName, err)
				}
				// UNNEST refers to columns of the indexed table. The native node
				// already carries that table dependency for ordering.
				sqlOverrides[ddl] = sql
			}
			ddls = append(ddls, ddl)
		}
	}
	return ddls, nil
}

func buildCreateIndex(idx *infoschem.Index, cols []*infoschem.IndexColumn, opts []*infoschem.IndexOption) (*ast.CreateIndex, error) {
	var keys []*ast.IndexKey
	var storing []*ast.Ident

	sort.Slice(cols, func(i, j int) bool {
		oi, oj := int64(0), int64(0)
		if cols[i].OrdinalPosition != nil {
			oi = *cols[i].OrdinalPosition
		}
		if cols[j].OrdinalPosition != nil {
			oj = *cols[j].OrdinalPosition
		}
		return oi < oj
	})

	for _, c := range cols {
		if c.Expression != nil {
			return nil, fmt.Errorf(
				"unsupported expression index %q on table %q: index key %q has expression %q that the survey converter cannot reconstruct",
				idx.IndexName,
				tableDisplayName(idx.TableSchema, idx.TableName),
				c.ColumnName,
				*c.Expression,
			)
		}
		if c.OrdinalPosition != nil && c.ColumnOrdering != nil {
			keys = append(keys, indexKey(c.ColumnName, dirFromString(*c.ColumnOrdering)))
		} else {
			storing = append(storing, ident(c.ColumnName))
		}
	}

	ci := &ast.CreateIndex{
		Name:         schemaObjectPath(idx.TableSchema, idx.IndexName),
		TableName:    schemaObjectPath(idx.TableSchema, idx.TableName),
		Keys:         keys,
		Unique:       idx.IsUnique,
		NullFiltered: idx.IsNullFiltered,
	}

	if len(storing) > 0 {
		ci.Storing = &ast.Storing{Columns: storing}
	}

	if idx.ParentTableName != "" && idx.ParentTableName != idx.TableName {
		ci.InterleaveIn = &ast.InterleaveIn{
			TableName: ident(idx.ParentTableName),
		}
	}

	if len(opts) > 0 {
		var defs []*ast.OptionsDef
		for _, o := range opts {
			defs = append(defs, optionsDef(o.OptionName, parseOptionValue(o.OptionType, o.OptionValue)))
		}
		ci.Options = mkOptions(defs...)
	}

	return ci, nil
}

func buildCreateSearchIndex(idx *infoschem.Index, cols []*infoschem.IndexColumn, opts []*infoschem.IndexOption, tableCols []*infoschem.Column) (*ast.CreateSearchIndex, error) {
	// Stored columns share a NULL ordinal. Retain their supplied order.
	sort.SliceStable(cols, func(i, j int) bool {
		a, b := cols[i].OrdinalPosition, cols[j].OrdinalPosition
		return b != nil && (a == nil || *a < *b)
	})

	// SEARCH_ORDER_BY can contain bare column names even for DESC keys.
	// AST-originated snapshots can instead contain complete ORDER BY items.
	order, err := searchIndexOrderBy(idx.SearchOrderBy, cols)
	if err != nil {
		return nil, fmt.Errorf("search index %q ORDER BY: %w", idx.IndexName, err)
	}
	partition := make(map[string]bool, len(idx.SearchPartitionBy))
	for _, name := range idx.SearchPartitionBy {
		if name == "" {
			return nil, fmt.Errorf("search index %q has an empty partition key", idx.IndexName)
		}
		key := strings.ToLower(name)
		if partition[key] {
			return nil, fmt.Errorf("search index %q has duplicate partition key %q", idx.IndexName, name)
		}
		partition[key] = true
	}
	orderColumns := make(map[string]*ast.OrderByItem, len(idx.SearchOrderBy))
	if order != nil {
		for _, item := range order.Items {
			name := item.Expr.(*ast.Ident).Name
			key := strings.ToLower(name)
			if orderColumns[key] != nil {
				return nil, fmt.Errorf("search index %q has duplicate order key %q", idx.IndexName, name)
			}
			orderColumns[key] = item
		}
	}

	// Older AST snapshots supplied ASC for token keys without recording their
	// type on INDEX_COLUMNS. The base column type can recover those keys while
	// leaving untyped rows whose role is unknown as errors.
	baseTypes := make(map[string]string, len(tableCols))
	for _, column := range tableCols {
		baseTypes[strings.ToLower(column.ColumnName)] = column.SpannerType
	}

	seenColumns := make(map[string]bool, len(cols))
	// Before token rows carried their type, AST snapshots recorded only
	// untyped ASC token keys and stored columns. Only that complete shape
	// permits a bare ORDER BY item with no corresponding key row.
	legacyAST := idx.IndexType == "SEARCH"
	var lastOrdinal int64
	var tokenListPart, storing []*ast.Ident
	for _, c := range cols {
		if c.ColumnName == "" {
			return nil, fmt.Errorf("search index %q has an unnamed index column", idx.IndexName)
		}
		name := strings.ToLower(c.ColumnName)
		if seenColumns[name] {
			return nil, fmt.Errorf("search index %q has duplicate column %q", idx.IndexName, c.ColumnName)
		}
		seenColumns[name] = true
		// Non-NULL ordinals are sorted above. Projections can leave gaps, but
		// tied positions cannot establish a unique key order.
		if pos := c.OrdinalPosition; pos != nil {
			if *pos <= lastOrdinal {
				return nil, fmt.Errorf("search index %q: invalid or duplicate ordinal %d for %q", idx.IndexName, *pos, c.ColumnName)
			}
			lastOrdinal = *pos
			if ptrStr(c.SpannerType) != "" || ptrStr(c.ColumnOrdering) != "ASC" || !strings.EqualFold(baseTypes[name], "TOKENLIST") {
				legacyAST = false
			}
		}
		typ := ptrStr(c.SpannerType)
		if typ == "" {
			typ = baseTypes[name]
		}
		switch {
		case c.OrdinalPosition == nil:
			// AST snapshots can explicitly list a partition or sort column
			// in STORING. That row cannot supply a missing sort direction.
			if c.ColumnOrdering != nil {
				return nil, fmt.Errorf("search index %q: stored column %q has an ordering", idx.IndexName, c.ColumnName)
			}
			storing = append(storing, ident(c.ColumnName))
		case strings.EqualFold(typ, "TOKENLIST"):
			if orderColumns[name] != nil || partition[name] {
				return nil, fmt.Errorf("search index %q: token column %q has conflicting key metadata", idx.IndexName, c.ColumnName)
			}
			tokenListPart = append(tokenListPart, ident(c.ColumnName))
		case orderColumns[name] != nil:
			item := orderColumns[name]
			if c.ColumnOrdering == nil {
				if item.Dir == "" {
					return nil, fmt.Errorf("search index %q: missing direction for order column %q", idx.IndexName, c.ColumnName)
				}
				continue
			}
			dir := dirFromString(*c.ColumnOrdering)
			if dir == "" || (item.Dir != "" && item.Dir != dir) {
				return nil, fmt.Errorf("search index %q: inconsistent ordering %q for column %q", idx.IndexName, *c.ColumnOrdering, c.ColumnName)
			}
			item.Dir = dir
		case partition[name]:
			// PARTITION BY already carries this physical key or UNNEST alias.
		case typ == "" && c.ColumnOrdering == nil:
			// A projected token row has an ordinal and NULL ordering. Untyped
			// ASC rows could be scalar partition or sort keys.
			tokenListPart = append(tokenListPart, ident(c.ColumnName))
		default:
			return nil, fmt.Errorf("search index %q: cannot determine role of index column %q from available metadata", idx.IndexName, c.ColumnName)
		}
	}
	if len(tokenListPart) == 0 {
		return nil, fmt.Errorf("search index %q has no token columns", idx.IndexName)
	}

	if order != nil {
		for _, item := range order.Items {
			if item.Dir == "" && !legacyAST {
				name := item.Expr.(*ast.Ident).Name
				return nil, fmt.Errorf("search index %q: missing direction for order column %q", idx.IndexName, name)
			}
			// GetDatabaseDdl omits the default ASC.
			if item.Dir == ast.DirectionAsc {
				item.Dir = ""
			}
		}
	}

	csi := &ast.CreateSearchIndex{
		Name:          schemaObjectPath(idx.TableSchema, idx.IndexName),
		TableName:     schemaObjectPath(idx.TableSchema, idx.TableName),
		TokenListPart: tokenListPart,
		OrderBy:       order,
	}

	if len(storing) > 0 {
		csi.Storing = &ast.Storing{Columns: storing}
	}

	for _, name := range idx.SearchPartitionBy {
		csi.PartitionColumns = append(csi.PartitionColumns, ident(name))
	}

	if idx.Filter != nil && *idx.Filter != "" {
		expr, err := memefish.ParseExpr("", *idx.Filter)
		if err != nil {
			return nil, fmt.Errorf("search index %s FILTER: %w", idx.IndexName, err)
		}
		csi.Where = &ast.Where{Expr: expr}
	}

	if idx.ParentTableName != "" && idx.ParentTableName != idx.TableName {
		csi.Interleave = &ast.InterleaveIn{
			TableName: ident(idx.ParentTableName),
		}
	}

	if len(opts) > 0 {
		var defs []*ast.OptionsDef
		for _, o := range opts {
			defs = append(defs, optionsDef(o.OptionName, parseOptionValue(o.OptionType, o.OptionValue)))
		}
		csi.Options = mkOptions(defs...)
	}

	return csi, nil
}

func searchIndexOrderBy(items []string, cols []*infoschem.IndexColumn) (*ast.OrderBy, error) {
	if len(items) == 0 {
		return nil, nil
	}
	names := make(map[string]string, len(cols))
	for _, c := range cols {
		names[strings.ToLower(c.ColumnName)] = c.ColumnName
	}
	order := &ast.OrderBy{}
	for _, item := range items {
		// A catalog can return a bare name that needs SQL quoting.
		name, found := names[strings.ToLower(item)]
		var dir ast.Direction
		if !found || name == "" {
			var err error
			name, dir, err = parseSearchIndexOrderKey(item)
			if err != nil {
				return nil, err
			}
			if canonical, ok := names[strings.ToLower(name)]; ok {
				name = canonical
			}
		}
		order.Items = append(order.Items, &ast.OrderByItem{Expr: ident(name), Dir: dir})
	}
	return order, nil
}

func parseSearchIndexOrderKey(raw string) (string, ast.Direction, error) {
	lex := &memefish.Lexer{File: &token.File{Buffer: raw}}
	if err := lex.NextToken(); err != nil {
		return "", "", err
	}
	name := searchIndexMetadataIdentifier(lex.Token)
	if name == "" {
		return "", "", fmt.Errorf("invalid order key %q", raw)
	}
	if err := lex.NextToken(); err != nil {
		return "", "", err
	}
	var dir ast.Direction
	if (lex.Token.Kind == "ASC" || lex.Token.Kind == "DESC") && lex.Token.Space != "" && len(lex.Token.Comments) == 0 {
		dir = dirFromString(string(lex.Token.Kind))
		if err := lex.NextToken(); err != nil {
			return "", "", err
		}
	}
	if lex.Token.Kind != token.TokenEOF || len(lex.Token.Comments) > 0 {
		return "", "", fmt.Errorf("invalid order key %q", raw)
	}
	return name, dir, nil
}

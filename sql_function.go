package spanalyzer

import (
	"fmt"
	"slices"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/goccy/go-googlesql"
)

// addSQLFunctions registers every SQL UDF of the final schema catalog. A
// function is analyzed only after the SQL UDFs its body calls, so their
// resolved signatures, including inferred result types and parameter
// defaults, are already in the catalog. The GoogleSQL frontend resolves each
// whole CREATE FUNCTION statement and supplies the registered signature, so
// it also rejects a body that does not match a declared RETURNS type.
//
// Functions are visited in name order, so a dependency cycle or an unknown
// callee is reported the same way on every run.
func (c *GoogleSQLCatalog) addSQLFunctions() error {
	byKey := map[string]*Function{}
	var keys []string
	for _, function := range c.SpannerCatalog.Functions {
		if function.Definition == "" {
			continue
		}
		key := strings.ToLower(function.Name.String())
		if other, ok := byKey[key]; ok {
			// GoogleSQL resolves function names case-insensitively, so one
			// of the two bodies would be unreachable.
			first, second := other.Name.String(), function.Name.String()
			if second < first {
				first, second = second, first
			}
			return fmt.Errorf("SQL functions %s and %s differ only in case", first, second)
		}
		byKey[key] = function
		keys = append(keys, key)
	}
	slices.Sort(keys)
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var visit func(key string, path []string) error
	visit = func(key string, path []string) error {
		switch state[key] {
		case done:
			return nil
		case visiting:
			// The cycle is reported before any member is analyzed, so a
			// function never resolves against a signature of itself.
			start := slices.Index(path, key)
			cycle := append(slices.Clone(path[start:]), key)
			names := make([]string, len(cycle))
			for i, k := range cycle {
				names[i] = byKey[k].Name.String()
			}
			return fmt.Errorf("SQL function dependency cycle: %s", strings.Join(names, " -> "))
		}
		state[key] = visiting
		function := byKey[key]
		calls, err := sqlFunctionCalls(function)
		if err != nil {
			return err
		}
		for _, call := range calls {
			callee := strings.ToLower(call.String())
			if _, ok := byKey[callee]; ok {
				if err := visit(callee, append(path, key)); err != nil {
					return err
				}
			}
		}
		if err := c.addSQLFunction(function); err != nil {
			return err
		}
		state[key] = done
		return nil
	}
	for _, key := range keys {
		if err := visit(key, nil); err != nil {
			return err
		}
	}
	return nil
}

// sqlFunctionCalls lists the function names a SQL UDF body calls. It parses
// the current Definition, so a Function edited or built by a library caller
// is ordered by its own body.
func sqlFunctionCalls(function *Function) ([]ObjectName, error) {
	expr, err := memefish.ParseExpr("function "+function.Name.String(), function.Definition)
	if err != nil {
		return nil, fmt.Errorf("function %s: parse definition: %w", function.Name, err)
	}
	var calls []ObjectName
	ast.Inspect(expr, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && call.Func != nil {
			calls = append(calls, catalogmodel.ObjectNameFromPath(call.Func))
		}
		return true
	})
	return calls, nil
}

// addSQLFunction analyzes one SQL UDF and registers its resolved signature
// under the function's schema.
func (c *GoogleSQLCatalog) addSQLFunction(function *Function) error {
	statement, err := sqlFunctionStatement(function)
	if err != nil {
		return fmt.Errorf("function %s: %w", function.Name, err)
	}
	out, err := c.Helper().AnalyzeStatement(statement)
	if err != nil {
		return fmt.Errorf("function %s: %w", function.Name, err)
	}
	node, err := out.ResolvedNode()
	if err != nil {
		return fmt.Errorf("function %s: %w", function.Name, err)
	}
	resolved, ok := node.(*googlesql.ResolvedCreateFunctionStmt)
	if !ok {
		return fmt.Errorf("function %s: expected a resolved CREATE FUNCTION, got %T", function.Name, node)
	}
	body, err := resolved.FunctionExpression()
	if err != nil {
		return fmt.Errorf("function %s: %w", function.Name, err)
	}
	if err := checkSQLFunctionBody(body); err != nil {
		return fmt.Errorf("function %s: %w", function.Name, err)
	}
	// The signature is a child of the resolved statement, which the analyzer
	// output owns; NewFunction keeps the signature alive, and the catalog
	// keeps the function once it takes ownership.
	signature, err := resolved.Signature()
	if err != nil {
		return fmt.Errorf("function %s signature: %w", function.Name, err)
	}
	parent, leaf, err := simpleCatalogForObjectName(c.SimpleCatalog, c.simpleCatalogs, function.Name)
	if err != nil {
		return err
	}
	fn, err := googlesql.NewFunction([]string{leaf}, "Spanner SQL", googlesql.FunctionEnums_ModeScalar, []*googlesql.FunctionSignature{signature}, nil)
	if err != nil {
		return fmt.Errorf("function %s: %w", function.Name, err)
	}
	if err := parent.AddOwnedFunction(fn); err != nil {
		return fmt.Errorf("function %s: %w", function.Name, err)
	}
	return nil
}

// checkSQLFunctionBody rejects a body that reads a table, view, graph or
// table-valued function. Spanner SQL functions cannot depend on them, while
// the generic frontend accepts them; a scalar subquery over literals stays
// valid.
func checkSQLFunctionBody(node googlesql.ResolvedNode) error {
	switch node.(type) {
	case *googlesql.ResolvedTableScan:
		return fmt.Errorf("SQL function body reads a table or view; Spanner SQL functions cannot depend on tables or views")
	case *googlesql.ResolvedTVFScan, *googlesql.ResolvedGraphTableScan:
		return fmt.Errorf("SQL function body reads a table-valued function or graph; Spanner SQL functions cannot depend on them")
	}
	children, err := node.GetChildNodes()
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := checkSQLFunctionBody(child); err != nil {
			return err
		}
	}
	return nil
}

// sqlFunctionStatement renders a SQL UDF as a GoogleSQL CREATE FUNCTION
// statement. Parameter and result types come from the schema catalog because
// Spanner DDL spellings such as STRING(MAX) are not GoogleSQL type names.
func sqlFunctionStatement(function *Function) (string, error) {
	var b strings.Builder
	b.WriteString("CREATE FUNCTION ")
	b.WriteString(quotedObjectName(function.Name))
	b.WriteString("(")
	for i, parameter := range function.Parameters {
		if i > 0 {
			b.WriteString(", ")
		}
		typ, err := googleSQLTypeText(parameter.Type)
		if err != nil {
			return "", fmt.Errorf("parameter %s: %w", parameter.Name, err)
		}
		fmt.Fprintf(&b, "%s %s", quoteGoogleSQLIdentifier(parameter.Name), typ)
		if parameter.Default != "" {
			b.WriteString(" DEFAULT ")
			b.WriteString(parameter.Default)
		}
	}
	b.WriteString(")")
	if function.ReturnType != nil {
		typ, err := googleSQLTypeText(function.ReturnType)
		if err != nil {
			return "", fmt.Errorf("return type: %w", err)
		}
		b.WriteString(" RETURNS ")
		b.WriteString(typ)
	}
	b.WriteString(" AS (")
	b.WriteString(function.Definition)
	b.WriteString(")")
	return b.String(), nil
}

func quotedObjectName(name ObjectName) string {
	parts := make([]string, len(name.Parts))
	for i, part := range name.Parts {
		parts[i] = quoteGoogleSQLIdentifier(part)
	}
	return strings.Join(parts, ".")
}

// quoteGoogleSQLIdentifier quotes an identifier with backticks. strconv.Quote
// is unsuitable: GoogleSQL quoted identifiers use backticks and backslash
// escapes only for backticks and backslashes here.
func quoteGoogleSQLIdentifier(name string) string {
	return "`" + strings.NewReplacer("\\", "\\\\", "`", "\\`").Replace(name) + "`"
}

// googleSQLTypeText spells a catalog type as a GoogleSQL type name.
func googleSQLTypeText(spec *TypeSpec) (string, error) {
	if spec == nil {
		return "", fmt.Errorf("missing type")
	}
	if spec.Tokenlist {
		return "", fmt.Errorf("TOKENLIST is not a SQL function type")
	}
	switch spec.Code {
	case spannerpb.TypeCode_ARRAY:
		elem, err := googleSQLTypeText(spec.ArrayElement)
		if err != nil {
			return "", err
		}
		return "ARRAY<" + elem + ">", nil
	case spannerpb.TypeCode_STRUCT:
		fields := make([]string, len(spec.StructFields))
		for i, field := range spec.StructFields {
			typ, err := googleSQLTypeText(field.Type)
			if err != nil {
				return "", err
			}
			if field.Name == "" {
				fields[i] = typ
			} else {
				fields[i] = quoteGoogleSQLIdentifier(field.Name) + " " + typ
			}
		}
		return "STRUCT<" + strings.Join(fields, ", ") + ">", nil
	case spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM:
		return quoteGoogleSQLIdentifier(spec.ProtoTypeFQN), nil
	case spannerpb.TypeCode_BOOL, spannerpb.TypeCode_INT64, spannerpb.TypeCode_FLOAT32, spannerpb.TypeCode_FLOAT64,
		spannerpb.TypeCode_STRING, spannerpb.TypeCode_BYTES, spannerpb.TypeCode_DATE, spannerpb.TypeCode_TIMESTAMP,
		spannerpb.TypeCode_NUMERIC, spannerpb.TypeCode_JSON, spannerpb.TypeCode_INTERVAL, spannerpb.TypeCode_UUID:
		return spec.Code.String(), nil
	}
	return "", fmt.Errorf("unsupported type %s", spec.Code)
}

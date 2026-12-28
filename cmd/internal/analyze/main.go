package analyze

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	googlesql "github.com/goccy/go-googlesql"
	"github.com/goccy/go-yaml"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Run runs one invocation with isolated flags and caller-owned streams.
func Run(name string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	ddlPath := fs.String("ddl", "", "optional path to a dialect-specific GoogleSQL DDL file")
	ddlOnly := fs.Bool("ddl-only", false, "keep DDL and skip parsed seed DML in --ddl, or emit SQL with --mode classify_sql --sql-file --output sql")
	sql := fs.String("sql", "", "SQL query or expression to analyze")
	sqlFile := fs.String("sql-file", "", "path to a Spanner GoogleSQL file for --mode=classify_sql")
	dialect := fs.String("dialect", "spanner", "SQL dialect/catalog mode: spanner or bigquery")
	mode := fs.String("mode", "", "comma-separated modes: spanner_type, bigquery_type, go_struct, parse, analyze, unparse. Standalone modes: mutation_count, classify_sql")
	mutationsFile := fs.String("mutations-file", "", "JSON array of google.spanner.v1.Mutation for --mode=mutation_count")
	mutationTransaction := fs.String("mutation-transaction-file", "", "JSON object with ordered statements and buffered mutations for --mode=mutation_count")
	mutationFacts := fs.String("mutation-facts-file", "", "old-row/cardinality assertions for --mode=mutation_count")
	mutationIndexes := fs.String("mutation-indexes-file", "", "complete schema-digest-qualified index snapshot for --mode=mutation_count")
	mutationObservation := fs.String("mutation-observation-file", "", "same-execution CommitStats observation for --mode=mutation_count")
	mutationCalibration := fs.String("mutation-calibration", "", "optional explicitly named automatic-column calibration")
	sqlMode := fs.String("sql-mode", "query", "how to interpret --sql: query or expression")
	output := fs.String("output", defaultOutputFormat, "output format: yaml, json, or textproto where supported")
	goPackage := fs.String("go-package", "main", "package name for --mode=go_struct")
	goStruct := fs.String("go-struct", "QueryRow", "struct type name for --mode=go_struct")
	goClient := fs.String("go-client", "both", "Go client target for --mode=go_struct: bigquery, spanner, or both")
	productMode := fs.String("product-mode", "external", "GoogleSQL product mode: internal or external")
	strictNameResolution := fs.Bool("strict-name-resolution", false, "enable strict name resolution")
	foldLiteralCast := fs.Bool("fold-literal-cast", true, "set AnalyzerOptions fold_literal_cast")
	pruneUnusedColumns := fs.Bool("prune-unused-columns", true, "set AnalyzerOptions prune_unused_columns")
	parseLocationRecordType := fs.String("parse-location-record-type", "none", "parse location recording: none, full_node_scope, or code_search")
	enableMaximumDevelopmentLanguageFeatures := fs.Bool("enable-maximum-development-language-features", false, "use raw GoogleSQL EnableMaximumLanguageFeaturesForDevelopment without the dialect feature blacklist")
	var protoDescriptorFiles repeatedStringFlag
	var externalDDLs repeatedStringFlag
	var externalProtoDescriptorFiles repeatedStringFlag
	var params repeatedStringFlag
	var positionalParams repeatedStringFlag
	fs.Var(&protoDescriptorFiles, "proto-descriptors-file", "path to a FileDescriptorSet used by CREATE/ALTER PROTO BUNDLE; repeatable")
	fs.Var(&externalDDLs, "external-ddl", "Spanner DDL path for a BigQuery EXTERNAL_QUERY connection as CONNECTION=PATH; repeatable")
	fs.Var(&externalProtoDescriptorFiles, "external-proto-descriptors-file", "FileDescriptorSet for a BigQuery EXTERNAL_QUERY connection as CONNECTION=PATH; repeatable")
	fs.Var(&params, "param", "named query parameter type as name=TYPE; repeatable")
	fs.Var(&positionalParams, "positional-param", "positional query parameter TYPE; repeatable")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if strings.EqualFold(*mode, "classify_sql") {
		if !strings.EqualFold(*dialect, "spanner") {
			return fail(stderr, fmt.Errorf("classify_sql requires --dialect=spanner"))
		}
		if fs.NArg() != 0 {
			return fail(stderr, fmt.Errorf("classify_sql does not accept positional arguments"))
		}
		if err := validateClassifySQLFlags(fs); err != nil {
			return fail(stderr, err)
		}
		if *ddlOnly {
			if *sqlFile == "" || !strings.EqualFold(*output, "sql") {
				return fail(stderr, fmt.Errorf("classify_sql --ddl-only requires --sql-file and --output sql"))
			}
			data, err := os.ReadFile(*sqlFile)
			if err != nil {
				return fail(stderr, err)
			}
			filtered, err := filterDDL(*sqlFile, string(data), true)
			if err != nil {
				return fail(stderr, err)
			}
			return writeResult(stdout, stderr, filtered)
		}
		result, err := runClassifySQLCLI(*sqlFile, *output)
		if err != nil {
			return fail(stderr, err)
		}
		return writeResult(stdout, stderr, result)
	}
	if *sqlFile != "" {
		return fail(stderr, fmt.Errorf("--sql-file requires --mode=classify_sql as the only mode"))
	}

	if *sql == "" && *mutationsFile == "" && *mutationTransaction == "" {
		fs.Usage()
		return 2
	}

	ddlPathForAnalyzer, ddl, err := readDDL(*ddlPath)
	if err != nil {
		return fail(stderr, err)
	}
	if *ddlOnly {
		if *ddlPath == "" || !strings.EqualFold(*dialect, "spanner") {
			return fail(stderr, fmt.Errorf("--ddl-only requires --ddl and --dialect=spanner"))
		}
		ddl, err = filterDDL(ddlPathForAnalyzer, ddl, false)
		if err != nil {
			return fail(stderr, err)
		}
	}
	if strings.EqualFold(*mode, "mutation_count") {
		if !strings.EqualFold(*dialect, "spanner") {
			return fail(stderr, fmt.Errorf("mutation_count requires --dialect=spanner"))
		}
		if len(params)+len(positionalParams)+len(protoDescriptorFiles)+len(externalDDLs)+len(externalProtoDescriptorFiles) > 0 {
			return fail(stderr, fmt.Errorf("mutation_count does not use query parameters, descriptor flags or external schemas"))
		}
		result, err := runMutationCountCLI(ddl, *sql, *output, *mutationsFile, *mutationTransaction, *mutationFacts, *mutationIndexes, *mutationObservation, *mutationCalibration)
		if err != nil {
			return fail(stderr, err)
		}
		return writeResult(stdout, stderr, result)
	}
	if *mutationsFile != "" || *mutationTransaction != "" || *mutationFacts != "" || *mutationIndexes != "" || *mutationObservation != "" || *mutationCalibration != "" {
		return fail(stderr, fmt.Errorf("mutation flags require --mode=mutation_count as the only mode"))
	}
	externalSchemas, err := readExternalSchemas(externalDDLs, externalProtoDescriptorFiles)
	if err != nil {
		return fail(stderr, err)
	}
	options, err := analyzerOptionsFromFlags(*productMode, *strictNameResolution, *foldLiteralCast, *pruneUnusedColumns, *parseLocationRecordType, *enableMaximumDevelopmentLanguageFeatures)
	if err != nil {
		return fail(stderr, err)
	}
	goStructOptions, err := goStructOptionsFromFlags(*goPackage, *goStruct, *goClient)
	if err != nil {
		return fail(stderr, err)
	}
	result, err := runDialect(
		strings.ToLower(*dialect),
		ddlPathForAnalyzer,
		ddl,
		*sql,
		splitModes(*mode),
		strings.ToLower(*sqlMode),
		*output,
		externalSchemas,
		protoDescriptorFiles,
		params,
		positionalParams,
		options,
		goStructOptions,
	)
	if err != nil {
		return fail(stderr, err)
	}
	return writeResult(stdout, stderr, result)
}

const defaultOutputFormat = "yaml"

func validateOutputFormat(output string) error {
	switch strings.ToLower(output) {
	case "json", "yaml", "textproto":
		return nil
	default:
		return fmt.Errorf("unsupported --output %q", output)
	}
}

func readDDL(path string) (string, string, error) {
	if path == "" {
		return "schema.sql", "", nil
	}
	ddl, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	return path, string(ddl), nil
}

type anyProto interface {
	ProtoReflect() protoreflect.Message
}

type externalSchema struct {
	DDLPath              string
	DDL                  string
	ProtoDescriptorFiles []string
}

func runDialect(dialect, ddlPath, ddl, sql string, modes []string, sqlMode, output string, externalSchemas map[string]externalSchema, protoDescriptorFiles, params, positionalParams []string, options []spanalyzer.AnalyzerOption, goStructOptions querygen.GoStructOptions) (string, error) {
	if err := validateOutputFormat(output); err != nil {
		return "", err
	}
	switch dialect {
	case "spanner":
		if len(externalSchemas) > 0 {
			return "", fmt.Errorf("--external-ddl is only supported with --dialect=bigquery")
		}
		analyzer, err := spanalyzer.NewAnalyzerFromDDLWithProtoDescriptorFilesAndOptions(ddlPath, ddl, protoDescriptorFiles, options...)
		if err != nil {
			return "", err
		}
		if err := addQueryParameters(analyzer, params, positionalParams); err != nil {
			return "", err
		}
		return runModes(analyzer, modes, sqlMode, sql, output, goStructOptions)
	case "bigquery":
		if len(params) > 0 || len(positionalParams) > 0 {
			return "", fmt.Errorf("--param and --positional-param are not supported with --dialect=bigquery yet")
		}
		if len(protoDescriptorFiles) > 0 {
			return "", fmt.Errorf("--proto-descriptors-file is only supported with --dialect=spanner; use --external-proto-descriptors-file for BigQuery EXTERNAL_QUERY connections")
		}
		analyzer, err := spanalyzer.NewBigQueryAnalyzerFromDDL(ddlPath, ddl, options...)
		if err != nil {
			return "", err
		}
		externalAnalyzers, err := buildExternalQueryAnalyzers(externalSchemas, options)
		if err != nil {
			return "", err
		}
		analyzer.SetExternalQueryAnalyzers(externalAnalyzers)
		return runBigQueryModes(analyzer, modes, sqlMode, sql, output, goStructOptions)
	default:
		return "", fmt.Errorf("unsupported --dialect %q", dialect)
	}
}

func readExternalSchemas(ddlValues, protoValues []string) (map[string]externalSchema, error) {
	schemas := map[string]externalSchema{}
	for _, value := range ddlValues {
		connectionID, path, err := parseConnectionFileFlag("--external-ddl", value)
		if err != nil {
			return nil, err
		}
		if _, ok := schemas[connectionID]; ok {
			return nil, fmt.Errorf("duplicate --external-ddl for connection %q", connectionID)
		}
		ddlPath, ddl, err := readDDL(path)
		if err != nil {
			return nil, fmt.Errorf("--external-ddl %s: %w", connectionID, err)
		}
		schemas[connectionID] = externalSchema{DDLPath: ddlPath, DDL: ddl}
	}
	for _, value := range protoValues {
		connectionID, path, err := parseConnectionFileFlag("--external-proto-descriptors-file", value)
		if err != nil {
			return nil, err
		}
		schema := schemas[connectionID]
		schema.ProtoDescriptorFiles = append(schema.ProtoDescriptorFiles, path)
		schemas[connectionID] = schema
	}
	for connectionID, schema := range schemas {
		if schema.DDLPath == "" {
			return nil, fmt.Errorf("--external-proto-descriptors-file for connection %q requires --external-ddl", connectionID)
		}
	}
	return schemas, nil
}

func parseConnectionFileFlag(flagName, value string) (string, string, error) {
	connectionID, path, ok := strings.Cut(value, "=")
	if !ok || connectionID == "" || path == "" {
		return "", "", fmt.Errorf("invalid %s %q, want CONNECTION=PATH", flagName, value)
	}
	return connectionID, path, nil
}

func buildExternalQueryAnalyzers(schemas map[string]externalSchema, options []spanalyzer.AnalyzerOption) (map[string]*spanalyzer.Analyzer, error) {
	analyzers := make(map[string]*spanalyzer.Analyzer, len(schemas))
	for connectionID, schema := range schemas {
		analyzer, err := spanalyzer.NewAnalyzerFromDDLWithProtoDescriptorFilesAndOptions(schema.DDLPath, schema.DDL, schema.ProtoDescriptorFiles, options...)
		if err != nil {
			return nil, fmt.Errorf("EXTERNAL_QUERY connection %s: %w", connectionID, err)
		}
		analyzers[connectionID] = analyzer
	}
	return analyzers, nil
}

func marshalProto(message anyProto, output string) ([]byte, error) {
	switch strings.ToLower(output) {
	case "json":
		return marshalProtoJSON(message)
	case "yaml":
		jsonBytes, err := marshalProtoJSON(message)
		if err != nil {
			return nil, err
		}
		return yaml.JSONToYAML(jsonBytes)
	case "textproto":
		return prototext.MarshalOptions{
			Multiline: true,
			Indent:    "  ",
		}.Marshal(message)
	default:
		return nil, fmt.Errorf("unsupported --output %q", output)
	}
}

func marshalProtoJSON(message anyProto) ([]byte, error) {
	return protojson.MarshalOptions{
		Multiline:     true,
		Indent:        "  ",
		UseProtoNames: true,
	}.Marshal(message)
}

func marshalJSONYAML(value any, output string) ([]byte, error) {
	jsonBytes, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(output) {
	case "json":
		return jsonBytes, nil
	case "yaml":
		return yaml.JSONToYAML(jsonBytes)
	default:
		return nil, fmt.Errorf("unsupported --output %q for BigQuery TableSchema", output)
	}
}

func runModes(analyzer *spanalyzer.Analyzer, modes []string, sqlMode, sql, output string, goStructOptions querygen.GoStructOptions) (string, error) {
	if len(modes) == 0 {
		modes = []string{"spanner_type"}
	}
	sections := make([]modeResult, 0, len(modes))
	for _, mode := range modes {
		body, err := runMode(analyzer, mode, sqlMode, sql, output, goStructOptions)
		if err != nil {
			return "", err
		}
		sections = append(sections, modeResult{name: mode, body: body})
	}
	if len(sections) == 1 {
		return sections[0].body, nil
	}
	var b strings.Builder
	for i, section := range sections {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("== ")
		b.WriteString(section.name)
		b.WriteString(" ==\n")
		b.WriteString(section.body)
		if !strings.HasSuffix(section.body, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

func runBigQueryModes(analyzer *spanalyzer.BigQueryAnalyzer, modes []string, sqlMode, sql, output string, goStructOptions querygen.GoStructOptions) (string, error) {
	if len(modes) == 0 {
		modes = []string{"bigquery_type"}
	}
	sections := make([]modeResult, 0, len(modes))
	for _, mode := range modes {
		body, err := runBigQueryMode(analyzer, mode, sqlMode, sql, output, goStructOptions)
		if err != nil {
			return "", err
		}
		sections = append(sections, modeResult{name: mode, body: body})
	}
	if len(sections) == 1 {
		return sections[0].body, nil
	}
	var b strings.Builder
	for i, section := range sections {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("== ")
		b.WriteString(section.name)
		b.WriteString(" ==\n")
		b.WriteString(section.body)
		if !strings.HasSuffix(section.body, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

type modeResult struct {
	name string
	body string
}

func runMode(analyzer *spanalyzer.Analyzer, mode, sqlMode, sql, output string, goStructOptions querygen.GoStructOptions) (string, error) {
	switch mode {
	case "spanner_type", "rowtype":
		message, err := spannerTypeProtoForSQLMode(analyzer, sqlMode, sql)
		if err != nil {
			return "", err
		}
		out, err := marshalProto(message, output)
		if err != nil {
			return "", err
		}
		return string(out) + "\n", nil
	case "go_struct":
		if sqlMode != "query" {
			return "", fmt.Errorf("--mode=go_struct requires --sql-mode=query")
		}
		rowType, err := analyzer.RowTypeForStatement(sql)
		if err != nil {
			return "", err
		}
		return querygen.GenerateGoStructFromSpannerStructType(rowType, goStructOptions)
	case "parse":
		return analyzer.ParseDebugString(sqlMode, sql)
	case "unparse":
		unparsed, err := analyzer.Unparse(sqlMode, sql)
		if err != nil {
			return "", err
		}
		return unparsed + "\n", nil
	case "analyze", "resolved_ast":
		return analyzer.ResolvedASTDebugString(sqlMode, sql)
	default:
		return "", fmt.Errorf("unsupported --mode %q", mode)
	}
}

func runBigQueryMode(analyzer *spanalyzer.BigQueryAnalyzer, mode, sqlMode, sql, output string, goStructOptions querygen.GoStructOptions) (string, error) {
	switch mode {
	case "bigquery_type":
		schema, err := bigQueryTableSchemaForSQLMode(analyzer, sqlMode, sql)
		if err != nil {
			return "", err
		}
		out, err := marshalJSONYAML(schema, output)
		if err != nil {
			return "", err
		}
		return string(out) + "\n", nil
	case "go_struct":
		if sqlMode != "query" {
			return "", fmt.Errorf("--mode=go_struct requires --sql-mode=query")
		}
		schema, err := analyzer.TableSchemaForStatement(sql)
		if err != nil {
			return "", err
		}
		return querygen.GenerateGoStructFromBigQueryTableSchema(schema, goStructOptions)
	case "parse":
		return analyzer.ParseDebugString(sqlMode, sql)
	case "unparse":
		unparsed, err := analyzer.Unparse(sqlMode, sql)
		if err != nil {
			return "", err
		}
		return unparsed + "\n", nil
	case "analyze", "resolved_ast":
		return analyzer.ResolvedASTDebugString(sqlMode, sql)
	default:
		return "", fmt.Errorf("unsupported BigQuery --mode %q", mode)
	}
}

func spannerTypeProtoForSQLMode(analyzer *spanalyzer.Analyzer, sqlMode, sql string) (anyProto, error) {
	switch sqlMode {
	case "query":
		return analyzer.RowTypeForStatement(sql)
	case "expression":
		return analyzer.TypeForExpression(sql)
	default:
		return nil, fmt.Errorf("unsupported --sql-mode %q", sqlMode)
	}
}

func bigQueryTableSchemaForSQLMode(analyzer *spanalyzer.BigQueryAnalyzer, sqlMode, sql string) (*spanalyzer.BigQueryTableSchema, error) {
	switch sqlMode {
	case "query":
		return analyzer.TableSchemaForStatement(sql)
	case "expression":
		return analyzer.TableSchemaForExpression(sql)
	default:
		return nil, fmt.Errorf("unsupported --sql-mode %q", sqlMode)
	}
}

func splitModes(value string) []string {
	parts := strings.Split(value, ",")
	modes := make([]string, 0, len(parts))
	for _, part := range parts {
		mode := strings.ToLower(strings.TrimSpace(part))
		if mode != "" {
			modes = append(modes, mode)
		}
	}
	return modes
}

func analyzerOptionsFromFlags(productMode string, strictNameResolution, foldLiteralCast, pruneUnusedColumns bool, parseLocationRecordType string, enableMaximumDevelopmentLanguageFeatures bool) ([]spanalyzer.AnalyzerOption, error) {
	options := []spanalyzer.AnalyzerOption{
		spanalyzer.WithStrictNameResolution(strictNameResolution),
		spanalyzer.WithFoldLiteralCast(foldLiteralCast),
		spanalyzer.WithPruneUnusedColumns(pruneUnusedColumns),
		spanalyzer.WithMaximumDevelopmentLanguageFeatures(enableMaximumDevelopmentLanguageFeatures),
	}
	if productMode != "" {
		mode, err := parseProductMode(productMode)
		if err != nil {
			return nil, err
		}
		options = append(options, spanalyzer.WithProductMode(mode))
	}
	recordType, err := parseLocationRecordTypeValue(parseLocationRecordType)
	if err != nil {
		return nil, err
	}
	options = append(options, spanalyzer.WithParseLocationRecordType(recordType))
	return options, nil
}

func goStructOptionsFromFlags(packageName, structName, client string) (querygen.GoStructOptions, error) {
	target, err := parseGoStructTarget(client)
	if err != nil {
		return querygen.GoStructOptions{}, err
	}
	return querygen.GoStructOptions{
		PackageName: packageName,
		StructName:  structName,
		Target:      target,
	}, nil
}

func parseGoStructTarget(value string) (querygen.GoStructTarget, error) {
	switch strings.ToLower(value) {
	case "bigquery":
		return querygen.GoStructTargetBigQuery, nil
	case "spanner":
		return querygen.GoStructTargetSpanner, nil
	case "both":
		return querygen.GoStructTargetBoth, nil
	default:
		return "", fmt.Errorf("unsupported --go-client %q", value)
	}
}

func parseProductMode(value string) (googlesql.ProductMode, error) {
	switch strings.ToLower(value) {
	case "internal":
		return googlesql.ProductModeProductInternal, nil
	case "external":
		return googlesql.ProductModeProductExternal, nil
	default:
		return 0, fmt.Errorf("unsupported --product-mode %q", value)
	}
}

func parseLocationRecordTypeValue(value string) (googlesql.ParseLocationRecordType, error) {
	switch strings.ToLower(value) {
	case "none":
		return googlesql.ParseLocationRecordTypeParseLocationRecordNone, nil
	case "full_node_scope":
		return googlesql.ParseLocationRecordTypeParseLocationRecordFullNodeScope, nil
	case "code_search":
		return googlesql.ParseLocationRecordTypeParseLocationRecordCodeSearch, nil
	default:
		return 0, fmt.Errorf("unsupported --parse-location-record-type %q", value)
	}
}

func addNamedParameter(analyzer *spanalyzer.Analyzer, name, typeSQL string) error {
	spec, err := spanalyzer.ParseTypeSpec("param", typeSQL)
	if err != nil {
		return fmt.Errorf("parameter %s: %w", name, err)
	}
	if err := analyzer.AddQueryParameter(name, spec); err != nil {
		return fmt.Errorf("parameter %s: %w", name, err)
	}
	return nil
}

func addQueryParameters(analyzer *spanalyzer.Analyzer, params, positionalParams []string) error {
	if len(params) > 0 && len(positionalParams) > 0 {
		return fmt.Errorf("--param and --positional-param cannot be mixed")
	}
	for _, param := range params {
		name, typeSQL, ok := strings.Cut(param, "=")
		if !ok || name == "" || typeSQL == "" {
			return fmt.Errorf("invalid --param %q, want name=TYPE", param)
		}
		if err := addNamedParameter(analyzer, name, typeSQL); err != nil {
			return err
		}
	}
	for i, typeSQL := range positionalParams {
		spec, err := spanalyzer.ParseTypeSpec("positional-param", typeSQL)
		if err != nil {
			return fmt.Errorf("positional parameter %d: %w", i+1, err)
		}
		if err := analyzer.AddPositionalQueryParameter(spec); err != nil {
			return fmt.Errorf("positional parameter %d: %w", i+1, err)
		}
	}
	return nil
}

func fail(w io.Writer, err error) int {
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	return 1
}

func writeResult(stdout, stderr io.Writer, text string) int {
	if _, err := io.WriteString(stdout, text); err != nil {
		return fail(stderr, err)
	}
	return 0
}

type repeatedStringFlag []string

func (f *repeatedStringFlag) String() string {
	return fmt.Sprint([]string(*f))
}

func (f *repeatedStringFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}

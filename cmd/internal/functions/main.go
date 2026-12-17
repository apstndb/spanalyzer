package functions

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	spanalyzer "github.com/apstndb/spanalyzer"
	googlesql "github.com/goccy/go-googlesql"
)

// Run runs one invocation with isolated flags and caller-owned streams.
func Run(name string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	ddlPath := fs.String("ddl", "", "path to a Spanner GoogleSQL DDL file")
	verbose := fs.Bool("verbose", true, "include function signatures")
	productMode := fs.String("product-mode", "external", "GoogleSQL product mode: internal or external")
	strictNameResolution := fs.Bool("strict-name-resolution", false, "enable strict name resolution")
	enableMaximumDevelopmentLanguageFeatures := fs.Bool("enable-maximum-development-language-features", false, "use raw GoogleSQL EnableMaximumLanguageFeaturesForDevelopment without the dialect feature blacklist")
	var protoDescriptorFiles repeatedStringFlag
	fs.Var(&protoDescriptorFiles, "proto-descriptors-file", "path to a FileDescriptorSet used by CREATE/ALTER PROTO BUNDLE; repeatable")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	ddlPathForAnalyzer := *ddlPath
	var ddl string
	if ddlPathForAnalyzer != "" {
		ddlBytes, err := os.ReadFile(ddlPathForAnalyzer)
		if err != nil {
			return fail(stderr, err)
		}
		ddl = string(ddlBytes)
	} else {
		ddlPathForAnalyzer = "schema.sql"
	}

	options, err := analyzerOptionsFromFlags(*productMode, *strictNameResolution, *enableMaximumDevelopmentLanguageFeatures)
	if err != nil {
		return fail(stderr, err)
	}
	analyzer, err := spanalyzer.NewAnalyzerFromDDLWithProtoDescriptorFilesAndOptions(ddlPathForAnalyzer, ddl, protoDescriptorFiles, options...)
	if err != nil {
		return fail(stderr, err)
	}
	dump, err := analyzer.FunctionCatalogDebugString(*verbose)
	if err != nil {
		return fail(stderr, err)
	}
	return writeResult(stdout, stderr, dump)
}

func analyzerOptionsFromFlags(productMode string, strictNameResolution, enableMaximumDevelopmentLanguageFeatures bool) ([]spanalyzer.AnalyzerOption, error) {
	options := []spanalyzer.AnalyzerOption{
		spanalyzer.WithStrictNameResolution(strictNameResolution),
		spanalyzer.WithMaximumDevelopmentLanguageFeatures(enableMaximumDevelopmentLanguageFeatures),
	}
	if productMode != "" {
		mode, err := parseProductMode(productMode)
		if err != nil {
			return nil, err
		}
		options = append(options, spanalyzer.WithProductMode(mode))
	}
	return options, nil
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

package analyze

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/ddl"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/internal/workload"
	"github.com/apstndb/spanalyzer/schema"
)

type inspectionConfig struct {
	input  querygen.QueryCodegenConfig
	source querygen.QueryCodegenSchema
}

// Only load the selected catalog's files. Preserve the original declaration
// positions, including queries assigned to other catalogs.
func (q *inspectionQueries) snapshot(path string, descriptors []string, stdin io.Reader) (schema.Snapshot, error) {
	if q.config == "" {
		data, err := readInspectionFile(path, stdin)
		if err != nil {
			return nil, err
		}
		src := string(data)
		if q.ddlOnly {
			src, err = filterDDL(path, src, false)
			if err != nil {
				return nil, err
			}
		}
		return ddl.ParseWithDescriptors(path, src, descriptors...)
	}
	data, err := os.ReadFile(q.config)
	if err != nil {
		return nil, err
	}
	input, err := querygen.ParseQueryCodegenConfigYAML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", q.config, err)
	}
	catalogs := make(map[string]querygen.QueryCodegenSchema, len(input.Schemas))
	for _, src := range input.Schemas {
		catalogs[src.Name] = src
	}
	source, ok := catalogs[q.catalog]
	if !ok {
		return nil, fmt.Errorf("unknown catalog %q", q.catalog)
	}
	// An unassigned declaration would silently disappear even if every
	// declared catalog was inspected separately. Check names, not files.
	for _, query := range input.Queries {
		if _, ok := catalogs[query.Catalog]; !ok {
			return nil, fmt.Errorf("query %s: unknown catalog %q", query.Name, query.Catalog)
		}
		if query.Kind == "external_query" {
			target := query.Federated.SpannerSource
			if src, ok := catalogs[target]; !ok || src.Dialect == "bigquery" {
				return nil, fmt.Errorf("query %s: invalid Spanner source %q", query.Name, target)
			}
		}
	}
	for _, write := range input.Writes {
		if _, ok := catalogs[write.Catalog]; !ok {
			return nil, fmt.Errorf("write %s: unknown catalog %q", write.Name, write.Catalog)
		}
	}
	if source.Dialect != "spanner" || source.DDL == "" {
		return nil, fmt.Errorf("catalog %q must declare Spanner DDL", q.catalog)
	}
	resolve := func(file string) string {
		if filepath.IsAbs(file) {
			return file
		}
		return filepath.Join(filepath.Dir(q.config), file)
	}
	path = resolve(source.DDL)
	data, err = os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for _, descriptor := range source.ProtoDescriptorFiles {
		descriptors = append(descriptors, resolve(descriptor))
	}
	q.declarations = &inspectionConfig{input: input, source: source}
	return ddl.ParseWithDescriptors(path, string(data), descriptors...)
}

func (c *inspectionConfig) inspect(s schema.Snapshot, a *workloadInspector, w *schemaWorkload) error {
	// Use the declared model for generated reads. The frontend's separate
	// catalog also contains system tables which are outside this schema.
	catalog, err := catalogmodel.ForAnalysis(s)
	if err != nil {
		return err
	}
	for i, query := range c.input.Queries {
		base := schemaWorkloadQuery{Name: query.Name, QueryNumber: i + 1}
		// An external query belongs to BigQuery. Its binding names the
		// Spanner catalog whose read would otherwise silently disappear.
		if query.Kind == "external_query" {
			if query.Federated.SpannerSource == c.source.Name {
				base.TargetID = workload.TargetID(query.Name, "external_query.inner", nil, false)
				base.Reason = "external_query"
				w.record(base, nil)
			}
			continue
		}
		if query.Catalog != c.source.Name {
			continue
		}
		base.TargetID = workload.TargetID(query.Name, "", nil, false)
		shapes, err := querygen.SpannerQueryShapes(c.source, catalog, query)
		if err != nil {
			w.record(base, err)
			continue
		}
		for _, shape := range shapes {
			row := base
			row.TargetID = workload.TargetID(query.Name, "", shape.ReportVariant, shape.ReportVariantCanonical)
			if shape.ReportVariant != nil {
				row.VariantLabel = shape.ReportVariant.Label
			}
			if shape.Result == "row_count" {
				row.Reason = "row_count"
				w.record(row, nil)
				continue
			}
			if err := a.bind(shape.Params); err != nil {
				w.record(row, err)
				continue
			}
			candidates, tables, err := a.analyze(shape.SQL, len(w.Queries)+1)
			row.Indexes, row.ScannedTables = candidates, tables
			w.record(row, err)
		}
	}
	for i, write := range c.input.Writes {
		if write.Catalog == c.source.Name {
			w.record(schemaWorkloadQuery{Name: write.Name, WriteNumber: i + 1, TargetID: workload.TargetID(write.Name, "write", nil, false), Reason: "write"}, nil)
		}
	}
	if len(w.Queries) == 0 {
		return fmt.Errorf("no queries or writes in catalog %q", c.source.Name)
	}
	return nil
}

// Reset even after partial binding failures and before a parameter-free SQL
// shape. Choice selectors are template inputs and never database bindings.
func (a *workloadInspector) bind(params []workload.Param) error {
	if err := a.frontend.AnalyzerOptions.ClearQueryParameters(); err != nil {
		return err
	}
	analyzer, err := spanalyzer.NewAnalyzerFromGoogleSQLCatalog(a.frontend)
	if err != nil {
		return err
	}
	for _, p := range params {
		switch strings.ToLower(strings.TrimSpace(p.Optional)) {
		case "orderby_choice", "sql_choice":
			continue
		}
		if err := addNamedParameter(analyzer, p.Name, p.Type); err != nil {
			return err
		}
	}
	return nil
}

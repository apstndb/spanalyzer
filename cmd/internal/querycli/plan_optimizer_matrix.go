package querycli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/status"
)

type planTransaction interface {
	AnalyzeQuery(context.Context, spanner.Statement) (*spannerpb.QueryPlan, error)
	QueryWithOptions(context.Context, spanner.Statement, spanner.QueryOptions) *spanner.RowIterator
}

// AnalyzeQuery takes client-level optimizer options. The matrix uses the same
// PLAN mode per statement so all versions can use one database per catalog.
func queryPlanWithOptions(ctx context.Context, tx planTransaction, stmt spanner.Statement, opts *spannerpb.ExecuteSqlRequest_QueryOptions) (*spannerpb.QueryPlan, error) {
	if opts == nil {
		return tx.AnalyzeQuery(ctx, stmt)
	}
	mode := spannerpb.ExecuteSqlRequest_PLAN
	it := tx.QueryWithOptions(ctx, stmt, spanner.QueryOptions{Mode: &mode, Options: opts})
	defer it.Stop()
	for {
		_, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return it.QueryPlan, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

type versionPlanAnalyzer interface {
	analyzeVersion(context.Context, spanner.Statement, bool, *spannerpb.ExecuteSqlRequest_QueryOptions) (*spannerpb.QueryPlan, error)
}

func planVersionRows(ctx context.Context, client planReportAnalyzer, stmt spanner.Statement, dml bool, versions optimizerVersions, pkg string) []optimizerMatrixRow {
	analyzer, ok := client.(versionPlanAnalyzer)
	reason := matrixHintError(stmt.SQL, pkg, false)
	if !ok {
		reason = "unsupported_analyzer"
	}
	rows := make([]optimizerMatrixRow, 0, len(versions))
	for _, v := range versions {
		row := optimizerMatrixRow{Requested: v, Package: pkg, Status: "plan_error", ErrorCode: reason}
		if reason == "" {
			plan, err := analyzer.analyzeVersion(ctx, stmt, dml, &spannerpb.ExecuteSqlRequest_QueryOptions{OptimizerVersion: v, OptimizerStatisticsPackage: pkg})
			switch {
			case err != nil:
				row.ErrorCode = status.Code(err).String()
			case len(plan.GetPlanNodes()) == 0:
				row.ErrorCode = "empty_plan"
			default:
				row.Status = "ok"
				row.observePlan(plan)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

type planOptimizerMatrix struct {
	Warnings               []planReportDiagnostic    `json:"warnings,omitempty"`
	Version                string                    `json:"version"`
	Mode                   string                    `json:"mode"`
	Status                 string                    `json:"status"`
	BackendIdentity        planReportBackendIdentity `json:"backend_identity"`
	CreatedDatabaseCleanup string                    `json:"created_database_cleanup"`
	ConfigSHA256           string                    `json:"config_sha256"`
	TargetSummary          planReportTargetSummary   `json:"target_summary"`
	OptimizerMatrix        *optimizerMatrix          `json:"optimizer_matrix"`
}

func buildPlanOptimizerMatrix(report planReport, versions optimizerVersions, pkg string) planOptimizerMatrix {
	m := newOptimizerMatrix(versions)
	for _, q := range report.Queries {
		for i, v := range versions {
			// Failure during planning, binding or setup applies to every
			// requested version. Do not expose arbitrary SQL or RPC errors.
			row := optimizerMatrixRow{Requested: v, Package: pkg}
			switch {
			case i < len(q.versionRows):
				row = q.versionRows[i]
			case q.Status == "skipped":
				row.Status = "skipped"
			default:
				row.Status, row.ErrorCode = "error", "target_unavailable"
			}
			row.Target = planReportQueryTargetID(q)
			row.SQLSHA256 = q.SQLSHA256
			row.DDLSHA256 = q.DDLSHA256
			row.ProtoDescriptorSHA256 = q.ProtoDescriptorSHA256
			m.add(row)
		}
	}
	out := planOptimizerMatrix{
		Version: "v1alpha1", Mode: optimizerMatrixMode, Status: report.Status,
		BackendIdentity: report.BackendIdentity, CreatedDatabaseCleanup: report.CreatedDatabaseCleanup,
		ConfigSHA256: report.Input.ConfigSHA256, TargetSummary: report.TargetSummary, OptimizerMatrix: m,
	}
	// Only forward the advisory generated from the query name and static
	// text. Other warnings can include unredacted backend errors.
	for _, w := range report.Warnings {
		if w.ID == orderByOrdinalRule {
			out.Warnings = append(out.Warnings, w)
		}
	}
	if !m.Complete {
		out.Status = "incomplete"
	}
	return out
}

func writePlanOptimizerMatrix(w io.Writer, format string, out planOptimizerMatrix) error {
	var data []byte
	var err error
	switch format {
	case "json":
		data, err = marshalIndentedJSON(out)
	case "yaml":
		data, err = marshalYAMLViaJSON(out)
	case "markdown", "md":
		var b strings.Builder
		fmt.Fprintf(&b, "# PLAN optimizer matrix\n\nStatus %s. Versions are requested. PLAN does not report effective versions or execution counters.\n\n", extractionCode(out.Status))
		for _, w := range out.Warnings {
			fmt.Fprintf(&b, "- %s %s\n\n", extractionCode(w.ID), extractionCode(w.Message))
		}
		b.WriteString("| Target | Requested | Full scans | SpoolBuild | SpoolScan | Operator tree SHA-256 | Status |\n|---|---|---:|---:|---:|---|---|\n")
		for _, r := range out.OptimizerMatrix.Rows {
			label := r.Status
			if r.ErrorCode != "" {
				label += " (" + r.ErrorCode + ")"
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s |\n", extractionCode(strings.ReplaceAll(r.Target, "|", `\|`)), r.Requested, matrixCount(r.FullScans), matrixCount(r.SpoolBuilds), matrixCount(r.SpoolScans), r.OperatorTreeDigest, label)
		}
		b.WriteByte('\n')
		if err := renderOperatorExcerpt(&b, matrixOperators(out.OptimizerMatrix)); err != nil {
			return err
		}
		data = []byte(b.String())
	default:
		return fmt.Errorf("unsupported --output %q", format)
	}
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func matrixCount(v *int) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprint(*v)
}

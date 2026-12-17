package querycli

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

func writePlanCompareReport(w io.Writer, report planCompareReport, format string) error {
	var data []byte
	var err error
	switch format {
	case "markdown", "md":
		return writePlanCompareMarkdown(w, report)
	case "yaml":
		data, err = marshalYAMLViaJSON(report)
	default:
		data, err = marshalIndentedJSON(report)
	}
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func writePlanCompareMarkdown(w io.Writer, report planCompareReport) error {
	var b strings.Builder
	fmt.Fprint(&b, "# Spanner query plan comparison\n\n")
	fmt.Fprintf(&b, "- Catalog: %s\n", seekComparisonCell([]string{report.Catalog}))
	fmt.Fprintf(&b, "- Backend: %s\n", seekComparisonCell([]string{report.BackendIdentity.Kind, report.BackendIdentity.Version, report.BackendIdentity.Source}))
	fmt.Fprintf(&b, "- Backend image digest: %s\n", seekComparisonCell([]string{report.BackendIdentity.ImageDigest}))
	fmt.Fprintf(&b, "- Optimizer version (requested / observed): %s / %s\n", seekComparisonCell([]string{report.Optimizer.Requested.Version}), seekComparisonCell([]string{report.Optimizer.Effective.Version}))
	fmt.Fprintf(&b, "- Statistics package (requested / observed): %s / %s\n", seekComparisonCell([]string{report.Optimizer.Requested.StatisticsPackage}), seekComparisonCell([]string{report.Optimizer.Effective.StatisticsPackage}))
	fmt.Fprintf(&b, "- Config SHA-256: %s\n", seekComparisonCell([]string{report.Input.ConfigSHA256}))
	fmt.Fprintf(&b, "- Baseline DDL SHA-256: %s\n", seekComparisonCell([]string{report.Input.BaselineDDLSHA256}))
	fmt.Fprintf(&b, "- Candidate DDL SHA-256: %s\n", seekComparisonCell([]string{report.Input.CandidateDDLSHA256}))
	fmt.Fprint(&b, "\n| Target | Status | Baseline scans | Candidate scans | Access paths equal |\n")
	fmt.Fprintln(&b, "| --- | --- | --- | --- | --- |")
	for _, target := range report.Targets {
		equal := "—"
		if target.AccessPathsEqual != nil {
			equal = fmt.Sprint(*target.AccessPathsEqual)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n",
			seekComparisonCell([]string{target.TargetID}), seekComparisonCell([]string{target.Status}),
			planCompareScanCell(target.Baseline), planCompareScanCell(target.Candidate), equal)
	}
	for _, target := range report.Targets {
		for _, side := range []struct {
			name   string
			report *planCompareSide
		}{
			{"Baseline", target.Baseline},
			{"Candidate", target.Candidate},
		} {
			if side.report != nil && side.report.Error != "" {
				fmt.Fprintf(&b, "\n- %s %s: %s\n", side.name, seekComparisonCell([]string{target.TargetID}),
					seekComparisonCell([]string{strings.Join(strings.Fields(side.report.Error), " ")}))
			}
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func planCompareScanCell(side *planCompareSide) string {
	if side == nil {
		return "missing"
	}
	if side.Status != planReportStatusOK {
		return seekComparisonCell([]string{side.Status})
	}
	targets := make([]string, 0, len(side.Scans))
	for _, scan := range side.Scans {
		target := scan.ScanTarget
		if scan.ScanTargetKind != "" {
			target += " (" + scan.ScanTargetKind + ")"
		}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	return seekComparisonCell(targets)
}

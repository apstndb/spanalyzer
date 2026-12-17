package querycli

import (
	"context"
	"strings"

	"cloud.google.com/go/spanner"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/plancontract"
)

// Index observation outcomes. observed means the snapshot refined the scan
// targets; unavailable means the snapshot could not be read; rejected means it
// was read but did not reconcile with the DDL. The last two keep the DDL-only
// targets, so a capture never fails because of the observation.
const (
	profileIndexObservationObserved    = "observed"
	profileIndexObservationUnavailable = "unavailable"
	profileIndexObservationRejected    = "rejected"
)

// profileIndexObservationLimitation states what an observation does not
// attest: the snapshot and the PROFILE captures use different transactions.
const profileIndexObservationLimitation = "INFORMATION_SCHEMA snapshot read in its own read-only transaction before the captures; assumes no schema change between the snapshot and the captures"

// profileIndexObservation records whether the profiled database's
// INFORMATION_SCHEMA index snapshot refined the scan targets. Counts are set
// only when the snapshot was read.
type profileIndexObservation struct {
	Status string `json:"status"`
	Source string `json:"source"`
	// Indexes counts the regular indexes in the snapshot; Managed counts
	// those Spanner manages, such as foreign-key backing indexes.
	Indexes *int `json:"indexes,omitempty"`
	Managed *int `json:"managed,omitempty"`
	// Scope is set when only part of the snapshot was reconciled. With
	// scan_ddl_tables, Indexes and Managed count the indexes on tables the
	// local DDL declares, and IgnoredIndexes and IgnoredManaged count those on
	// other tables of the attached database.
	Scope          string `json:"scope,omitempty"`
	IgnoredIndexes *int   `json:"ignored_indexes,omitempty"`
	IgnoredManaged *int   `json:"ignored_managed,omitempty"`
	Error          string `json:"error,omitempty"`
	Limitation     string `json:"limitation"`
}

// profileIndexObserver reads the regular indexes of one database.
type profileIndexObserver func(context.Context, *spanner.Client) ([]spanalyzer.MutationCountIndexObservation, error)

// profileObservedScanTargets returns the scan targets for the database behind
// client: the DDL's tables plus its indexes reconciled with an
// INFORMATION_SCHEMA snapshot of that same database. A nil observe keeps the
// DDL-only targets and reports no observation. DDL the analyzer cannot model
// yields no targets, as before.
func profileObservedScanTargets(ctx context.Context, observe profileIndexObserver, client *spanner.Client, ddl []string) ([]plancontract.ScanTarget, *profileIndexObservation) {
	if observe == nil {
		return profileDDLScanTargets(ddl), nil
	}
	if profileDDLScanTargets(ddl) == nil {
		return nil, nil
	}
	observed, err := observe(ctx, client)
	return mergeProfileObservedIndexes(ddl, observed, err)
}

// profileIndexScopeScanDDLTables limits an attached database's snapshot to
// the tables its local --scan-ddl declares.
const profileIndexScopeScanDDLTables = "scan_ddl_tables"

// profileScopedObservedScanTargets is profileObservedScanTargets for an
// attached database, which can hold tables that --scan-ddl does not declare.
// It reconciles only the snapshot rows on declared tables, so an index on an
// undeclared table neither rejects the observation nor adds a target, while
// a declared index that is missing or disagrees on a declared table still
// rejects it. Owned fixture databases, plan-report and mutation estimation
// keep reconciling the whole snapshot.
func profileScopedObservedScanTargets(ctx context.Context, observe profileIndexObserver, client *spanner.Client, ddl []string) ([]plancontract.ScanTarget, *profileIndexObservation) {
	declared := profileDDLScanTargets(ddl)
	if observe == nil || declared == nil {
		return declared, nil
	}
	tables := map[string]bool{}
	for _, target := range declared {
		if target.Kind == "table" {
			tables[strings.ToLower(target.Name)] = true
		}
	}
	observed, err := observe(ctx, client)
	var inScope []spanalyzer.MutationCountIndexObservation
	ignored, ignoredManaged := 0, 0
	for _, index := range observed {
		switch {
		case tables[strings.ToLower(index.Table)]:
			inScope = append(inScope, index)
		case index.Type != "PRIMARY_KEY":
			ignored++
			if index.Managed {
				ignoredManaged++
			}
		}
	}
	targets, receipt := mergeProfileObservedIndexes(ddl, inScope, err)
	receipt.Scope = profileIndexScopeScanDDLTables
	if err == nil {
		receipt.IgnoredIndexes, receipt.IgnoredManaged = &ignored, &ignoredManaged
	}
	return targets, receipt
}

// mergeProfileObservedIndexes reconciles DDL with an index snapshot the way
// plan-report does. WithObservedIndexes rejects a snapshot that omits or
// disagrees with a declared index, so declared targets are never replaced by
// evidence from another database; managed indexes are added under their
// observed names and are never derived from the DDL.
func mergeProfileObservedIndexes(ddl []string, observed []spanalyzer.MutationCountIndexObservation, observeErr error) ([]plancontract.ScanTarget, *profileIndexObservation) {
	declared := profileDDLScanTargets(ddl)
	receipt := &profileIndexObservation{Source: "information_schema_snapshot", Limitation: profileIndexObservationLimitation}
	if observeErr != nil {
		receipt.Status, receipt.Error = profileIndexObservationUnavailable, observeErr.Error()
		return declared, receipt
	}
	indexes, managed := 0, 0
	for _, index := range observed {
		if index.Type == "PRIMARY_KEY" {
			continue
		}
		indexes++
		if index.Managed {
			managed++
		}
	}
	receipt.Indexes, receipt.Managed = &indexes, &managed
	model, err := spanalyzer.NewMutationCountAnalyzer(strings.Join(ddl, ";\n"))
	if err == nil {
		model, err = model.WithObservedIndexes(model.SchemaSHA256(), observed)
	}
	if err != nil {
		receipt.Status, receipt.Error = profileIndexObservationRejected, err.Error()
		return declared, receipt
	}
	receipt.Status = profileIndexObservationObserved
	targets := make([]plancontract.ScanTarget, 0, len(declared))
	for _, target := range declared {
		if target.Kind != "secondary_index" {
			targets = append(targets, target)
		}
	}
	return append(targets, planReportIndexScanTargets(model.IndexCatalog())...), receipt
}

package spanalyzer

import "github.com/apstndb/spanalyzer/mutationcount"

// These aliases preserve the original API for existing callers. New callers
// can import mutationcount without linking the GoogleSQL frontend.
type (
	MutationCountAnalysis         = mutationcount.Analysis
	MutationCountAnalyzer         = mutationcount.Analyzer
	MutationCountBufferedCommit   = mutationcount.BufferedCommit
	MutationCountEstimate         = mutationcount.Estimate
	MutationCountIndex            = mutationcount.Index
	MutationCountIndexEffect      = mutationcount.IndexEffect
	MutationCountIndexObservation = mutationcount.IndexObservation
	MutationCountIndexSnapshot    = mutationcount.IndexSnapshot
	MutationCountInterval         = mutationcount.Interval
	MutationCountObservation      = mutationcount.Observation
	MutationCountOptions          = mutationcount.Options
	MutationCountReport           = mutationcount.Report
	MutationCountRowFacts         = mutationcount.RowFacts
	MutationCountStatement        = mutationcount.Statement
	MutationCountTransaction      = mutationcount.Transaction
	MutationWriteShape            = mutationcount.WriteShape
)

// NewMutationCountAnalyzer estimates write impact without executing the writes.
// See mutationcount.New for use with a parsed schema.
func NewMutationCountAnalyzer(ddl string) (*MutationCountAnalyzer, error) {
	return mutationcount.NewFromDDL(ddl)
}

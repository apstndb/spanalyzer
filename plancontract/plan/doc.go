// Package plan reads the structure of a Cloud Spanner query plan.
//
// NormalizeOperators and NormalizeOperatorEdges keep PlanNode indexes from the
// original capture. NormalizeAccessPaths reports what the scan can resolve
// without guessing missing schema or the origin of an ambiguous reference.
// Supply ScanTarget values to include physical key positions. The functions
// read their inputs for the duration of the call and do not execute queries.
package plan

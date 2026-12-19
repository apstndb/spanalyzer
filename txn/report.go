package txn

// Report describes the observations from a single input. Format describes
// field names in the export. It does not attest to the runtime that wrote it.
type Report struct {
	Format   string `json:"format"`
	WindowMS int64  `json:"hold_observation_ms"`
	SeedRows *int64 `json:"seed_rows"`
	Totals   Totals `json:"totals"`
	Cases    []Case `json:"cases"`
}

// Totals counts observations. DMLPending is nil when DMLObserved is zero.
// ControlFailures counts failures reported by the controlled fixture.
// Older exports do not report this check and leave the count nil.
type Totals struct {
	ControlFailures *int `json:"control_failures"`
	Cases           int  `json:"cases"`
	Rounds          int  `json:"rounds"`
	Pending         int  `json:"commit_pending"`
	DMLObserved     int  `json:"dml_observed_at_550ms"`
	DMLPending      *int `json:"dml_pending_at_550ms"`
}

// CaseKey identifies an experiment within its index layout. SQLHash binds
// both unmodified SQL strings and their roles, including an empty holder.
type CaseKey struct {
	Layout  string `json:"layout"`
	Name    string `json:"case"`
	SQLHash string `json:"sql_sha256"`
	Profile bool   `json:"holder_profile"`
}

// Case keeps the last readback and holder measurements at their original
// granularity. They are not individual receipts for every round.
type Case struct {
	CaseKey
	HasHolder         bool    `json:"has_holder"`
	HolderRowsScanned *int64  `json:"holder_rows_scanned"`
	HolderValueHash   *string `json:"holder_value_sha256"`
	ReadbackHash      string  `json:"readback_sha256"`
	Rounds            []Round `json:"rounds"`
}

// Round captures the writer's DML and Commit. The optional DML checkpoint
// has its own fixed timestamp, independent of the Commit observation window.
type Round struct {
	Number        int     `json:"round"`
	Pending       bool    `json:"outstanding_before_holder_release"`
	CommitCode    string  `json:"commit_code"`
	AffectedRows  int64   `json:"affected_rows"`
	DMLCode       *string `json:"dml_code"`
	DMLPending    *bool   `json:"dml_outstanding_at_550ms"`
	HolderOpen    *bool   `json:"holder_open_at_commit"`
	DMLMS         int64   `json:"dml_ms"`
	CommitMS      int64   `json:"commit_ms"`
	HolderRelease *string `json:"holder_release"`
	// AfterReleaseMS is signed. The writer can finish while the holder's
	// rollback RPC is still in flight. The probes subtract its return time.
	AfterReleaseMS *int64 `json:"after_holder_release_ms"`
}

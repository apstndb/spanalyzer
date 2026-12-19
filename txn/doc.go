// Package txn inspects saved transaction observations without opening a database.
//
// Inspect reads the contests section of the managed and Omni order/limit
// experiment exports. It preserves case-level readbacks separately from
// per-round observations. Missing measurements remain absent. A pending Commit
// records what the probe observed before releasing the holder. It does not
// identify a blocking transaction or establish why the Commit was pending.
//
// Compare matches layout, case label, exact SQL strings, holder PROFILE mode
// and round. It compares outcomes at the same observation window and reports
// unmatched rounds. Elapsed times are descriptive and never decide the match.
// Digests keep SQL and readback values out of reports. They are deterministic
// and should not be treated as anonymization.
//
// This experimental API covers the saved contest formats only.
package txn

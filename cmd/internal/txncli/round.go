package txncli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cloud.google.com/go/spanner"
	spannerapi "cloud.google.com/go/spanner/apiv1"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/googleapis/gax-go/v2"
)

const roundTimeout = 20 * time.Second

// One logical writer attempt per sample. The explicit multiplexed precommit
// handoff is part of that attempt. Transient errors fail the measurement.
var noRetry = gax.WithRetry(func() gax.Retryer { return nil })

type contestSessions struct {
	api            *spannerapi.Client
	holder, writer string
}

func runRound(ctx context.Context, sessions contestSessions, client *spanner.Client, layout string, spec contestSpec, round int) (contestCase, evidence, error) {
	ctx, cancel := context.WithTimeout(ctx, roundTimeout)
	defer cancel()

	out := contestCase{
		Case: spec.name, ID: spec.id, Profile: spec.profile, HolderSQL: spec.holder,
		WriterSQL: fmt.Sprintf("UPDATE Songs SET %s WHERE SingerId=1 AND AlbumId=1 AND TrackId=%d", spec.assignment, spec.id),
	}
	proof := evidence{evidenceKey: evidenceKey{layout, spec.name, round}}
	if _, err := client.Apply(ctx, []*spanner.Mutation{restore(spec.id)}); err != nil {
		return out, proof, fmt.Errorf("restore fixture row: %w", err)
	}
	api := sessions.api
	var release func(context.Context) error
	var holderReadDone time.Time
	if spec.holder != "" {
		holder, err := begin(ctx, api, sessions.holder)
		if err != nil {
			return out, proof, fmt.Errorf("begin holder: %w", err)
		}
		released := false
		release = func(ctx context.Context) error {
			err := api.Rollback(ctx, &spannerpb.RollbackRequest{Session: sessions.holder, TransactionId: holder.GetId()})
			released = err == nil
			return err
		}
		defer func() {
			if !released {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				defer cancel()
				_ = release(ctx)
			}
		}()
		mode := spannerpb.ExecuteSqlRequest_NORMAL
		if spec.profile {
			mode = spannerpb.ExecuteSqlRequest_PROFILE
		}
		resp, err := api.ExecuteSql(ctx, &spannerpb.ExecuteSqlRequest{
			Session: sessions.holder, Transaction: txID(holder.GetId()), Sql: spec.holder, QueryMode: mode,
		})
		holderReadDone = time.Now()
		if err != nil {
			return out, proof, fmt.Errorf("holder read: %w", err)
		}
		want := "0001"
		if spec.holder == pointRead {
			want = "1"
		}
		rows := resp.GetRows()
		if len(rows) != 1 || len(rows[0].GetValues()) != 1 || rows[0].GetValues()[0].GetStringValue() != want {
			return out, proof, fmt.Errorf("holder read did not return the expected single value %q", want)
		}
		out.Value = want
		if spec.profile {
			if err := profileEvidence(resp, &out, &proof); err != nil {
				return out, proof, err
			}
		}
	}
	writer, err := begin(ctx, api, sessions.writer)
	if err != nil {
		return out, proof, fmt.Errorf("begin writer: %w", err)
	}
	sample := contestRound{Round: round}
	dmlStart := time.Now()
	dml, err := api.ExecuteSql(ctx, &spannerpb.ExecuteSqlRequest{
		Session: sessions.writer, Transaction: txID(writer.GetId()), Sql: out.WriterSQL, Seqno: 1,
	}, noRetry)
	dmlDone := time.Now()
	sample.DMLMS = dmlDone.Sub(dmlStart).Milliseconds()
	if err != nil {
		return out, proof, fmt.Errorf("writer DML before Commit: %w", err)
	}
	sample.Affected = dml.GetStats().GetRowCountExact()
	if sample.Affected != 1 {
		return out, proof, fmt.Errorf("writer DML affected %d rows, want 1", sample.Affected)
	}

	commit := func(ctx context.Context) (time.Time, error) {
		token := writer.GetPrecommitToken()
		if dmlToken := dml.GetPrecommitToken(); dmlToken != nil && (token == nil || token.GetSeqNum() < dmlToken.GetSeqNum()) {
			token = dmlToken
		}
		req := &spannerpb.CommitRequest{
			Session: sessions.writer, Transaction: &spannerpb.CommitRequest_TransactionId{TransactionId: writer.GetId()}, PrecommitToken: token,
		}
		resp, err := api.Commit(ctx, req, noRetry)
		if err == nil && resp.GetMultiplexedSessionRetry() != nil {
			req.PrecommitToken = resp.GetPrecommitToken()
			resp, err = api.Commit(ctx, req, noRetry)
		}
		if err != nil {
			return time.Time{}, err
		}
		if stamp := resp.GetCommitTimestamp(); stamp != nil {
			return stamp.AsTime(), stamp.CheckValid()
		}
		return time.Time{}, errors.New("writer Commit did not return a timestamp")
	}
	timing, err := observeCommit(ctx, window, commit, release)
	if err != nil {
		return out, proof, err
	}
	proof.CommitStart = timing.start.UTC()
	proof.ObservedUS = timing.observed.Sub(timing.start).Microseconds()
	proof.CommitUS = timing.end.Sub(timing.start).Microseconds()
	proof.CommitTimestamp = timing.timestamp
	proof.DMLStartUS = offsetUS(dmlStart, timing.start)
	proof.DMLDoneUS = offsetUS(dmlDone, timing.start)
	sample.CommitCode = "OK"
	sample.CommitMS = timing.end.Sub(timing.start).Milliseconds()
	sample.Pending = timing.pending
	if release != nil {
		proof.HolderReadDoneUS = offsetUS(holderReadDone, timing.start)
		proof.RollbackStartUS = offsetUS(timing.rollbackStart, timing.start)
		proof.RollbackDoneUS = offsetUS(timing.rollbackDone, timing.start)
		sample.Release = "rollback OK"
		if sample.Pending {
			after := timing.end.Sub(timing.rollbackDone).Milliseconds()
			sample.AfterReleaseMS = &after
		}
	}

	ro := client.Single()
	defer ro.Close()
	row, err := ro.ReadRow(ctx, "Songs", spanner.Key{int64(1), int64(1), int64(spec.id)}, []string{"SongName", "Duration"})
	if err != nil {
		return out, proof, fmt.Errorf("post-Commit readback: %w", err)
	}
	if err := row.Columns(&out.Key, &out.Duration); err != nil {
		return out, proof, fmt.Errorf("post-Commit row shape: %w", err)
	}
	key, duration := fmt.Sprintf("%04d", spec.id), int64(spec.id)
	switch spec.assignment {
	case payload:
		duration++
	case outside:
		key = "other-row"
	case enter:
		key = "0000"
	}
	if out.Key != key || out.Duration != duration {
		return out, proof, fmt.Errorf("unexpected post-Commit row (%q, %d), want (%q, %d)", out.Key, out.Duration, key, duration)
	}
	if _, err := client.Apply(ctx, []*spanner.Mutation{restore(spec.id)}); err != nil {
		return out, proof, fmt.Errorf("restore post-Commit row: %w", err)
	}
	out.Rounds = []contestRound{sample}
	return out, proof, nil
}

func offsetUS(event, start time.Time) *int64 {
	delta := event.Sub(start).Microseconds()
	return &delta
}

func begin(ctx context.Context, api *spannerapi.Client, session string) (*spannerpb.Transaction, error) {
	tx, err := api.BeginTransaction(ctx, &spannerpb.BeginTransactionRequest{
		Session: session,
		Options: &spannerpb.TransactionOptions{
			IsolationLevel: spannerpb.TransactionOptions_SERIALIZABLE,
			Mode: &spannerpb.TransactionOptions_ReadWrite_{ReadWrite: &spannerpb.TransactionOptions_ReadWrite{
				ReadLockMode: spannerpb.TransactionOptions_ReadWrite_PESSIMISTIC,
			}},
		},
	})
	if err == nil && len(tx.GetId()) == 0 {
		err = errors.New("transaction response lacked an ID")
	}
	return tx, err
}

func txID(id []byte) *spannerpb.TransactionSelector {
	return &spannerpb.TransactionSelector{Selector: &spannerpb.TransactionSelector_Id{Id: id}}
}

func profileEvidence(resp *spannerpb.ResultSet, out *contestCase, proof *evidence) error {
	fields := resp.GetStats().GetQueryStats().GetFields()
	out.RowsScanned = fields["rows_scanned"].GetStringValue()
	proof.OptimizerVersion = fields["optimizer_version"].GetStringValue()
	if value := fields["optimizer_statistics_package"]; value != nil {
		pkg := value.GetStringValue()
		proof.StatisticsPackage = &pkg
	}
	for _, node := range resp.GetStats().GetQueryPlan().GetPlanNodes() {
		if node.GetDisplayName() == "Scan" {
			proof.Scans = append(proof.Scans, scan{
				node.GetMetadata().GetFields()["scan_target"].GetStringValue(),
				node.GetExecutionStats().GetFields()["scanned_rows"].GetStructValue().GetFields()["total"].GetStringValue(),
			})
		}
	}
	if out.RowsScanned != "1" || proof.OptimizerVersion != "9" || len(proof.Scans) != 1 ||
		proof.Scans[0] != (scan{"SongsBySongName", "1"}) {
		return fmt.Errorf("unexpected PROFILE shape: optimizer=%q rows=%q scans=%v", proof.OptimizerVersion, out.RowsScanned, proof.Scans)
	}
	return nil
}

type commitTiming struct {
	start, observed, end, rollbackStart, rollbackDone, timestamp time.Time
	pending                                                      bool
}

// observeCommit samples a single writer Commit sequence (including any
// multiplexed precommit handoff). The nominal deadline determines the
// checkpoint. The actual observation and rollback can occur later.
func observeCommit(ctx context.Context, window time.Duration, commit func(context.Context) (time.Time, error), release func(context.Context) error) (commitTiming, error) {
	type outcome struct {
		end, timestamp time.Time
		err            error
	}
	var timing commitTiming
	started := make(chan time.Time, 1)
	completed := make(chan outcome, 1)
	go func() {
		started <- time.Now()
		timestamp, err := commit(ctx)
		completed <- outcome{time.Now(), timestamp, err}
	}()
	timing.start = <-started
	deadline := timing.start.Add(window)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	var result outcome
	var finished bool
	select {
	case result = <-completed:
		finished = true
	case <-timer.C:
	case <-ctx.Done():
	}
	timing.observed = time.Now()

	var releaseErr error
	if release != nil {
		timing.rollbackStart = time.Now()
		releaseErr = release(ctx)
		timing.rollbackDone = time.Now()
		if releaseErr != nil {
			releaseErr = fmt.Errorf("holder rollback: %w", releaseErr)
		}
	}
	if !finished {
		result = <-completed
	}
	if result.err != nil {
		result.err = fmt.Errorf("writer Commit: %w", result.err)
	}
	timing.end, timing.timestamp = result.end, result.timestamp
	timing.pending = !result.end.Before(deadline)
	return timing, errors.Join(ctx.Err(), result.err, releaseErr)
}

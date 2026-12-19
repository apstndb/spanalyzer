package txncli

import (
	"context"
	"errors"
	"testing"
	"time"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestProfileEvidenceOptionalPackage(t *testing.T) {
	fields := func(values map[string]any) *structpb.Struct {
		m, err := structpb.NewStruct(values)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	stats := &spannerpb.ResultSetStats{
		QueryStats: fields(map[string]any{"rows_scanned": "1", "optimizer_version": "9"}),
		QueryPlan: &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{{
			DisplayName:    "Scan",
			Metadata:       fields(map[string]any{"scan_target": "SongsBySongName"}),
			ExecutionStats: fields(map[string]any{"scanned_rows": map[string]any{"total": "1"}}),
		}}},
	}
	for _, present := range []bool{false, true} {
		if present {
			stats.QueryStats.Fields["optimizer_statistics_package"] = structpb.NewStringValue("")
		}
		var proof evidence
		if err := profileEvidence(&spannerpb.ResultSet{Stats: stats}, &contestCase{}, &proof); err != nil {
			t.Fatal(err)
		}
		if (proof.StatisticsPackage != nil) != present {
			t.Errorf("present=%v, package=%v", present, proof.StatisticsPackage)
		}
	}
}

func TestCommitObservation(t *testing.T) {
	t.Run("held until rollback", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		rollback := make(chan struct{})
		stamp := time.Now()
		const window = 5 * time.Millisecond
		result, err := observeCommit(ctx, window, func(ctx context.Context) (time.Time, error) {
			select {
			case <-rollback:
				return stamp, nil
			case <-ctx.Done():
				return time.Time{}, ctx.Err()
			}
		}, func(context.Context) error {
			close(rollback)
			return nil
		})
		if err != nil || !result.pending || !result.timestamp.Equal(stamp) ||
			result.observed.Sub(result.start) < window ||
			result.rollbackStart.Before(result.observed) ||
			result.end.Before(result.rollbackStart) ||
			result.rollbackDone.Before(result.rollbackStart) {
			t.Fatalf("timing=%+v, error=%v", result, err)
		}
	})

	t.Run("completed before rollback", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		stamp := time.Now()
		result, err := observeCommit(ctx, time.Second, func(context.Context) (time.Time, error) {
			return stamp, nil
		}, func(context.Context) error { return nil })
		if err != nil || result.pending || !result.timestamp.Equal(stamp) ||
			result.rollbackStart.Before(result.end) {
			t.Fatalf("timing=%+v, error=%v", result, err)
		}
	})

	t.Run("commit and rollback errors", func(t *testing.T) {
		commitErr, releaseErr := errors.New("commit error"), errors.New("rollback error")
		_, err := observeCommit(t.Context(), time.Second, func(context.Context) (time.Time, error) {
			return time.Time{}, commitErr
		}, func(context.Context) error { return releaseErr })
		if !errors.Is(err, commitErr) || !errors.Is(err, releaseErr) {
			t.Fatalf("got %v", err)
		}
	})
}

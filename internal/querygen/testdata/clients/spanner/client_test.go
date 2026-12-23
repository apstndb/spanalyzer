package singers

import (
	"context"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/spanner"
	pb "cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type fixture struct {
	pb.UnimplementedSpannerServer
	queries chan *pb.ExecuteSqlRequest
	commits chan *pb.CommitRequest
	result  *pb.PartialResultSet
}

func (f *fixture) CreateSession(_ context.Context, req *pb.CreateSessionRequest) (*pb.Session, error) {
	return &pb.Session{Name: req.Database + "/sessions/one", Multiplexed: true}, nil
}

func (f *fixture) ExecuteStreamingSql(req *pb.ExecuteSqlRequest, stream pb.Spanner_ExecuteStreamingSqlServer) error {
	select {
	case f.queries <- req:
		return stream.Send(f.result)
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
}

func (f *fixture) Commit(ctx context.Context, req *pb.CommitRequest) (*pb.CommitResponse, error) {
	select {
	case f.commits <- req:
		return &pb.CommitResponse{CommitTimestamp: timestamppb.Now()}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func newClient(t *testing.T, result *pb.PartialResultSet) (*spanner.Client, *fixture) {
	t.Helper()
	// Skip the client's GCE metadata probes, even when native metrics are
	// disabled. WithGRPCConn supplies the actual in-memory transport.
	t.Setenv("SPANNER_EMULATOR_HOST", "fixture.invalid:1")
	f := &fixture{queries: make(chan *pb.ExecuteSqlRequest, 1), commits: make(chan *pb.CommitRequest, 1), result: result}
	lis := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pb.RegisterSpannerServer(server, f)
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///fixture", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := spanner.NewClientWithConfig(t.Context(), "projects/example/instances/test/databases/fixture",
		spanner.ClientConfig{DisableNativeMetrics: true}, option.WithoutAuthentication(), option.WithGRPCConn(conn))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client, f
}

func TestReadAll(t *testing.T) {
	const name = "Maria"
	client, f := newClient(t, &pb.PartialResultSet{
		Metadata: &pb.ResultSetMetadata{RowType: &pb.StructType{Fields: []*pb.StructType_Field{
			{Name: "SingerId", Type: &pb.Type{Code: pb.TypeCode_INT64}},
			{Name: "Name", Type: &pb.Type{Code: pb.TypeCode_STRING}},
		}}},
		Values: []*structpb.Value{structpb.NewStringValue("43"), structpb.NewStringValue(name)},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for _, params := range []FindParams{
		{}, {Name: new(name), Ids: []int64{}}, {Ids: []int64{43}}, {Name: new(name), Ids: []int64{43}},
	} {
		tx := client.Single()
		rows, err := FindAll(ctx, tx, params)
		tx.Close()
		if err != nil || len(rows) != 1 {
			t.Fatalf("FindAll: rows=%v err=%v", rows, err)
		}
		if got := rows[0]; got.SingerId != 43 || !got.Name.Valid || got.Name.StringVal != name {
			t.Fatalf("FindAll: %+v", got)
		}
		select {
		case req := <-f.queries:
			args := req.GetParams().GetFields()
			arg, bound := args["name"]
			if strings.Contains(req.Sql, "@name") != (params.Name != nil) || bound != (params.Name != nil) || bound && arg.GetStringValue() != name {
				t.Fatalf("name=%v: SQL=%s params=%v", params.Name, req.Sql, req.Params)
			}
			ids, bound := args["ids"]
			wantIDs := len(params.Ids) > 0
			values := ids.GetListValue().GetValues()
			if strings.Contains(req.Sql, "@ids") != wantIDs || bound != wantIDs || bound && (len(values) != 1 || values[0].GetStringValue() != "43") {
				t.Fatalf("ids=%v: SQL=%s params=%v", params.Ids, req.Sql, req.Params)
			}
		default:
			t.Fatal("missing ExecuteStreamingSql request")
		}
	}
}

func TestWrite(t *testing.T) {
	client, f := newClient(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	row := SingerWrite{SingerId: 43, Name: spanner.NullString{StringVal: "Maria", Valid: true}}
	for _, stmt := range []spanner.Statement{row.SaveDMLStatement(), row.AddDMLStatement()} {
		if !strings.Contains(stmt.SQL, "VALUES (@SingerId, @Name)") || stmt.Params["SingerId"] != row.SingerId || stmt.Params["Name"] != row.Name {
			t.Fatalf("DML statement: %+v", stmt)
		}
	}
	commit := func(m *spanner.Mutation, err error) *pb.Mutation {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Apply(ctx, []*spanner.Mutation{m}, spanner.ApplyAtLeastOnce()); err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-f.commits:
			if len(req.Mutations) != 1 {
				t.Fatalf("mutations = %v", req.Mutations)
			}
			return req.Mutations[0]
		default:
			t.Fatal("missing Commit request")
			return nil
		}
	}
	for op, got := range map[string]*pb.Mutation_Write{
		"upsert":  commit(row.SaveMutation()).GetInsertOrUpdate(),
		"insert":  commit(row.AddMutation()).GetInsert(),
		"replace": commit(row.ReplaceMutation()).GetReplace(),
	} {
		if got.GetTable() != "Singers" || !slices.Equal(got.Columns, []string{"SingerId", "Name"}) ||
			len(got.Values) != 1 || len(got.Values[0].Values) != 2 ||
			got.Values[0].Values[0].GetStringValue() != "43" || got.Values[0].Values[1].GetStringValue() != "Maria" {
			t.Fatalf("%s: %v", op, got)
		}
	}
	sharded := ShardedWrite{SingerId: row.SingerId, Name: row.Name}
	stmt := sharded.SaveShardedDMLStatement()
	if len(stmt.Params) != 2 || strings.Contains(stmt.SQL, "@Shard") || !strings.Contains(stmt.SQL, "VALUES (@SingerId, @Name)") {
		t.Fatalf("sharded upsert statement: %+v", stmt)
	}
	got := commit(sharded.SaveShardedMutation()).GetInsertOrUpdate()
	if got.GetTable() != "ShardedSingers" || !slices.Equal(got.Columns, []string{"SingerId", "Name"}) ||
		len(got.Values) != 1 || len(got.Values[0].Values) != 2 || got.Values[0].Values[0].GetStringValue() != "43" || got.Values[0].Values[1].GetStringValue() != "Maria" {
		t.Fatalf("sharded upsert: %v", got)
	}
}

func TestFindNullableKeepsComparison(t *testing.T) {
	client, f := newClient(t, &pb.PartialResultSet{
		Metadata: &pb.ResultSetMetadata{RowType: &pb.StructType{Fields: []*pb.StructType_Field{
			{Name: "SingerId", Type: &pb.Type{Code: pb.TypeCode_INT64}},
		}}},
		Values: []*structpb.Value{structpb.NewStringValue("43")},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for _, name := range []spanner.NullString{{}, {StringVal: "Maria", Valid: true}} {
		tx := client.Single()
		_, err := FindNullableAll(ctx, tx, FindNullableParams{Name: name})
		tx.Close()
		if err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-f.queries:
			arg := req.GetParams().GetFields()["name"]
			if !strings.Contains(req.Sql, "Name IS NOT DISTINCT FROM @name") || arg == nil ||
				req.GetParamTypes()["name"].GetCode() != pb.TypeCode_STRING {
				t.Fatalf("unexpected SQL or binding for %+v: %v", name, req)
			}
			if name.Valid {
				if arg.GetStringValue() != name.StringVal {
					t.Fatal(arg)
				}
			} else if _, ok := arg.Kind.(*structpb.Value_NullValue); !ok {
				t.Fatalf("expected a bound NULL, got %v", arg)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

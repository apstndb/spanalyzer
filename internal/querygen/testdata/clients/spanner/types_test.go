package singers

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"cloud.google.com/go/spanner"
	pb "cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestReadShadow(t *testing.T) {
	client, _ := newClient(t, &pb.PartialResultSet{
		Metadata: &pb.ResultSetMetadata{RowType: &pb.StructType{Fields: []*pb.StructType_Field{
			{Name: "Info", Type: &pb.Type{Code: pb.TypeCode_INT64}},
			{Name: "Status", Type: &pb.Type{Code: pb.TypeCode_STRING}},
		}}},
		Values: []*structpb.Value{structpb.NewStringValue("42"), structpb.NewStringValue("open")},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tx := client.Single()
	defer tx.Close()
	rows, err := ReadShadowAll(ctx, tx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ReadShadowAll: %v, %v", rows, err)
	}
	if got := rows[0]; any(got.Info) != (spanner.NullInt64{Int64: 42, Valid: true}) ||
		any(got.Status) != (spanner.NullString{StringVal: "open", Valid: true}) {
		t.Fatalf("shadowed fields: %+v", got)
	}
}

func TestTypedRead(t *testing.T) {
	message := &pb.Type{Code: pb.TypeCode_PROTO, ProtoTypeFqn: "examples.shipping.Order"}
	enum := &pb.Type{Code: pb.TypeCode_ENUM, ProtoTypeFqn: "examples.user.User.UserType"}
	token := &pb.Type{Code: pb.TypeCode_UUID}
	payload := &pb.Type{Code: pb.TypeCode_JSON}
	const id = "123e4567-e89b-12d3-a456-426614174000"
	const doc = `{"name":"Maria"}`
	fields := []*pb.StructType_Field{
		{Name: "Info", Type: message},
		{Name: "Status", Type: enum},
		{Name: "History", Type: &pb.Type{Code: pb.TypeCode_ARRAY, ArrayElementType: enum}},
		{Name: "Messages", Type: &pb.Type{Code: pb.TypeCode_ARRAY, ArrayElementType: message}},
		{Name: "Token", Type: token},
		{Name: "Payload", Type: payload},
		{Name: "Span", Type: &pb.Type{Code: pb.TypeCode_INTERVAL}},
		{Name: "MaybeToken", Type: token},
		{Name: "MaybePayload", Type: payload},
		{Name: "Kind", Type: enum},
		{Name: "Term", Type: &pb.Type{Code: pb.TypeCode_INTERVAL}},
		{Name: "Past", Type: &pb.Type{Code: pb.TypeCode_ARRAY, ArrayElementType: enum}},
	}
	var values []*structpb.Value
	for _, raw := range []any{
		"CgF4", "1", []any{"0", nil, "1"}, []any{"CgF4", nil, ""}, id, doc, "P3D", id, doc, "1", "P3D", []any{"0", nil, "1"},
		nil, nil, nil, nil, id, "null", nil, nil, nil, "0", "P3D", []any{},
		"", "0", []any{}, []any{}, id, doc, nil, nil, nil, "1", "P3D", []any{},
	} {
		value, err := structpb.NewValue(raw)
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	client, _ := newClient(t, &pb.PartialResultSet{
		Metadata: &pb.ResultSetMetadata{RowType: &pb.StructType{Fields: fields}}, Values: values,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tx := client.Single()
	defer tx.Close()
	rows, err := ReadTypesAll(ctx, tx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("ReadTypesAll: %v, %v", rows, err)
	}
	first, nulls, empty := rows[0], rows[1], rows[2]
	if !slices.Equal(first.History, first.Past) || nulls.Past == nil || len(nulls.Past) != 0 {
		t.Fatalf("required ARRAY elements: %#v, %#v", first.Past, nulls.Past)
	}
	want := []byte{10, 1, 'x'}
	if !bytes.Equal(first.Info, want) || !first.Status.Valid || first.Status.Int64 != 1 ||
		len(first.History) != 3 || !first.History[0].Valid || first.History[0].Int64 != 0 || first.History[1].Valid ||
		!first.History[2].Valid || first.History[2].Int64 != 1 ||
		len(first.Messages) != 3 || !bytes.Equal(first.Messages[0], want) || first.Messages[1] != nil ||
		first.Messages[2] == nil || len(first.Messages[2]) != 0 {
		t.Fatalf("PROTO and ENUM values: %+v", first)
	}
	if first.Token != uuid.MustParse(id) || !first.MaybeToken.Valid || first.MaybeToken.UUID != first.Token ||
		!first.Payload.Valid || !first.MaybePayload.Valid ||
		!first.Span.Valid || first.Span.Interval.Days != 3 || first.Term.Days != 3 || first.Kind != 1 || nulls.Kind != 0 {
		t.Fatalf("UUID, JSON and INTERVAL values: %+v", first)
	}
	for _, value := range []any{first.Payload.Value, first.MaybePayload.Value} {
		if obj, ok := value.(map[string]any); !ok || obj["name"] != "Maria" {
			t.Fatalf("JSON object: %#v", value)
		}
	}
	if nulls.Info != nil || nulls.Status.Valid || nulls.History != nil || nulls.Messages != nil ||
		nulls.MaybeToken.Valid || nulls.MaybePayload.Valid || nulls.Span.Valid ||
		!nulls.Payload.Valid || nulls.Payload.Value != nil {
		t.Fatalf("SQL NULL and JSON null: %+v", nulls)
	}
	if empty.Info == nil || len(empty.Info) != 0 || !empty.Status.Valid || empty.Status.Int64 != 0 ||
		empty.History == nil || len(empty.History) != 0 || empty.Messages == nil || len(empty.Messages) != 0 {
		t.Fatalf("empty values: %+v", empty)
	}
}

// A write-only PROTO field still accepts a concrete message.
var _ = ExtendedWrite{Info: spanner.NullProtoMessage{}}

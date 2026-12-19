package txn

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// The surrounding export may contain unrelated PLAN and statistics sections.
// Decode only the objects used for pairing. Read keys literally, since
// encoding/json normally accepts duplicates and case-insensitive field aliases.
type object map[string]json.RawMessage

func (o *object) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errors.New("expected an object")
	}
	fields := make(object)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil {
			return errors.New("invalid or duplicate field")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return errors.New("invalid value")
		}
		fields[key] = raw
	}
	*o = fields
	return nil
}

// field names come only from the reader. Do not echo arbitrary input keys,
// SQL text, readbacks or parser error fragments in diagnostics.
type field struct {
	name  string
	value any
}

func (o object) read(fields ...field) error {
	for _, f := range fields {
		raw, ok := o[f.name]
		if !ok {
			return fmt.Errorf("missing %s", f.name)
		}
		if bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, f.value) != nil {
			return fmt.Errorf("invalid %s", f.name)
		}
		delete(o, f.name)
	}
	return nil
}

func (o object) optional(name string, dst any) error {
	if _, ok := o[name]; !ok {
		return nil
	}
	return o.read(field{name, dst})
}

func (o object) done() error {
	if len(o) > 0 {
		return errors.New("unexpected field in contest data")
	}
	return nil
}

func parseRound(o object, managed bool) (Round, error) {
	var r Round
	if err := o.read(
		field{"round", &r.Number},
		field{"outstanding_before_holder_release", &r.Pending},
		field{"commit_code", &r.CommitCode},
		field{"affected_rows", &r.AffectedRows},
		field{"dml_ms", &r.DMLMS},
		field{"commit_ms", &r.CommitMS},
	); err != nil {
		return Round{}, err
	}
	if err := o.optional("after_holder_release_ms", &r.AfterReleaseMS); err != nil {
		return Round{}, err
	}
	if r.Number <= 0 || r.AffectedRows < 0 || r.DMLMS < 0 || r.CommitMS < 0 || strings.TrimSpace(r.CommitCode) == "" {
		return Round{}, errors.New("invalid round, writer result or timing")
	}
	if managed {
		if err := o.read(
			field{"dml_code", &r.DMLCode},
			field{"dml_outstanding_at_550ms", &r.DMLPending},
			field{"holder_open_at_commit", &r.HolderOpen},
		); err != nil {
			return Round{}, err
		}
		if strings.TrimSpace(*r.DMLCode) == "" {
			return Round{}, errors.New("empty dml_code")
		}
	} else {
		// This is a rollback receipt, not a sample of holder state at Commit.
		if err := o.optional("holder_release", &r.HolderRelease); err != nil {
			return Round{}, err
		}
		if r.HolderRelease != nil && *r.HolderRelease != "rollback OK" {
			return Round{}, errors.New("unrecognized holder_release receipt")
		}
	}
	return r, o.done()
}

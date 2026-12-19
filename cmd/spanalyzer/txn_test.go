package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const contest = `{"contests":{"hold_observation_ms":550,"ascending_index_only":[{
 "case":"control","holder_sql":"","writer_sql":"UPDATE Songs SET SongName='private'",
 "holder_profile":false,"after_key":"private","after_duration":2,
 "samples":[{"round":1,"dml_ms":10,"affected_rows":1,"commit_ms":0,"commit_code":"OK","outstanding_before_holder_release":false}]
}]}}`

func TestTxnHelp(t *testing.T) {
	for _, action := range []string{"inspect", "compare", "measure"} {
		code, out, diag := invoke("", "txn", action, "--help")
		if code != 0 || !strings.Contains(out+diag, "Usage of spanalyzer txn "+action+":") {
			t.Fatalf("%s help status=%d %s%s", action, code, out, diag)
		}
	}
	code, out, _ := invoke("", "txn", "--help")
	if code != 0 || !strings.Contains(out, "txn inspect") || !strings.Contains(out, "txn compare") || !strings.Contains(out, "txn measure") {
		t.Fatalf("group help status=%d %s", code, out)
	}
}

func TestTxn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	if err := os.WriteFile(path, []byte(contest), 0600); err != nil {
		t.Fatal(err)
	}
	failedControl := `{"measurement":{"fixture":"songs-order-limit-v1alpha","control_failures":[{"case":"private","round":1}]},` + contest[1:]
	diff := strings.Replace(contest, `"affected_rows":1`, `"affected_rows":0`, 1)
	for _, tc := range []struct {
		input string
		args  []string
		code  int
		want  string
	}{
		{contest, []string{"inspect", "--input", "-"}, 0, `"dml_pending_at_550ms":null`},
		{"", []string{"inspect", "--input", path}, 0, `"holder_rows_scanned":null`},
		{contest, []string{"compare", "--check", "--baseline", path, "--candidate", "-"}, 0, `"match":true`},
		{failedControl, []string{"compare", "--baseline", "-", "--candidate", path}, 0, `"control_failures":1`},
		{failedControl, []string{"compare", "--check", "--baseline", "-", "--candidate", path}, 1, `"match":true`},
		{failedControl, []string{"compare", "--check", "--baseline", path, "--candidate", "-"}, 1, `"control_failures":1`},
		{diff, []string{"compare", "--baseline", "-", "--candidate", path}, 0, `"match":false`},
		{diff, []string{"compare", "--check", "--baseline", "-", "--candidate", path}, 1, `"fields":["affected_rows"]`},
		{"", []string{"compare", "--baseline", "-", "--candidate", "-"}, 2, ""},
		{"", []string{"compare", "--candidate", path}, 2, ""},
		{"", []string{"inspect", "--input", path, "extra"}, 2, ""},
		{"", []string{"inspect", "--input", path + ".missing"}, 1, ""},
		{"", []string{"inspect", "--check"}, 2, ""},
		{"", []string{"run"}, 2, ""},
		{"", []string{"measure", "--rounds", "0"}, 2, ""},
		{"", []string{"measure", "--rounds", "4"}, 2, ""},
		{"", []string{"measure", "--endpoint", "localhost:9010"}, 2, ""},
		{contest + contest, []string{"compare", "--baseline", path, "--candidate", "-"}, 1, ""},
	} {
		code, out, diag := invoke(tc.input, append([]string{"txn"}, tc.args...)...)
		if code != tc.code || strings.Contains(out+diag, "private") ||
			(tc.want != "" && (!json.Valid([]byte(out)) || !strings.Contains(out, tc.want) || diag != "")) ||
			(tc.want == "" && (diag == "" || out != "")) {
			t.Errorf("%v: status=%d out=%s err=%s", tc.args, code, out, diag)
		}
	}
}

type txnBrokenOutput struct{}

func (txnBrokenOutput) Write([]byte) (int, error) { return 0, errors.New("output failed") }

func TestTxnWriteFailure(t *testing.T) {
	if got := run([]string{"txn", "inspect", "--input", "-"}, strings.NewReader(contest), txnBrokenOutput{}, io.Discard); got != 1 {
		t.Errorf("got exit %d", got)
	}
}

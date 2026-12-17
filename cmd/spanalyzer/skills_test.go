package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise just the documented, local examples. Do not execute arbitrary
// commands from Markdown. The tests supply all arguments and check that the
// matching command is still documented. Absolute paths exercise another
// project's working directory, including config-relative inputs.
func TestOfflineSkillExamples(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	const cli = "go run ./cmd/spanalyzer "
	const config = "testdata/querygen.yaml"
	const plan = "cmd/spanner-query-gen/testdata/scan_relationships/omni_index_back_join_r6.json"
	const captured = "cmd/spanner-query-gen/testdata/profile_compare/"
	const baseline = captured + "omni_select_base_r4lts3.json"
	const other = captured + "omni_select_renamed_r4lts3.json"
	const writes = "testdata/mutation-count/"
	const mutation = "analyze --mode mutation_count --output json --ddl " + writes + "schema.sql --mutations-file " + writes + "update.json"
	for _, tt := range []struct {
		skill, command string
		want           []string
	}{
		{"spanalyzer", "analyze --sql 'SELECT @id AS id' --param id=INT64 --output json", []string{`"name":"id"`, `"code":"INT64"`}},
		{"spanalyzer", "analyze --ddl testdata/order-proto-schema.sql --proto-descriptors-file testdata/protos/order_descriptors.pb --sql 'SELECT OrderInfo.order_number FROM Orders' --output json", []string{`"name":"order_number"`, `"code":"STRING"`}},
		{"spanalyzer-schema", "schema inspect --ddl " + writes + "schema.sql --table Events --column Id --column Note --column Extra", []string{`"name":"ByActive"`, `"stored":["Note"]`, `"missing":["Extra"]`}},
		{"spanalyzer-codegen", "vet --config " + config + " --output json", []string{"{}"}},
		{"spanalyzer-codegen", "codegen explain --config " + config + " --output json", []string{`"status":"ok"`, `"package":"querydemo"`}},
		{"spanalyzer-codegen", "codegen generate --config " + config + " --out -", []string{"package querydemo"}},
		{"spanalyzer-plan", "plan inspect --input " + plan, []string{`"scan_target":"RecordsByTag"`, `"scan_target":"Records"`, `"seek_columns":["Tag"]`}},
		{"spanalyzer-profile", "profile inspect --input " + baseline, []string{`"rows_scanned":"2"`, `"target":"LogsByNote"`, `"seek_count":null`, `"deleted_rows":"0"`}},
		{"spanalyzer-profile", "profile compare --baseline " + baseline + " --candidate " + other, []string{`"result_rows":2`, `"ordered_equal":true`, `"column_names_equal":false`, `"fixture_comparison":"unattested"`}},
		{"spanalyzer-mutations", mutation, []string{`"effective":{"lower":3,"upper":6}`}},
		{"spanalyzer-mutations", mutation + " --mutation-facts-file " + writes + "old-row.json", []string{`"effective":{"lower":3,"upper":3}`}},
	} {
		t.Run(tt.skill, func(t *testing.T) {
			doc, err := os.ReadFile(filepath.Join(root, "skills", tt.skill, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			text := strings.ReplaceAll(string(doc), "\\\n", " ")
			if !strings.HasPrefix(text, "---\nname: "+tt.skill+"\ndescription: ") || !strings.Contains(strings.Join(strings.Fields(text), " "), cli+tt.command+" ") {
				t.Fatalf("missing skill metadata or example: %s", tt.command)
			}
			// The only single-quoted arguments in these test constants are SQL.
			var args []string
			for i, part := range strings.Split(tt.command, "'") {
				if i%2 != 0 {
					args = append(args, part)
				} else {
					args = append(args, strings.Fields(part)...)
				}
			}
			for i, arg := range args {
				if strings.HasPrefix(arg, "testdata/") || strings.HasPrefix(arg, "cmd/") {
					args[i] = filepath.Join(root, arg)
				}
			}
			work := t.TempDir()
			t.Chdir(work)
			code, out, diag := invoke("", args...)
			if code != 0 || diag != "" {
				t.Fatalf("exit %d: %s", code, diag)
			}
			files, err := os.ReadDir(work)
			if err != nil || len(files) != 0 {
				t.Fatalf("expected no generated files, got %v, %v", files, err)
			}
			if !strings.HasPrefix(tt.command, "codegen generate ") {
				var compact bytes.Buffer
				if err := json.Compact(&compact, []byte(out)); err != nil {
					t.Fatal(err)
				}
				out = compact.String()
			}
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q for %s", want, tt.command)
				}
			}
		})
	}
}

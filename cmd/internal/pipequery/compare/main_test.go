package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	in := `{"id":"skip","sql":"SELECT 'private'"}` + "\n" +
		`{"id":"hint","sql":"/*` + strings.Repeat(" ", 1<<20) + `*/ @{OPTIMIZER_VERSION=7} \nFROM T |> SELECT *"}` + "\n" +
		`{"id":"rejected","sql":"FROM T |> WHERE 'private' ="}`
	var out bytes.Buffer
	if err := run(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	const want = `{"id":"skip","current":false,"zetajones":false,"skipped":true}
{"id":"hint","current":true,"zetajones":true,"hints":"match"}
{"id":"rejected","current":false,"zetajones":false,"zetajones_rejection":"parse_error"}
`
	if out.String() != want {
		t.Errorf("unexpected output: %.500s", out.String())
	}
}

func TestInvalidInput(t *testing.T) {
	for _, invalid := range []string{
		"", `{}`, `{"sql":"private"}`, `{"id":"x","sql":null}`,
		`{"id":"x","sql":1}`, `{"id":"x","sql":"private"}{}`,
		`{"id":"x","sql":"private` + "\xff" + `"}`,
	} {
		in := `{"id":"first","sql":"SELECT 1"}` + "\n" + invalid + "\n"
		var out bytes.Buffer
		err := run(strings.NewReader(in), &out)
		if err == nil || !strings.Contains(err.Error(), "line 2") || strings.Contains(err.Error(), "private") {
			t.Errorf("input %q: unexpected error %v", invalid, err)
		}
		if strings.Count(out.String(), "\n") != 1 {
			t.Errorf("unexpected output: %q", out.String())
		}
	}
}

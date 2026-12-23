package analyze

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/apstndb/spanalyzer/schema"
	"github.com/cloudspannerecosystem/memefish/token"
)

type inspectionQueries struct {
	suggest            bool
	sql, file, mode    string
	params, positional repeatedStringFlag
	statements         []sqlFileStatement
}

func (q *inspectionQueries) addFlags(fs *flag.FlagSet) {
	once := func(name, help string, dest *string) {
		fs.Func(name, help, func(value string) error {
			if *dest != "" {
				return fmt.Errorf("specify --%s only once", name)
			}
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("expected a non-empty value for --%s", name)
			}
			*dest = value
			return nil
		})
	}
	fs.BoolVar(&q.suggest, "suggest-indexes", false, "derive new regular index key orders and STORING candidates from --sql or --sql-file")
	once("sql", "one GoogleSQL query to suggest STORING columns for --table", &q.sql)
	once("sql-file", "file of semicolon-separated GoogleSQL queries for --table, or - for stdin", &q.file)
	once("force-index-mode", "ignore (default) or respect FORCE_INDEX when evaluating STORING candidates", &q.mode)
	fs.Var(&q.params, "param", "named query parameter type as name=TYPE; repeatable")
	fs.Var(&q.positional, "positional-param", "positional query parameter TYPE; repeatable")
}

func (q inspectionQueries) enabled() bool { return q.sql != "" || q.file != "" }

func (q inspectionQueries) validate(table, ddl string) error {
	switch {
	case q.sql != "" && q.file != "":
		return fmt.Errorf("--sql and --sql-file are mutually exclusive")
	case q.enabled() && table == "":
		return fmt.Errorf("--sql and --sql-file require --table")
	case q.file == "-" && ddl == "-":
		return fmt.Errorf("--ddl and --sql-file cannot both read stdin")
	case q.suggest && !q.enabled():
		return fmt.Errorf("--suggest-indexes requires --sql or --sql-file")
	case !q.enabled() && (q.mode != "" || len(q.params)+len(q.positional) > 0):
		return fmt.Errorf("--param, --positional-param and --force-index-mode require --sql or --sql-file")
	case q.mode != "" && q.mode != "ignore" && q.mode != "respect":
		return fmt.Errorf("--force-index-mode must be ignore or respect")
	}
	return nil
}

func (q *inspectionQueries) readStatements(stdin io.Reader) error {
	src, err := readInspectionFile(q.file, stdin)
	if err != nil {
		return err
	}
	q.statements, err = splitSQLStatements(&token.File{FilePath: q.file, Buffer: string(src)})
	if err != nil {
		return err
	}
	if len(q.statements) == 0 {
		return fmt.Errorf("%s: no SQL statements", q.file)
	}
	return nil
}

type schemaWorkload struct {
	Source         string                `json:"source"`
	ForceIndexMode string                `json:"force_index_mode"`
	Complete       bool                  `json:"complete"`
	Queries        []schemaWorkloadQuery `json:"queries"`
}

type schemaWorkloadQuery struct {
	Ordinal   int                 `json:"ordinal"`
	StartByte int                 `json:"start_byte"`
	EndByte   int                 `json:"end_byte"`
	Line      int                 `json:"line"`
	Column    int                 `json:"column"`
	Indexes   map[string][]string `json:"indexes"`
	Error     string              `json:"error,omitempty"`
}

func (q inspectionQueries) inspect(s schema.Snapshot, table schema.Table, indexes []schema.Index, row *tableInfo) (*schemaWorkload, error) {
	if q.mode == "" {
		q.mode = "ignore"
	}
	inspector, err := newQueryInspector(s, table, indexes, q)
	if err != nil {
		return nil, err
	}
	report := row.Indexes
	if q.suggest {
		inspector.design = &indexDesignReport{Queries: []queryDesign{}, Candidates: []indexCandidate{}}
		row.IndexDesign = inspector.design
		defer inspector.design.finish(s, table)
	}
	if q.sql != "" {
		candidates, err := inspector.analyze(q.sql, 1)
		if err != nil {
			return nil, err
		}
		for i := range report {
			report[i].StoringCandidates = candidates[report[i].Name]
		}
		return nil, nil
	}

	work := &schemaWorkload{
		Source: q.file, ForceIndexMode: q.mode, Complete: true,
		Queries: make([]schemaWorkloadQuery, 0, len(q.statements)),
	}
	for _, stmt := range q.statements {
		candidates, err := inspector.analyze(stmt.SQL, stmt.Ordinal)
		result := schemaWorkloadQuery{
			Ordinal: stmt.Ordinal, StartByte: stmt.StartByte, EndByte: stmt.EndByte,
			Line: stmt.Line, Column: stmt.Column, Indexes: candidates,
		}
		if err != nil {
			result.Error = err.Error()
			work.Complete = false
		}
		work.Queries = append(work.Queries, result)
	}
	for i := range report {
		report[i].summarize(work.Queries, table.Columns)
	}
	return work, nil
}

// Keep an examined index with no missing columns distinct from one that no
// successful query considered. Each query lists a missing column at most once.
func (idx *indexInfo) summarize(queries []schemaWorkloadQuery, columns []schema.Column) {
	for _, query := range queries {
		missing, ok := query.Indexes[idx.Name]
		if !ok {
			continue
		}
		if idx.StoringCandidateQueries == nil {
			idx.StoringCandidateQueries = make(map[string][]int)
		}
		for _, name := range missing {
			idx.StoringCandidateQueries[name] = append(idx.StoringCandidateQueries[name], query.Ordinal)
		}
	}
	if idx.StoringCandidateQueries == nil {
		return
	}
	// Preserve table declaration order, independent of query order.
	idx.StoringCandidates = []string{}
	for _, col := range columns {
		if _, ok := idx.StoringCandidateQueries[col.Name]; ok {
			idx.StoringCandidates = append(idx.StoringCandidates, col.Name)
		}
	}
}

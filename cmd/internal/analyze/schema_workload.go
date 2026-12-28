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
	ddlOnly            bool
	suggest, skip      bool
	config, catalog    string
	declarations       *inspectionConfig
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
	fs.BoolVar(&q.suggest, "suggest-indexes", false, "derive new regular index key orders and STORING candidates from queries or workloads")
	once("sql", "one GoogleSQL query to suggest STORING columns for --table", &q.sql)
	once("sql-file", "file of semicolon-separated GoogleSQL queries (all tables unless --table is set), or - for stdin", &q.file)
	once("config", "v1alpha query generation configuration for --catalog", &q.config)
	once("catalog", "Spanner catalog to inspect from --config", &q.catalog)
	fs.BoolVar(&q.skip, "skip-unrelated", false, "count valid reads that do not scan --table separately in workloads")
	once("force-index-mode", "ignore (default) or respect FORCE_INDEX when evaluating STORING candidates", &q.mode)
	fs.Var(&q.params, "param", "named query parameter type as name=TYPE; repeatable")
	fs.Var(&q.positional, "positional-param", "positional query parameter TYPE; repeatable")
}

func (q inspectionQueries) enabled() bool { return q.sql != "" || q.file != "" || q.config != "" }

func (q inspectionQueries) validate(table, ddl string, descriptors int) error {
	switch {
	case (q.config == "") != (q.catalog == ""):
		return fmt.Errorf("--config and --catalog must be specified together")
	case q.config != "" && (ddl != "" || q.file != "" || q.sql != "" || len(q.params)+len(q.positional)+descriptors != 0):
		return fmt.Errorf("--config supplies its own DDL, descriptors, queries and parameter types")
	case q.skip && (table == "" || (q.file == "" && q.config == "")):
		return fmt.Errorf("--skip-unrelated requires --table and a workload")
	case q.sql != "" && q.file != "":
		return fmt.Errorf("--sql and --sql-file are mutually exclusive")
	case q.sql != "" && table == "":
		return fmt.Errorf("--sql requires --table")
	case q.file == "-" && ddl == "-":
		return fmt.Errorf("--ddl and --sql-file cannot both read stdin")
	case q.suggest && !q.enabled():
		return fmt.Errorf("--suggest-indexes requires --sql or --sql-file or a --config workload")
	case !q.enabled() && (q.mode != "" || len(q.params)+len(q.positional) > 0):
		return fmt.Errorf("--param, --positional-param and --force-index-mode require --sql or --sql-file or a --config workload")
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
	Catalog        string                `json:"catalog,omitempty"`
	ForceIndexMode string                `json:"force_index_mode"`
	Complete       bool                  `json:"complete"`
	Counts         map[string]int        `json:"counts,omitempty"`
	Queries        []schemaWorkloadQuery `json:"queries"`
}

type statementLocation struct {
	StartByte int `json:"start_byte"`
	EndByte   int `json:"end_byte"`
	Line      int `json:"line"`
	Column    int `json:"column"`
}

type schemaWorkloadQuery struct {
	Ordinal int `json:"ordinal"`
	*statementLocation
	Name          string              `json:"name,omitempty"`
	QueryNumber   int                 `json:"query_number,omitempty"`
	WriteNumber   int                 `json:"write_number,omitempty"`
	TargetID      string              `json:"target_id,omitempty"`
	VariantLabel  string              `json:"variant_label,omitempty"`
	Status        string              `json:"status,omitempty"`
	Reason        string              `json:"reason,omitempty"`
	ScannedTables []string            `json:"scanned_tables,omitempty"`
	Indexes       map[string][]string `json:"indexes"`
	Error         string              `json:"error,omitempty"`
}

func (w *schemaWorkload) record(row schemaWorkloadQuery, err error) {
	row.Ordinal = len(w.Queries) + 1
	switch {
	case err != nil:
		row.Error = err.Error()
		row.Status = "failed"
		w.Complete = false
	case row.Reason != "":
		row.Status = "excluded"
		row.Indexes = map[string][]string{}
	case len(row.ScannedTables) == 0:
		row.Status = "unrelated"
		row.Reason = "no_matching_scan"
	default:
		row.Status = "included"
	}
	if w.Counts != nil {
		w.Counts[row.Status]++
	} else {
		// Preserve the original single-table file format.
		row.Status = ""
		row.ScannedTables = nil
	}
	w.Queries = append(w.Queries, row)
}

func (q inspectionQueries) inspect(s schema.Snapshot, only string, indexes map[string][]schema.Index, rows []tableInfo) (*schemaWorkload, error) {
	if q.mode == "" {
		q.mode = "ignore"
	}
	a, err := newWorkloadInspector(s, only, indexes, q)
	if err != nil {
		return nil, err
	}
	var work *schemaWorkload
	if q.sql != "" {
		candidates, _, err := a.analyze(q.sql, 1)
		if err != nil {
			return nil, err
		}
		for i, idx := range rows[0].Indexes {
			rows[0].Indexes[i].StoringCandidates = candidates[idx.Name]
		}
	} else {
		work = &schemaWorkload{Source: q.file, Catalog: q.catalog, ForceIndexMode: q.mode, Complete: true}
		if only == "" || q.config != "" || q.skip {
			work.Counts = map[string]int{"included": 0, "unrelated": 0, "excluded": 0, "failed": 0}
		}
		if q.declarations != nil {
			work.Source = q.config
			if err := q.declarations.inspect(s, a, work); err != nil {
				return nil, err
			}
		} else {
			for _, stmt := range q.statements {
				indexes, names, err := a.analyze(stmt.SQL, stmt.Ordinal)
				work.record(schemaWorkloadQuery{statementLocation: &statementLocation{stmt.StartByte, stmt.EndByte, stmt.Line, stmt.Column}, Indexes: indexes, ScannedTables: names}, err)
			}
		}
	}
	for i := range rows {
		row := &rows[i]
		owner := a.tables[row.Name]
		if work != nil {
			for j := range row.Indexes {
				row.Indexes[j].summarize(work.Queries, owner.table.Columns)
			}
		}
		if owner.design != nil {
			owner.design.finish(s, owner.table)
			row.IndexDesign = owner.design
		}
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

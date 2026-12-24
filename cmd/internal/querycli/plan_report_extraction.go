package querycli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/apstndb/spanalyzer/internal/querygen"
)

// The extractor attests to locations and fidelity. Target identity and the submitted SQL or template digest
// are checked locally. Gaps are independent of plan collection and contract outcomes.
type extractionManifest struct {
	Snapshot   *extractionSnapshot `json:"snapshot,omitempty"`
	Version    string              `json:"version"`
	Origins    []sqlOrigin         `json:"origins,omitempty"`
	Unanalysed []sourceGap         `json:"unanalysed,omitempty"`
}

type extractionEvidence struct {
	BranchRelation string `json:"branch_relation,omitempty"`
	extractionManifest
	Attestation    string `json:"attestation"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

type sourceLocation struct {
	Source string       `json:"source"`
	Lines  *sourceLines `json:"lines,omitempty"`
}

type sourceLines struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type sqlOrigin struct {
	Symbol      string `json:"symbol,omitempty"`
	Commit      string `json:"commit,omitempty"`
	Permalink   string `json:"permalink,omitempty"`
	OriginalSQL string `json:"original_sql,omitempty"`
	sourceLocation
	TargetID       string `json:"target_id"`
	SQLSHA256      string `json:"sql_sha256,omitempty"`
	TemplateSHA256 string `json:"template_sha256,omitempty"`
	Fidelity       string `json:"fidelity"`
	Reason         string `json:"reason,omitempty"`
}

type sourceGap struct {
	Permalink string `json:"permalink,omitempty"`
	sourceLocation
	Reason string `json:"reason"`
}

func (l sourceLocation) validate() error {
	if strings.TrimSpace(l.Source) != l.Source || l.Source == "" || l.Source == "." || !fs.ValidPath(l.Source) || strings.ContainsAny(l.Source, "\\:") || strings.IndexFunc(l.Source, unicode.IsControl) >= 0 {
		return fmt.Errorf("source must be a relative logical path")
	}
	if l.Lines != nil && (l.Lines.Start < 1 || l.Lines.End < l.Lines.Start) {
		return fmt.Errorf("invalid inclusive line range in %q", l.Source)
	}
	return nil
}

const extractionCommitPattern = "^([0-9a-f]{40}|[0-9a-f]{64})$"

var extractionCommit = regexp.MustCompile(extractionCommitPattern)

func (o sqlOrigin) validate(snapshot *extractionSnapshot) error {
	if err := o.sourceLocation.validate(); err != nil {
		return err
	}
	if strings.TrimSpace(o.Symbol) != o.Symbol || strings.IndexFunc(o.Symbol, unicode.IsControl) >= 0 {
		return fmt.Errorf("invalid symbol for %q", o.TargetID)
	}
	if o.Commit != "" && !extractionCommit.MatchString(o.Commit) {
		return fmt.Errorf("expected a full commit ID for %q", o.TargetID)
	}
	// Manual links must be query-free. With a snapshot, pinLocations
	// requires an exact match against the generated URL, including the
	// fixed plain=1 query for line-specific Markdown links.
	if snapshot == nil && o.Permalink != "" {
		u, err := url.Parse(o.Permalink)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.RawPath != "" || strings.ContainsAny(o.Permalink, " \\") {
			return fmt.Errorf("invalid HTTPS permalink for %q", o.TargetID)
		}
		// Treat the URL as opaque provenance. Never dereference it.
		parts := strings.Split(u.Path, "/")
		if slices.Contains(parts, "..") || slices.Contains(parts, ".") || !slices.ContainsFunc(parts, func(part string) bool {
			return extractionCommit.MatchString(part) && (o.Commit == "" || part == o.Commit)
		}) {
			return fmt.Errorf("permalink must include the matching full commit ID for %q", o.TargetID)
		}
	}
	return nil
}

// encoding/json accepts duplicate members and case-insensitive struct fields.
// Check every object before accepting a caller's attestation.
func checkExtractionKeys(dec *json.Decoder, wantObject bool) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if wantObject && tok != json.Delim('{') {
		return fmt.Errorf("extraction snapshot must be an object")
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return nil
	}
	var seen map[string]bool
	if tok == json.Delim('{') {
		seen = map[string]bool{}
	}
	for dec.More() {
		snapshot := false
		if seen != nil {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || strings.ToLower(name) != name || strings.IndexFunc(name, func(r rune) bool { return r > unicode.MaxASCII }) >= 0 || seen[name] {
				return fmt.Errorf("duplicate or noncanonical extraction field %q", key)
			}
			seen[name] = true
			switch name {
			case "snapshot":
				snapshot = true
			case "symbol", "commit", "permalink", "original_sql", "github_repository", "provider", "repository_url", "as_of", "branch", "branch_head":
				val, err := dec.Token()
				if err != nil {
					return err
				}
				if str, ok := val.(string); !ok || strings.TrimSpace(str) == "" {
					return fmt.Errorf("expected nonempty extraction field %q", name)
				}
				continue
			}
		}
		if err := checkExtractionKeys(dec, snapshot); err != nil {
			return err
		}
	}
	// Check presence as well as decoded values. A JSON null or empty string
	// otherwise looks like an omitted optional digest in sqlOrigin.
	if seen["sql_sha256"] && seen["template_sha256"] {
		return fmt.Errorf("extraction origin cannot have both sql_sha256 and template_sha256")
	}
	_, err = dec.Token()
	return err
}

func readExtractionManifest(baseDir, file string, config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan) (*extractionEvidence, error) {
	if file == "" {
		return nil, nil
	}
	m, err := loadExtraction(resolveOutputPath(baseDir, file))
	if err != nil {
		return nil, err
	}
	if err = m.checkPlanTargets(config, plan, nil); err != nil {
		return nil, err
	}
	return m, nil
}

// A nil selection includes the entire PLAN. PROFILE attests only to selected targets.
func (m *extractionEvidence) checkPlanTargets(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, selected map[string]bool) error {
	queries := queryCodegenQueriesByName(config.Queries)
	digests := map[string]string{}
	families := map[string]bool{}
	for _, q := range querygen.ExpandPlanReportQueries(plan.Queries) {
		target, _ := initialReportQuery(q, planReportConfigQuery(queries, q))
		if selected != nil && !selected[target.TargetID] {
			continue
		}
		families[planReportTargetID(q.Name, q.ReportScope)] = true
		if strings.TrimSpace(target.SQL) != "" {
			digests[target.TargetID] = target.SQLSHA256
		}
	}
	templates := map[string]string{}
	for _, q := range plan.Queries {
		configQuery := planReportConfigQuery(queries, q)
		if families[planReportTargetID(q.Name, q.ReportScope)] && len(q.Variants) > 0 && q.PlanningError == "" && strings.TrimSpace(configQuery.SQL) != "" &&
			planReportFederatedQueryIsZero(configQuery.Federated) {
			templates[planReportTargetID(q.Name, q.ReportScope)] = configQuery.SQL
		}
	}
	return m.checkDigests(digests, templates)
}

func (m *extractionEvidence) checkDigests(digests, templates map[string]string) error {
	for _, o := range m.Origins {
		if o.TemplateSHA256 != "" {
			sql, ok := templates[o.TargetID]
			if !ok || planReportDigest(sql) != o.TemplateSHA256 || (o.OriginalSQL != "" && sql != o.OriginalSQL) {
				return fmt.Errorf("extraction target or template digest does not match: %q", o.TargetID)
			}
		} else if digests[o.TargetID] != o.SQLSHA256 || (o.Fidelity == "verbatim" && o.OriginalSQL != "" && planReportDigest(o.OriginalSQL) != o.SQLSHA256) {
			return fmt.Errorf("extraction target or SQL digest does not match: %q", o.TargetID)
		}
	}
	return nil
}

func loadExtraction(file string) (*extractionEvidence, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var m extractionManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("extraction manifest: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("extraction manifest: expected one JSON document")
	}
	if err := checkExtractionKeys(json.NewDecoder(bytes.NewReader(data)), false); err != nil {
		return nil, err
	}
	if m.Version != "v1alpha1" || len(m.Origins)+len(m.Unanalysed) == 0 {
		return nil, fmt.Errorf("extraction manifest requires version v1alpha1 and at least one origin or unanalysed location")
	}
	seen := map[string]bool{}
	for _, o := range m.Origins {
		if err := o.validate(m.Snapshot); err != nil {
			return nil, err
		}
		isTemplate := o.TemplateSHA256 != ""
		if isTemplate == (o.SQLSHA256 != "") {
			return nil, fmt.Errorf("extraction target %q requires exactly one of sql_sha256 and template_sha256", o.TargetID)
		}
		if seen[o.TargetID] {
			return nil, fmt.Errorf("duplicate extraction target %q", o.TargetID)
		}
		seen[o.TargetID] = true
		if o.Reason != "" && strings.TrimSpace(o.Reason) == "" {
			return nil, fmt.Errorf("empty extraction reason for %q", o.TargetID)
		}
		switch o.Fidelity {
		case "verbatim", "enumerated":
		case "substituted":
			if strings.TrimSpace(o.Reason) == "" {
				return nil, fmt.Errorf("substituted target %q requires a reason", o.TargetID)
			}
		default:
			return nil, fmt.Errorf("invalid extraction fidelity %q", o.Fidelity)
		}
	}
	for _, gap := range m.Unanalysed {
		if err := gap.validate(); err != nil {
			return nil, err
		}
		if strings.TrimSpace(gap.Reason) == "" {
			return nil, fmt.Errorf("unanalysed source %q requires a reason", gap.Source)
		}
	}
	e := &extractionEvidence{extractionManifest: m, Attestation: "caller", ManifestSHA256: planReportDigest(string(data))}
	if err := e.pinLocations(); err != nil {
		return nil, err
	}
	return e, nil
}

func (l sourceLocation) String() string {
	if l.Lines == nil {
		return fmt.Sprintf("%q (whole source)", l.Source)
	}
	return fmt.Sprintf("%q lines %d–%d", l.Source, l.Lines.Start, l.Lines.End)
}

// Use a delimiter longer than any run in the caller's text. Inline
// labels and SQL blocks must not introduce Markdown from source files.
func extractionTicks(s string, minimum int) string {
	run := 0
	for _, c := range s {
		if c == '`' {
			run++
			minimum = max(minimum, run+1)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", minimum)
}

func extractionCode(s string) string {
	s = strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(s)
	ticks := extractionTicks(s, 1)
	// CommonMark removes one surrounding space when both ends have a
	// space and at least one character is not a space.
	padded := strings.HasPrefix(s, " ") && strings.HasSuffix(s, " ") && strings.Trim(s, " ") != ""
	if padded || strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		s = " " + s + " "
	}
	return ticks + s + ticks
}

func (o sqlOrigin) markdownSource() string {
	label := extractionCode(o.String())
	if o.Symbol != "" {
		label += " · " + extractionCode(o.Symbol)
	}
	return label + markdownPermalink(o.Permalink)
}

func markdownPermalink(link string) string {
	if link != "" {
		// Validation pins HTTPS to a commit but a URL fragment can
		// still contain Markdown delimiters.
		dest := strings.NewReplacer("<", "%3C", ">", "%3E", "&", "&amp;").Replace(link)
		return " · [source](<" + dest + ">)"
	}
	return ""
}

func (m extractionEvidence) markdown(b *strings.Builder) {
	b.WriteString("## Caller-declared SQL extraction\n\n")
	fmt.Fprintf(b, "Manifest SHA-256: `%s`\n\n", m.ManifestSHA256)
	if s := m.Snapshot; s != nil {
		fmt.Fprintf(b, "Snapshot: %s at %s as of %s\n\n", extractionCode(cmp.Or(s.RepositoryURL, s.Repository)), extractionCode(s.Commit), extractionCode(s.AsOf))
		if s.Branch != "" {
			fmt.Fprintf(b, "Observed branch: %s at %s (commit comparison: %s)\n\n", extractionCode(s.Branch), extractionCode(s.BranchHead), m.BranchRelation)
		}
	}
	for _, o := range m.Origins {
		scope := ""
		if o.TemplateSHA256 != "" {
			scope = " (SQL template)"
		}
		fmt.Fprintf(b, "- %s%s (%s) · %s\n", extractionCode(o.TargetID), scope, o.Fidelity, o.markdownSource())
		if o.Commit != "" {
			fmt.Fprintf(b, "  - Commit: %s\n", extractionCode(o.Commit))
		}
		if o.Reason != "" {
			fmt.Fprintf(b, "  - Reason: %s\n", extractionCode(o.Reason))
		}
		if o.OriginalSQL != "" {
			sql := strings.ReplaceAll(strings.ReplaceAll(o.OriginalSQL, "\r\n", "\n"), "\r", "\n")
			ticks := extractionTicks(sql, 3)
			fmt.Fprintf(b, "  - Original SQL\n\n    %ssql\n    %s\n    %s\n", ticks, strings.ReplaceAll(sql, "\n", "\n    "), ticks)
		}
	}
	for _, g := range m.Unanalysed {
		fmt.Fprintf(b, "- Unanalysed: %s (%s)\n", extractionCode(g.String())+markdownPermalink(g.Permalink), extractionCode(g.Reason))
	}
	b.WriteByte('\n')
}

// Keep caller SQL out of lightweight artifacts without modifying the full report.
func (m *extractionEvidence) summary() *extractionEvidence {
	if m == nil {
		return nil
	}
	out := *m
	out.Origins = slices.Clone(m.Origins)
	for i := range out.Origins {
		out.Origins[i].OriginalSQL = ""
	}
	return &out
}

func extractionSchema(summary bool) map[string]interface{} {
	pos := map[string]interface{}{"type": "integer", "minimum": 1}
	lines := objectSchema([]interface{}{"start", "end"}, map[string]interface{}{"start": pos, "end": pos})
	origin := objectSchema([]interface{}{"target_id", "fidelity", "source"}, map[string]interface{}{
		"symbol":          stringSchema("Caller-declared symbol."),
		"commit":          patternStringSchema(extractionCommitPattern, "Full source commit ID."),
		"permalink":       stringSchema("Caller-supplied or generated HTTPS link pinned to a source commit."),
		"original_sql":    stringSchema("Caller-supplied SQL before expansion or substitution."),
		"target_id":       targetIDSchema("Expanded target or registered template."),
		"template_sha256": patternStringSchema("^[0-9a-f]{64}$", "Digest of the configured SQL template before variant expansion."),
		"sql_sha256":      patternStringSchema("^[0-9a-f]{64}$", "Digest of the report SQL."),
		"fidelity":        enumSchema([]interface{}{"verbatim", "enumerated", "substituted"}, "Caller-declared fidelity."), "source": stringSchema("Logical source path."), "lines": lines, "reason": stringSchema("Extraction note.")})
	origin["oneOf"] = []map[string]any{{"required": []string{"sql_sha256"}}, {"required": []string{"template_sha256"}}}
	origin["if"] = map[string]any{"properties": map[string]any{"fidelity": map[string]any{"const": "substituted"}}}
	origin["then"] = map[string]any{"required": []string{"reason"}}
	if summary {
		delete(origin["properties"].(map[string]interface{}), "original_sql")
	}
	gap := objectSchema([]interface{}{"source", "reason"}, map[string]interface{}{"source": stringSchema("Logical source path."), "lines": lines, "reason": stringSchema("Reason for missing coverage.")})
	gap["properties"].(map[string]any)["permalink"] = stringSchema("Source link for a declared repository snapshot.")
	// Independent extraction sites can report identical whole-source gaps.
	gaps := map[string]any{"type": "array", "minItems": 1, "items": gap}
	schema := objectSchema([]interface{}{"version", "attestation", "manifest_sha256"}, map[string]interface{}{"attestation": map[string]interface{}{"const": "caller"}, "manifest_sha256": patternStringSchema("^[0-9a-f]{64}$", "Digest of the supplied manifest bytes."), "version": map[string]interface{}{"const": "v1alpha1"}, "origins": arraySchema(origin), "unanalysed": gaps})
	props := schema["properties"].(map[string]any)
	props["snapshot"] = snapshotSchema()
	props["branch_relation"] = enumSchema([]interface{}{"matches", "different"}, "Comparison with the supplied branch head only.")
	schema["dependentRequired"] = map[string]any{"branch_relation": []string{"snapshot"}}
	schema["anyOf"] = []map[string]any{{"required": []string{"origins"}}, {"required": []string{"unanalysed"}}}
	return schema
}

package querycli

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/cmd/internal/pipequery"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"google.golang.org/protobuf/types/known/structpb"
)

// Optimizer version sources recorded in a seeded report.
const (
	profileOptimizerSourceFlag        = "flag"
	profileOptimizerSourceEnvironment = "environment"
	profileOptimizerSourceNone        = "none"
	// profileOptimizerSourceFixtureAnalyze selects, on each fixture database
	// the command creates for PROFILE captures, the package its own ANALYZE
	// generated.
	profileOptimizerSourceFixtureAnalyze = "fixture_analyze"
)

// profileStatisticsPackageEnv is the client-level statistics package
// variable; like profileOptimizerEnv it is resolved once and sent on every
// request.
const profileStatisticsPackageEnv = "SPANNER_OPTIMIZER_STATISTICS_PACKAGE"

// profileStatisticsPackagePerDatabase is the requested package of a run whose
// fixture databases each select their own ANALYZE-generated package.
const profileStatisticsPackagePerDatabase = "per_database"

// profileOptimizerEnv is the variable the Spanner Go client reads into its
// client-level query options. Request-level options take precedence over it,
// but the low-level write path never reads it, so seeded captures resolve it
// once and send the result on every request.
const profileOptimizerEnv = "SPANNER_OPTIMIZER_VERSION"

var profileOptimizerVersionPattern = regexp.MustCompile(`^[0-9A-Za-z._:+/-]+$`)

// profileOptimizerRequest is the optimizer version a seeded capture sends.
// An empty Version sends none, so the runtime default applies.
type profileOptimizerRequest struct {
	Version string
	Source  string
	// StatisticsPackage is the explicit package sent with every request; it
	// is empty when none is sent or when each fixture database selects its
	// own (StatisticsPackageSource fixture_analyze).
	StatisticsPackage       string
	StatisticsPackageSource string
}

// resolveProfileOptimizer chooses the version from --optimizer-version, then
// SPANNER_OPTIMIZER_VERSION, and otherwise sends none.
func resolveProfileOptimizer(flagValue string, getenv func(string) string) (profileOptimizerRequest, error) {
	request := profileOptimizerRequest{Source: profileOptimizerSourceNone}
	if value := strings.TrimSpace(flagValue); value != "" {
		request = profileOptimizerRequest{Version: value, Source: profileOptimizerSourceFlag}
	} else if value := strings.TrimSpace(getenv(profileOptimizerEnv)); value != "" {
		request = profileOptimizerRequest{Version: value, Source: profileOptimizerSourceEnvironment}
	}
	if request.Version != "" && !profileOptimizerVersionPattern.MatchString(request.Version) {
		name := "--optimizer-version"
		if request.Source == profileOptimizerSourceEnvironment {
			name = profileOptimizerEnv
		}
		return request, fmt.Errorf("%s %q is not a valid optimizer version", name, request.Version)
	}
	return request, nil
}

// resolveStatisticsPackage chooses the package from
// --optimizer-statistics-package, then SPANNER_OPTIMIZER_STATISTICS_PACKAGE,
// and otherwise sends none.
func (r *profileOptimizerRequest) resolveStatisticsPackage(flagValue string, getenv func(string) string) error {
	r.StatisticsPackage, r.StatisticsPackageSource = "", profileOptimizerSourceNone
	name := "--optimizer-statistics-package"
	if value := strings.TrimSpace(flagValue); value != "" {
		r.StatisticsPackage, r.StatisticsPackageSource = value, profileOptimizerSourceFlag
	} else if value := strings.TrimSpace(getenv(profileStatisticsPackageEnv)); value != "" {
		r.StatisticsPackage, r.StatisticsPackageSource, name = value, profileOptimizerSourceEnvironment, profileStatisticsPackageEnv
	}
	if r.StatisticsPackage != "" && !profileOptimizerVersionPattern.MatchString(r.StatisticsPackage) {
		return fmt.Errorf("%s %q is not a valid optimizer statistics package", name, r.StatisticsPackage)
	}
	// Reject report labels and version aliases before starting a runtime.
	// The server validates names and resolves the package alias latest.
	switch strings.ToLower(r.StatisticsPackage) {
	case "not_pinned", "not_recorded", profileStatisticsPackagePerDatabase, "mixed", "latest_version", "default_version":
		return fmt.Errorf("%s %q is not an optimizer statistics package (use a package name or latest)", name, r.StatisticsPackage)
	}
	return nil
}

// withFixtureAnalyze switches the request to the package each fixture
// database generates. An explicit package names a package of some other
// database, so it conflicts with the fixture's analyze.
func (r profileOptimizerRequest) withFixtureAnalyze(analyze bool) (profileOptimizerRequest, error) {
	if !analyze {
		return r, nil
	}
	if r.StatisticsPackage != "" {
		name := "--optimizer-statistics-package"
		if r.StatisticsPackageSource == profileOptimizerSourceEnvironment {
			name = profileStatisticsPackageEnv
		}
		return r, fmt.Errorf("%s conflicts with fixture analyze, which selects each fixture database's own ANALYZE package", name)
	}
	r.StatisticsPackageSource = profileOptimizerSourceFixtureAnalyze
	return r, nil
}

// pinned reports whether the request names a fixed version, which every
// capture must then report as its effective version.
func (r profileOptimizerRequest) pinned() bool {
	return r.Version != "" && plancontract.OptimizerVersionPinned(r.Version)
}

// queryOptions returns the request-level options, or nil when neither a
// version nor a package is sent.
func (r profileOptimizerRequest) queryOptions() *spannerpb.ExecuteSqlRequest_QueryOptions {
	return r.queryOptionsFor(r.StatisticsPackage)
}

// queryOptionsFor returns the options of a database whose captures select
// statisticsPackage.
func (r profileOptimizerRequest) queryOptionsFor(statisticsPackage string) *spannerpb.ExecuteSqlRequest_QueryOptions {
	if r.Version == "" && statisticsPackage == "" {
		return nil
	}
	return &spannerpb.ExecuteSqlRequest_QueryOptions{OptimizerVersion: r.Version, OptimizerStatisticsPackage: statisticsPackage}
}

// checkHints rejects a statement hint in the executed SQL, execution_sql when
// present, that would override a pinned request. Under fixture analyze any
// statement-level package hint would replace the database's own package.
// Without a pin, a hint is the case's own choice and its effect is observed
// like any other.
func (r profileOptimizerRequest) checkHints(pairs []preparedProfilePair) error {
	packagePinned := r.StatisticsPackage != "" && plancontract.OptimizerStatisticsPackagePinned(r.StatisticsPackage)
	analyze := r.StatisticsPackageSource == profileOptimizerSourceFixtureAnalyze
	if !r.pinned() && !packagePinned && !analyze {
		return nil
	}
	for i, pair := range pairs {
		for _, sql := range []string{
			profileExecutedSQL(pair.Baseline, pair.BaselineExecution),
			profileExecutedSQL(pair.Candidate, pair.CandidateExecution),
		} {
			if r.pinned() {
				hinted, ok, err := profileStatementHint(sql, "OPTIMIZER_VERSION")
				if err != nil {
					return fmt.Errorf("PROFILE workload pair %d: %w", i+1, err)
				}
				if ok && !strings.EqualFold(hinted, r.Version) {
					return fmt.Errorf("PROFILE workload pair %d: statement hint OPTIMIZER_VERSION=%s conflicts with the requested optimizer version %s",
						i+1, hinted, r.Version)
				}
			}
			if !packagePinned && !analyze {
				continue
			}
			hinted, ok, err := profileStatementHint(sql, "OPTIMIZER_STATISTICS_PACKAGE")
			switch {
			case err != nil:
				return fmt.Errorf("PROFILE workload pair %d: %w", i+1, err)
			case ok && analyze:
				return fmt.Errorf("PROFILE workload pair %d: statement hint OPTIMIZER_STATISTICS_PACKAGE=%s conflicts with fixture analyze", i+1, hinted)
			// Spanner resolves package names case-insensitively, as in
			// observePackage.
			case ok && !strings.EqualFold(hinted, r.StatisticsPackage):
				return fmt.Errorf("PROFILE workload pair %d: statement hint OPTIMIZER_STATISTICS_PACKAGE=%s conflicts with the requested optimizer statistics package %s",
					i+1, hinted, r.StatisticsPackage)
			}
		}
	}
	return nil
}

// profileStatementHint returns the value of the statement-level hint key.
// Table, join and expression hints do not select the optimizer. A value that
// is not a literal or name is its source text when the statement was parsed
// with rewritten INTERVAL operands, since that AST must not be printed.
func profileStatementHint(sql, key string) (string, bool, error) {
	stmt, rewritten, err := sqlinspect.ParseWithIntervalOperands("", sql, memefish.ParseStatement)
	var hint *ast.Hint
	if err != nil {
		var ok bool
		if hint, ok = pipequery.Parse(sql); !ok {
			return "", false, errors.New("cannot parse capture SQL to check its statement hint")
		}
	} else {
		switch s := stmt.(type) {
		case *ast.QueryStatement:
			hint = s.Hint
		case *ast.Update:
			hint = s.Hint
		case *ast.Delete:
			hint = s.Hint
		case *ast.Insert:
			hint = s.Hint
		}
	}
	if hint == nil {
		return "", false, nil
	}
	for _, record := range hint.Records {
		if record.Key == nil || len(record.Key.Idents) != 1 || !strings.EqualFold(record.Key.Idents[0].Name, key) {
			continue
		}
		switch v := record.Value.(type) {
		case *ast.IntLiteral:
			return v.Value, true, nil
		case *ast.StringLiteral:
			return v.Value, true, nil
		case *ast.Ident:
			return v.Name, true, nil
		default:
			if rewritten {
				return sql[record.Value.Pos():record.Value.End()], true, nil
			}
			return record.Value.SQL(), true, nil
		}
	}
	return "", false, nil
}

// profileOptimizerReceipt records the optimizer version a seeded report
// requested and the one its PROFILE statistics reported.
type profileOptimizerReceipt struct {
	Requested profileOptimizerRequested `json:"requested"`
	Effective profileOptimizerEffective `json:"effective"`
	// CommitProbes is set when --measure-commit-stats committed probes. A
	// commit returns no optimizer version, so the version sent is recorded
	// and its effect is not observed.
	CommitProbes *profileOptimizerCommitProbes `json:"commit_probes,omitempty"`
}

type profileOptimizerRequested struct {
	// Version is the version sent with every capture and probe, or
	// not_pinned when none was sent.
	Version string `json:"version"`
	// Source is "flag" (--optimizer-version), "environment"
	// (SPANNER_OPTIMIZER_VERSION) or "none".
	Source string `json:"source"`
	// StatisticsPackage is the package sent with every capture, per_database
	// when each fixture database selected its own ANALYZE package, or
	// not_pinned when none was sent.
	StatisticsPackage string `json:"statistics_package"`
	// StatisticsPackageSource is "flag", "environment", "fixture_analyze" or
	// "none".
	StatisticsPackageSource string `json:"statistics_package_source"`
}

type profileOptimizerEffective struct {
	// Version is the optimizer_version every PROFILE capture reported,
	// "mixed" when captures reported different versions without a pinned
	// request, or not_recorded when no capture reported one.
	Version string `json:"version"`
	// StatisticsPackage is the observed name, per_database for confirmed
	// fixture ANALYZE pins across schemas, mixed for unpinned variation,
	// or not_recorded for incomplete evidence. Captures retain their names.
	StatisticsPackage string `json:"statistics_package"`
	Basis             string `json:"basis"`
}

type profileOptimizerCommitProbes struct {
	VersionSent string `json:"version_sent"`
	// StatisticsPackageSent is the explicitly requested package, or
	// not_pinned: probe databases never run the fixture's ANALYZE.
	StatisticsPackageSent string `json:"statistics_package_sent"`
	Effective             string `json:"effective"`
}

// profileOptimizerObserver collects the effective versions of a run's
// captures and enforces a pinned request.
type profileOptimizerObserver struct {
	request  profileOptimizerRequest
	observed map[string]bool
	missing  bool
	// packages maps each reported name, case-folded, to its first spelling.
	packages        map[string]string
	missingPackages bool
}

func newProfileOptimizerObserver(request profileOptimizerRequest) *profileOptimizerObserver {
	return &profileOptimizerObserver{request: request, observed: map[string]bool{}, packages: map[string]string{}}
}

// observe records one capture's optimizer_version. A capture without it
// leaves the effective version unrecorded; a pinned request fails on any
// other reported version.
func (o *profileOptimizerObserver) observe(p *loadedProfile) error {
	if o == nil {
		return nil
	}
	return o.observeOn(p, "")
}

// observeOn observes a capture from a database whose captures requested
// statisticsPackage, or the request's package when it is empty. A capture
// must report exactly the package it requested.
func (o *profileOptimizerObserver) observeOn(p *loadedProfile, statisticsPackage string) error {
	if o == nil {
		return nil
	}
	if o.request.StatisticsPackageSource == profileOptimizerSourceFixtureAnalyze && !profileAnalyzePackagePattern.MatchString(statisticsPackage) {
		return errors.New("fixture ANALYZE requires the database's generated statistics package for each PROFILE capture")
	}
	if statisticsPackage == "" {
		statisticsPackage = o.request.StatisticsPackage
	}
	// Partial rewrite reports include captures with a failed pin. Record
	// both effective fields even if the first one differs from the request.
	pkgErr := o.observePackage(p, statisticsPackage)
	value := profilecheck.Metric(p.Result.GetStats().GetQueryStats().GetFields()["optimizer_version"])
	if value == nil {
		o.missing = true
		return pkgErr
	}
	version := profileOptimizerScalar(value)
	o.observed[version] = true
	if o.request.pinned() && !strings.EqualFold(version, o.request.Version) {
		return errors.Join(pkgErr, fmt.Errorf("PROFILE reported optimizer version %s, but %s was requested", version, o.request.Version))
	}
	return pkgErr
}

func profileOptimizerScalar(value *structpb.Value) string {
	if _, ok := value.GetKind().(*structpb.Value_NumberValue); ok {
		return strconv.FormatFloat(value.GetNumberValue(), 'f', -1, 64)
	}
	return strings.TrimSpace(value.GetStringValue())
}

// observePackage records one capture's optimizer_statistics_package. Spanner
// reports an empty name when no package was requested. Only a fixed name is
// enforced: an alias such as latest reports the package it resolved to.
func (o *profileOptimizerObserver) observePackage(p *loadedProfile, requested string) error {
	if !plancontract.OptimizerStatisticsPackagePinned(requested) {
		requested = ""
	}
	value := profilecheck.Metric(p.Result.GetStats().GetQueryStats().GetFields()["optimizer_statistics_package"])
	if value == nil {
		o.missingPackages = true
		if requested != "" {
			return fmt.Errorf("PROFILE reported no optimizer statistics package, but %s was requested", requested)
		}
		return nil
	}
	name := profileOptimizerScalar(value)
	if _, seen := o.packages[strings.ToLower(name)]; !seen {
		o.packages[strings.ToLower(name)] = name
	}
	if requested != "" && !strings.EqualFold(name, requested) {
		return fmt.Errorf("PROFILE reported optimizer statistics package %s, but %s was requested", name, requested)
	}
	return nil
}

func (o *profileOptimizerObserver) receipt(commitProbes bool) *profileOptimizerReceipt {
	receipt := &profileOptimizerReceipt{
		Requested: profileOptimizerRequested{
			Version: planReportOptimizerValueOrNotPinned(o.request.Version), Source: o.request.Source,
			StatisticsPackage: planReportOptimizerValueOrNotPinned(o.request.StatisticsPackage), StatisticsPackageSource: o.request.StatisticsPackageSource,
		},
		Effective: profileOptimizerEffective{Version: "not_recorded", StatisticsPackage: "not_recorded", Basis: "profile_query_stats"},
	}
	if receipt.Requested.StatisticsPackageSource == "" {
		receipt.Requested.StatisticsPackageSource = profileOptimizerSourceNone
	}
	if o.request.StatisticsPackageSource == profileOptimizerSourceFixtureAnalyze {
		receipt.Requested.StatisticsPackage = profileStatisticsPackagePerDatabase
	}
	if !o.missingPackages && len(o.packages) == 1 {
		for _, name := range o.packages {
			receipt.Effective.StatisticsPackage = name
		}
	} else if !o.missingPackages && len(o.packages) > 1 {
		receipt.Effective.StatisticsPackage = "mixed"
	}
	switch {
	case o.missing || len(o.observed) == 0:
		// Some capture did not report a version, so no single value is
		// attested for the whole run.
	case len(o.observed) == 1:
		for version := range o.observed {
			receipt.Effective.Version = version
		}
	default:
		receipt.Effective.Version = "mixed"
	}
	if commitProbes {
		receipt.CommitProbes = &profileOptimizerCommitProbes{VersionSent: receipt.Requested.Version,
			StatisticsPackageSent: planReportOptimizerValueOrNotPinned(o.request.StatisticsPackage), Effective: "not_recorded"}
	}
	return receipt
}

// schemaReceipt is called only after both sides have succeeded. observeOn
// checks every warmup and measured capture against the package for that side,
// including a replayed baseline. Names can coincide across independent DBs.
func (o *profileOptimizerObserver) schemaReceipt(commitProbes bool) *profileOptimizerReceipt {
	r := o.receipt(commitProbes)
	if o.request.StatisticsPackageSource == profileOptimizerSourceFixtureAnalyze && len(o.packages) != 0 && !o.missingPackages {
		r.Effective.StatisticsPackage = profileStatisticsPackagePerDatabase
	}
	return r
}

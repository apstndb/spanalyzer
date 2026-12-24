package querycli

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/api/iterator"
)

// profileAnalyzeTimeout bounds each ANALYZE or ALTER STATISTICS operation;
// ANALYZE on a cold Omni database can take minutes.
const profileAnalyzeTimeout = 10 * time.Minute

// profileAnalyzePackagePattern is the name Spanner gives a package generated
// by ANALYZE. Automatic auto_* packages can appear concurrently and are never
// selected.
var profileAnalyzePackagePattern = regexp.MustCompile(`^analyze_[0-9A-Za-z_]+$`)

// analyzeProfileFixture runs a fixture's ANALYZE on a database the command
// created, identifies the one new analyze_* package and freezes it with
// ALTER STATISTICS ... SET OPTIONS (allow_gc=false), without which Spanner
// rejects a request that selects it.
func analyzeProfileFixture(ctx context.Context, clients *spanemuboost.Clients) (string, error) {
	ddl := func(statement string) error { return applyProfileDDL(ctx, clients, statement) }
	list := func() ([]string, error) { return listProfileAnalyzePackages(ctx, clients.Client) }
	return analyzeProfileDatabase(list, ddl)
}

func applyProfileDDL(ctx context.Context, clients *spanemuboost.Clients, statement string) error {
	ctx, cancel := context.WithTimeout(ctx, profileAnalyzeTimeout)
	defer cancel()
	op, err := clients.DatabaseClient.UpdateDatabaseDdl(ctx, &databasepb.UpdateDatabaseDdlRequest{
		Database: clients.DatabasePath(), Statements: []string{statement},
	})
	if err != nil {
		return err
	}
	return op.Wait(ctx)
}

// analyzeProfileDatabase is analyzeProfileFixture without the clients.
func analyzeProfileDatabase(list func() ([]string, error), ddl func(string) error) (string, error) {
	before, err := list()
	if err != nil {
		return "", fmt.Errorf("list statistics packages before ANALYZE: %w", err)
	}
	if err := ddl("ANALYZE"); err != nil {
		return "", fmt.Errorf("fixture ANALYZE: %w", err)
	}
	after, err := list()
	if err != nil {
		return "", fmt.Errorf("list statistics packages after ANALYZE: %w", err)
	}
	var created []string
	for _, name := range after {
		if strings.HasPrefix(name, "analyze_") && !slices.Contains(before, name) {
			created = append(created, name)
		}
	}
	if len(created) != 1 {
		return "", fmt.Errorf("fixture ANALYZE created %d analyze_* statistics packages %v; expected exactly one", len(created), created)
	}
	name := created[0]
	// The name is spliced into DDL, so it must be a plain identifier.
	if !profileAnalyzePackagePattern.MatchString(name) {
		return "", fmt.Errorf("fixture ANALYZE created statistics package %q with an unexpected name", name)
	}
	if err := ddl("ALTER STATISTICS " + name + " SET OPTIONS (allow_gc=false)"); err != nil {
		return "", fmt.Errorf("freeze statistics package %s: %w", name, err)
	}
	return name, nil
}

// listProfileAnalyzePackages reads the package names. It is called only under
// fixture analyze.
func listProfileAnalyzePackages(ctx context.Context, client *spanner.Client) ([]string, error) {
	iter := client.Single().Query(ctx, spanner.Statement{SQL: "SELECT PACKAGE_NAME FROM INFORMATION_SCHEMA.SPANNER_STATISTICS"})
	defer iter.Stop()
	var names []string
	for {
		row, err := iter.Next()
		if errors.Is(err, iterator.Done) {
			return names, nil
		}
		if err != nil {
			return nil, err
		}
		var name string
		if err := row.Column(0, &name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
}

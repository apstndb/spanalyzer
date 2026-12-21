//go:build integration && omni

package querycli

import (
	"os"
	"path/filepath"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestIntegrationAttachedDatabaseCleanupOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	seed := spanemuboost.SetupClients(t, runtime, spanemuboost.EnableDatabaseAutoConfigOnly(), spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown())

	// Exercise the attached path even when this test started its own container.
	path := filepath.Join(t.TempDir(), "endpoint.json")
	endpoint := spanemuboost.Endpoint{Backend: spanemuboost.BackendOmni, URI: seed.URI(), ProjectID: seed.ProjectID, InstanceID: seed.InstanceID}
	if err := spanemuboost.SaveEndpoint(path, endpoint); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPANEMUBOOST_ENDPOINT_FILE", path)
	t.Setenv("SPANEMUBOOST_OMNI_URI", "")
	for _, tc := range []struct {
		name, sql string
		want      codes.Code
	}{
		{"success", "SELECT 1", codes.OK},
		{"query error", "SELECT * FROM MissingTable", codes.InvalidArgument},
	} {
		var created string
		t.Run(tc.name, func(t *testing.T) {
			// Inherit the same policy as the ordinary random-database tests.
			clients := spanemuboost.SetupClients(t, querygenOmniRuntime(t), spanemuboost.WithRandomDatabaseID())
			created = clients.DatabasePath()
			if created == seed.DatabasePath() {
				t.Fatal("temporary database reused the endpoint seed")
			}
			rows := clients.Client.Single().Query(t.Context(), spanner.Statement{SQL: tc.sql})
			defer rows.Stop()
			if _, err := rows.Next(); status.Code(err) != tc.want {
				t.Fatalf("query error = %v, want %s", err, tc.want)
			}
		})
		// A -run filter can skip this child while selecting a later case.
		if created == "" || created == seed.DatabasePath() {
			continue
		}
		if _, err := seed.DatabaseClient.GetDatabase(t.Context(), &databasepb.GetDatabaseRequest{Name: created}); status.Code(err) != codes.NotFound {
			t.Fatalf("%s: temporary database after cleanup: %v, want NotFound", tc.name, err)
		}
		if _, err := seed.DatabaseClient.GetDatabase(t.Context(), &databasepb.GetDatabaseRequest{Name: seed.DatabasePath()}); err != nil {
			t.Fatalf("%s: endpoint seed was affected: %v", tc.name, err)
		}
	}
}

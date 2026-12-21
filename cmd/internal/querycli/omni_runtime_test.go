//go:build integration && omni

package querycli

import (
	"os"
	"strings"
	"testing"

	"github.com/apstndb/spanemuboost"
)

const querygenOmniImageEnv = "SPANALYZER_OMNI_IMAGE"

func querygenOmniAttached() bool {
	return spanemuboost.EndpointConfiguredForBackend(spanemuboost.BackendOmni)
}

// querygenOmniIntegrationRequireRuntime skips the Docker health check when
// Omni integration tests attach to a long-lived spanemuboost serve endpoint.
func querygenOmniIntegrationRequireRuntime(tb testing.TB) {
	tb.Helper()
	if querygenOmniAttached() {
		return
	}
	querygenIntegrationRequireContainerRuntime(tb)
}

// querygenOmniRuntime returns a Spanner Omni runtime handle. SPANALYZER_OMNI_IMAGE
// pins the image used for a cold start. When
// SPANEMUBOOST_ENDPOINT_FILE or SPANEMUBOOST_OMNI_URI is set, it attaches to the
// long-lived runtime started by `spanemuboost serve` instead of booting a new
// testcontainers instance.
func querygenOmniRuntime(tb testing.TB) *spanemuboost.LazyRuntime {
	tb.Helper()
	var options []spanemuboost.Option
	image := strings.TrimSpace(os.Getenv(querygenOmniImageEnv))
	if image == "" {
		var err error
		image, err = querygenPinnedRuntimeImage("omni")
		if err != nil {
			tb.Fatalf("resolve pinned Spanner Omni image: %v", err)
		}
	}
	options = append(options, spanemuboost.WithContainerImage(image))
	if querygenOmniAttached() {
		// SetupClients inherits forced teardown. Always use WithRandomDatabaseID
		// with this helper so a fixed, shared database cannot be dropped.
		// Plan reports override the policy per call via DropCreatedDatabases.
		options = append(options, spanemuboost.ForceSchemaTeardown())
	}
	runtime, err := spanemuboost.NewLazyRuntimeFromEnvOrStart(spanemuboost.BackendOmni, options...)
	if err != nil {
		tb.Fatalf("NewLazyRuntimeFromEnvOrStart: %v", err)
	}
	tb.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			tb.Errorf("failed to close Spanner Omni runtime: %v", err)
		}
	})
	return runtime
}

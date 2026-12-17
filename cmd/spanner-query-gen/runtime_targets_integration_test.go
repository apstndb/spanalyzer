//go:build integration

package main

import (
	"os"

	"github.com/apstndb/spanalyzer/cmd/spanner-query-gen/internal/runtimepins"
)

func querygenPinnedRuntimeImage(kind string) (string, error) {
	root, err := runtimepins.FindRepositoryRoot(".")
	if err != nil {
		return "", err
	}
	if kind == "emulator" {
		return runtimepins.ImageForHostVersion(root, kind, os.Getenv("SPANALYZER_TEST_EMULATOR_TAG"))
	}
	return runtimepins.ImageForHost(root, kind)
}

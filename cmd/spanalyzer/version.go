package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime/debug"
)

const rootModule = "github.com/apstndb/spanalyzer"

type versionReport struct {
	Version       string `json:"version"`
	Module        string `json:"module"`
	ModuleVersion string `json:"module_version,omitempty"`
	RootVersion   string `json:"root_module_version,omitempty"`
	RootReplaced  bool   `json:"root_replaced,omitempty"`
	VCS           struct {
		Revision string `json:"revision,omitempty"`
		Modified *bool  `json:"modified"`
	} `json:"vcs"`
}

// Report the binary's Go build stamp verbatim. Offline installs can lack
// VCS settings. Neither a missing setting nor a module pin implies a clean
// checkout, and a local replacement path can contain private information.
func buildVersion(info *debug.BuildInfo) versionReport {
	v := versionReport{Version: "spanalyzer.version/v0alpha1", Module: rootModule + "/cmd"}
	if info == nil {
		return v
	}
	v.ModuleVersion = info.Main.Version
	if info.Main.Path != "" {
		v.Module = info.Main.Path
	}
	for _, dep := range info.Deps {
		if dep == nil || dep.Path != rootModule {
			continue
		}
		if dep.Replace != nil {
			dep = dep.Replace
			v.RootReplaced = true
		}
		v.RootVersion = dep.Version
		break
	}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			v.VCS.Revision = setting.Value
		case "vcs.modified":
			if setting.Value == "true" || setting.Value == "false" {
				modified := setting.Value == "true"
				v.VCS.Modified = &modified
			}
		}
	}
	return v
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	info, _ := debug.ReadBuildInfo()
	if err := json.NewEncoder(stdout).Encode(buildVersion(info)); err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

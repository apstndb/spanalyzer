package main

import (
	"encoding/json"
	"runtime/debug"
	"strings"
	"testing"
)

func TestVersionReport(t *testing.T) {
	if v := buildVersion(nil); v.VCS.Modified != nil || v.ModuleVersion != "" || v.RootVersion != "" {
		t.Fatal(v)
	}
	dep := &debug.Module{Path: rootModule, Version: "v0.2.2"}
	info := &debug.BuildInfo{
		Main:     debug.Module{Path: rootModule + "/cmd", Version: "v0.1.0"},
		Deps:     []*debug.Module{{Path: "unrelated", Version: "v3"}, dep},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc"}, {Key: "vcs.modified", Value: "false"}, {Key: "-ldflags", Value: "private"}},
	}
	got := buildVersion(info)
	if got.ModuleVersion != "v0.1.0" || got.RootVersion != "v0.2.2" || got.VCS.Revision != "abc" || got.VCS.Modified == nil || *got.VCS.Modified || got.RootReplaced {
		t.Fatal(got)
	}
	dep.Replace = &debug.Module{Path: "/private/checkout"}
	info.Settings[1].Value = "true"
	got = buildVersion(info)
	body, err := json.Marshal(got)
	if err != nil || !got.RootReplaced || got.RootVersion != "" || got.VCS.Modified == nil || !*got.VCS.Modified || strings.Contains(string(body), "private") {
		t.Fatalf("replacement %s %v", body, err)
	}
	info.Settings[1].Value = "unknown"
	dep.Replace = &debug.Module{Path: "replacement", Version: "v0.2.4"}
	got = buildVersion(info)
	if got.VCS.Modified != nil || !got.RootReplaced || got.RootVersion != "v0.2.4" {
		t.Fatal(got)
	}
}

func TestVersionCommand(t *testing.T) {
	t.Chdir(t.TempDir())
	var previous string
	for _, word := range []string{"version", "--version"} {
		code, out, diag := invoke("", word)
		var got versionReport
		if code != 0 || diag != "" || json.Unmarshal([]byte(out), &got) != nil || got.Version != "spanalyzer.version/v0alpha1" || got.Module != rootModule+"/cmd" || !strings.Contains(out, `"modified":`) {
			t.Fatalf("%s %d %s %s", word, code, out, diag)
		}
		if previous != "" && previous != out {
			t.Fatal("version forms disagree")
		}
		previous = out
		for _, extra := range []string{"unknown", "--unexpected"} {
			if code, out, err := invoke("", word, extra); code != 2 || out != "" || err == "" {
				t.Fatalf("version arguments %d %s %s", code, out, err)
			}
		}
	}
}

package main

import (
	"runtime/debug"
	"testing"
)

func TestTheVersionComesFromTheLinkerOrElseTheBuild(t *testing.T) {
	built := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	tests := []struct {
		name   string
		linked string
		info   *debug.BuildInfo
		want   string
	}{
		{"set by the linker", "v9.0.0", built("v0.14.0"), "v9.0.0"},
		{"installed at a tag", "", built("v0.14.0"), "v0.14.0"},
		{"built from a checkout", "", built("v0.14.1-0.20261201100702-aade457aac32+dirty"), "v0.14.1-0.20261201100702-aade457aac32+dirty"},
		{"no version known", "", built("(devel)"), "dev"},
		{"an empty version", "", built(""), "dev"},
		{"no build information", "", nil, "dev"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := versionOf(tt.linked, tt.info); got != tt.want {
				t.Errorf("versionOf = %q, want %q", got, tt.want)
			}
		})
	}
}

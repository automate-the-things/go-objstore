package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// The tests below cover -lag report (ruling 732): a lag behind a newer
// upstream version never fails a change; a touched fork replace or
// pseudo-version with no reason comment still does, and so does a
// vulnerable required version.

func TestLagReportNeverFailsOnUpstreamNews(t *testing.T) {
	file := filepath.Join("testdata", "fail", "go.mod")
	gomod := failGoMod(t)
	behind := file + ":14: behind: example.com/behind v1.2.0, latest v1.3.0: reported, not failed; the scheduled deps-bump PR carries it (ruling 732)"
	cases := []struct {
		name     string
		args     []string
		base     *fakeBase
		code     int
		failed   []string
		reported []string
	}{
		{
			name:     "no base: only the undocumented pseudo-version fails",
			args:     []string{"-lag", "report", "testdata/fail"},
			code:     exitUndocumented,
			failed:   []string{"example.com/pseudo v0.0.0-20250101000000-abcdefabcdef is behind latest", "FAILED: 1 module(s) behind latest"},
			reported: []string{behind, "behind: github.com/jeremyhahn/go-lib v0.3.0-alpha"},
		},
		{
			name:     "every line as at the base",
			args:     []string{"-lag", "report", "-base", "abc123", "testdata/fail"},
			base:     &fakeBase{data: gomod, found: true},
			code:     exitOK,
			reported: []string{"untouched by this change: example.com/pseudo", "untouched by this change: example.com/behind"},
		},
		{
			name:     "the change adds a tagged require behind latest",
			args:     []string{"-lag", "report", "-base", "abc123", "testdata/fail"},
			base:     &fakeBase{data: strings.Replace(gomod, "\texample.com/behind v1.2.0\n", "", 1), found: true},
			code:     exitOK,
			reported: []string{behind, "untouched by this change: example.com/pseudo"},
		},
		{
			name:     "the change bumps a pseudo-version, still behind",
			args:     []string{"-lag", "report", "-base", "abc123", "testdata/fail"},
			base:     &fakeBase{data: strings.Replace(gomod, "v0.0.0-20250101000000-abcdefabcdef", "v0.0.0-20240101000000-abcdefabcdef", 1), found: true},
			code:     exitUndocumented,
			failed:   []string{"example.com/pseudo v0.0.0-20250101000000-abcdefabcdef is behind latest", "FAILED: 1 module(s)"},
			reported: []string{"untouched by this change: example.com/behind"},
		},
		{
			name:     "the change adds the module",
			args:     []string{"-lag", "report", "-base", "abc123", "testdata/fail"},
			base:     &fakeBase{found: false},
			code:     exitUndocumented,
			failed:   []string{"FAILED: 1 module(s)"},
			reported: []string{behind},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tools := toolset{}
			if tc.base != nil {
				tools.base = tc.base
			}
			code, stdout, stderr := runTools(t, tools, tc.args...)
			assert.Equal(t, tc.code, code, stderr)
			for _, want := range tc.failed {
				assert.Contains(t, stderr, want)
			}
			for _, want := range tc.reported {
				assert.Contains(t, stdout, want)
			}
			assert.NotContains(t, stderr, "example.com/behind v1.2.0 is behind", "a tagged lag never fails under -lag report")
			assert.Contains(t, stdout, "held: example.com/documented v1.2.0", "a documented hold is still listed")
		})
	}
}

func TestLagFailIsTheDefault(t *testing.T) {
	code, _, stderr := runTools(t, toolset{}, "-lag", "fail", "testdata/fail")
	assert.Equal(t, exitUndocumented, code)
	assert.Contains(t, stderr, "FAILED: 3 module(s) behind latest")
}

func TestLagReportStillFailsAVulnerableVersion(t *testing.T) {
	hits := map[string][]advisory{"example.com/behind@v1.2.0": {{ID: "GO-2026-0001"}}}
	code, _, stderr := runTools(t, toolset{base: &fakeBase{data: failGoMod(t), found: true}, vuln: fakeVuln{hits: hits}}, "-lag", "report", "-base", "abc123", "-vuln", "testdata/fail")
	assert.Equal(t, exitVulnerable, code, stderr)
	assert.Contains(t, stderr, "vulnerable: example.com/behind v1.2.0")
}

func TestLagUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"unknown mode":     {"-lag", "warn", "testdata/fail"},
		"report with bump": {"-lag", "report", "-bump", "testdata/fail"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runTools(t, toolset{}, args...)
			assert.Equal(t, exitLookup, code)
			assert.Contains(t, stderr, ErrUsage.Error())
		})
	}
}

func TestIsPseudoVersion(t *testing.T) {
	for version, want := range map[string]bool{
		"v0.0.0-20250101000000-abcdefabcdef":                true,
		"v1.2.4-0.20250101000000-abcdefabcdef":              true,
		"v1.2.3-alpha.0.20250101000000-abcdefabcdef":        true,
		"v2.0.1-0.20250101000000-abcdefabcdef+incompatible": true,
		"v1.2.0":                   false,
		"v0.3.0-alpha":             false,
		"v1.0.0-rc.1":              false,
		"v0.0.0-2025-abcdefabcdef": false,
	} {
		assert.Equal(t, want, isPseudoVersion(version), version)
	}
}

// A touched pseudo-version with no reason comment fails under -lag report
// even when nothing newer exists or the newer release is under 7 days old
// (Codex review of #50); untouched or documented, it passes.
func TestLagReportFailsATouchedPseudoVersionAlways(t *testing.T) {
	pseudo := "v0.0.0-20260101000000-123456123456"
	dep := dependency{File: "go.mod", Line: 7, Kind: kindRequire, Module: "example.com/p", Path: "example.com/p", Version: pseudo}
	documented := dep
	documented.Reason = "pinned to the fix commit until v1.4 tags"
	cases := []struct {
		name   string
		f      finding
		code   int
		failed string
	}{
		{"touched, nothing newer", finding{Dep: dep, Latest: pseudo}, exitUndocumented, "is a pseudo-version on a line this change touches"},
		{"touched, newer release under 7 days", finding{Dep: dep, Behind: true, Fresh: true, Latest: "v1.4.0"}, exitUndocumented, "is a pseudo-version on a line this change touches"},
		{"touched, behind an old release", finding{Dep: dep, Behind: true, Latest: "v1.4.0"}, exitUndocumented, "is behind latest v1.4.0"},
		{"untouched, nothing newer", finding{Dep: dep, Latest: pseudo, Untouched: true}, exitOK, ""},
		{"untouched, newer release under 7 days", finding{Dep: dep, Behind: true, Fresh: true, Latest: "v1.4.0", Untouched: true}, exitOK, ""},
		{"touched and documented, nothing newer", finding{Dep: documented, Latest: pseudo}, exitOK, ""},
		{"touched and documented, newer release under 7 days", finding{Dep: documented, Behind: true, Fresh: true, Latest: "v1.4.0"}, exitOK, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := []finding{tc.f}
			reportLags(findings)
			var stdout, stderr bytes.Buffer
			code := report(findings, nil, &stdout, &stderr)
			assert.Equal(t, tc.code, code, stderr.String())
			if tc.failed == "" {
				assert.Empty(t, stderr.String())
				return
			}
			assert.Contains(t, stderr.String(), tc.failed)
			assert.Contains(t, stderr.String(), "deps-check: FAILED: 1 ")
		})
	}
}

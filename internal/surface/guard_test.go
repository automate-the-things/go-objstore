// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package surface

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/jeremyhahn/go-objstore/pkg/server/mcp"
)

// guardTree makes a tree with the version and one baseline. A nil baseline
// makes no file. The tree is also a git repository, whose main branch has the
// same content.
func guardTree(t *testing.T, version, file string, baseline []byte) string {
	t.Helper()
	return treeOnce(t, fmt.Sprintf("guard %q %q %q %t", version, file, baseline, baseline == nil), func(root string) {
		writeFile(t, filepath.Join(root, versionFile), version+"\n")
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(file)), 0o750); err != nil {
			t.Fatal(err)
		}
		if baseline != nil {
			writeFile(t, filepath.Join(root, file), string(baseline))
		}
		commitAll(t, root, true)
	})
}

func TestFreezeAt(t *testing.T) {
	for _, tc := range []struct {
		version string
		frozen  bool
		next    string
	}{
		{"0.9.0-alpha", false, "1.0.0-alpha"},
		{"0.9.1-alpha", false, "1.0.0-alpha"},
		{"1.0.0-alpha", false, "2.0.0-alpha"},
		{"1.0.0-alpha.2", false, "2.0.0-alpha"},
		{"2.0.0-alpha", false, "3.0.0-alpha"},
		{"0.9.0", true, "1.0.0-alpha"},
		{"1.0.0", true, "2.0.0-alpha"},
		{"1.0.0-beta", true, "2.0.0-alpha"},
		{"1.0.0-rc.1", true, "2.0.0-alpha"},
		{"1.0.0-alphabet", true, "2.0.0-alpha"},
		{"1.1.0-alpha", true, "2.0.0-alpha"},
		{"1.0.1-alpha", true, "2.0.0-alpha"},
	} {
		got, err := FreezeAt(tc.version)
		if err != nil || got.Frozen != tc.frozen || got.Next != tc.next {
			t.Errorf("FreezeAt(%q) = %+v, %v; want frozen %v, next %s", tc.version, got, err, tc.frozen, tc.next)
		}
	}
	for _, version := range []string{
		"", "alpha", "1.0", "v1.0.0-alpha", "01.0.0-alpha", "1.0.0-", "1.0.0-alpha\n", "99999999999999999999.0.0-alpha",
	} {
		if got, err := FreezeAt(version); err == nil {
			t.Errorf("FreezeAt(%q) = %+v, want an error", version, got)
		}
	}
}

// TestFrozenUpdateIsRefused proves that `make surface-update` records no
// incompatible change once the version is frozen, and that a refusal leaves
// the baseline as it was.
func TestFrozenUpdateIsRefused(t *testing.T) {
	t.Parallel()
	const run, stop = "m/p.Run func()", "m/p.Stop func()"
	lines := func(l ...string) []byte { return []byte(strings.Join(l, "\n") + "\n") }
	lineGuard := LineGuard("exported Go API", GoAPIFile, []string{run})

	const one = `file { name: "p.proto" package: "p" syntax: "proto3" message_type { name: "A" } }`
	const two = `file { name: "p.proto" package: "p" syntax: "proto3" message_type { name: "A" } message_type { name: "B" } }`
	contract, err := protoGuard(parseProtoSet(t, one))
	if err != nil {
		t.Fatal(err)
	}
	larger, err := protoGuard(parseProtoSet(t, two))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, version string
		guard         Guard
		committed     []byte
		// want is the text of the refusal. Empty means the update is recorded.
		want string
	}{
		{"alpha, incompatible", "0.9.0-alpha", lineGuard, lines(run, stop), ""},
		{"alpha, no baseline yet", "0.9.0-alpha", lineGuard, nil, ""},
		{"next major alpha, incompatible", "2.0.0-alpha", lineGuard, lines(run, stop), ""},
		{"frozen, removed", "1.0.0", lineGuard, lines(run, stop), stop},
		{"frozen, changed", "1.0.0", lineGuard, lines("m/p.Run func(int)"), "from version 2.0.0-alpha on"},
		{"frozen beta, removed", "1.0.0-beta", lineGuard, lines(run, stop), "version 1.0.0-beta is frozen"},
		{"alpha after a release, removed", "1.1.0-alpha", lineGuard, lines(run, stop), "version 1.1.0-alpha is frozen"},
		{"frozen, added", "1.0.0", LineGuard("exported Go API", GoAPIFile, []string{run, stop}), lines(run), ""},
		{"frozen, same", "1.0.0", lineGuard, lines(run), ""},
		{"frozen, no baseline yet", "1.0.0", lineGuard, nil, ""},
		{"frozen, baseline empty", "1.0.0", lineGuard, []byte{}, "cannot be compared"},
		{"frozen, baseline cut off", "1.0.0", lineGuard, []byte("m/p.Ru"), "cannot be compared"},
		{"frozen, baseline damaged", "1.0.0", lineGuard, lines(run, "", stop), "line 2"},
		{"no version", "", lineGuard, lines(run), versionFile},
		{"malformed version", "1.x-alpha", lineGuard, lines(run, stop), "not a semantic version"},
		{"frozen, message removed", "1.0.0", contract, larger.Current, "message p.B removed"},
		{"frozen, message added", "1.0.0", larger, contract.Current, ""},
		{"frozen, contract damaged", "1.0.0", contract, []byte("damaged"), "cannot be compared"},
		{"alpha, message removed", "0.9.0-alpha", contract, larger.Current, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := guardTree(t, tc.version, tc.guard.File, tc.committed)
			err := tc.guard.Run(root, true)
			wantFile := tc.guard.Current
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				wantErr(t, err, tc.want)
				wantFile = tc.committed
			}
			got, err := os.ReadFile(filepath.Join(root, tc.guard.File))
			if err != nil && (wantFile != nil || !os.IsNotExist(err)) {
				t.Fatal(err)
			}
			if !bytes.Equal(got, wantFile) {
				t.Errorf("the baseline is %q, want %q", got, wantFile)
			}
			if tc.want == "" {
				if err := tc.guard.Run(root, false); err != nil {
					t.Errorf("after the update: %v", err)
				}
			}
		})
	}
}

func TestGuardCheck(t *testing.T) {
	t.Parallel()
	const run, stop = "m/p.Run func()", "m/p.Stop func()"
	for _, tc := range []struct {
		name, version string
		old, current  []string
		want          []string
	}{
		{"same", "0.9.0-alpha", []string{run}, []string{run}, nil},
		{
			"incompatible", "0.9.0-alpha", []string{run, stop}, []string{run},
			[]string{"incompatible change", stop, "make surface-update", GoAPIFile},
		},
		{
			"additive", "0.9.0-alpha", []string{run}, []string{run, stop},
			[]string{"compatible addition", stop, "make surface-update", GoAPIFile},
		},
		{
			"frozen, incompatible", "1.0.0", []string{run, stop}, []string{run},
			[]string{"version 1.0.0 is frozen", stop, "undo it"},
		},
		{
			"frozen, additive", "1.0.0", []string{run}, []string{run, stop},
			[]string{"compatible addition", stop, "make surface-update"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := guardTree(t, tc.version, GoAPIFile, []byte(strings.Join(tc.old, "\n")+"\n"))
			err := LineGuard("exported Go API", GoAPIFile, tc.current).Run(root, false)
			if tc.want == nil && err != nil {
				t.Fatalf("got %v, want no error", err)
			}
			for _, text := range tc.want {
				wantErr(t, err, text)
			}
		})
	}
	guard := LineGuard("exported Go API", GoAPIFile, []string{run})
	wantErr(t, guard.Run(guardTree(t, "0.9.0-alpha", GoAPIFile, nil), false), GoAPIFile)
	wantErr(t, guard.Run(t.TempDir(), true), versionFile)
}

// TestFrozenBaselineRenamed takes a field out of the output of a command and
// gives its baseline another name in the same change, or none at all. The guard
// of the new name finds no baseline of its own on the main branch.
func TestFrozenBaselineRenamed(t *testing.T) {
	t.Parallel()
	const (
		old    = commandOutputDir + "/get-metadata.json"
		full   = `{"key": "a", "size": 1}`
		less   = `{"key": "a"}`
		gone   = "get-metadata.json: no such file"
		frozen = "1.0.0"
	)
	for _, tc := range []struct {
		name, version, file string
		// keep leaves the old baseline in the tree.
		keep bool
		want string
	}{
		{"same directory", frozen, commandOutputDir + "/metadata.json", false, gone},
		{"another directory of baselines", frozen, path.Dir(ListFile) + "/metadata.json", false, gone},
		{"another directory", frozen, "cmd/objstore/testdata/metadata.json", false, gone},
		{"new baseline beside the old one", frozen, commandOutputDir + "/metadata.json", true, ""},
		{"before the freeze", "1.0.0-alpha", commandOutputDir + "/metadata.json", false, ""},
	} {
		for mode, update := range map[string]bool{"check": false, "update": true} {
			t.Run(tc.name+", "+mode, func(t *testing.T) {
				t.Parallel()
				root := guardTree(t, tc.version, old, []byte(full))
				if !tc.keep {
					if err := os.Remove(filepath.Join(root, old)); err != nil {
						t.Fatal(err)
					}
				}
				file := filepath.Join(root, tc.file)
				if update {
					if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
						t.Fatal(err)
					}
				} else {
					writeFile(t, file, less)
				}
				guard, err := OutputGuard("output", tc.file, []byte(less))
				if err != nil {
					t.Fatal(err)
				}
				err = guard.Run(root, update)
				if tc.want == "" {
					if err != nil {
						t.Error(err)
					}
					return
				}
				wantErr(t, err, tc.want)
				wantErr(t, err, "from version 2.0.0-alpha on")
				if _, err := os.Lstat(file); update && !os.IsNotExist(err) {
					t.Errorf("the refused update wrote the baseline: %v", err)
				}
			})
		}
	}

	t.Run("removed without a new one", func(t *testing.T) {
		t.Parallel()
		root := guardTree(t, frozen, old, []byte(full))
		const line = "m/p.Run func()"
		writeFile(t, filepath.Join(root, GoAPIFile), line+"\n")
		commitAll(t, root, true)
		if err := os.Remove(filepath.Join(root, old)); err != nil {
			t.Fatal(err)
		}
		wantErr(t, LineGuard("exported Go API", GoAPIFile, []string{line}).Run(root, false), gone)
	})
}

// TestCompareRequired covers an argument that stops or starts being required.
func TestCompareRequired(t *testing.T) {
	tool, must, may := "t tool", "t.key required-argument string", "t.key argument string"
	if d := CompareLines([]string{tool, must}, []string{tool, may}); d.Incompatible() || !slices.Equal(d.Added, []string{may}) {
		t.Errorf("no longer required:\n%swant one compatible line", d)
	}
	if d := CompareLines([]string{tool, may}, []string{tool, must}); !d.Incompatible() {
		t.Errorf("now required:\n%swant an incompatible change", d)
	}
	if d := CompareLines([]string{tool, must}, []string{tool, "t.key argument integer"}); !d.Incompatible() {
		t.Errorf("another type:\n%swant an incompatible change", d)
	}
}

// TestMCPTools compares the tools of the MCP server with the committed list.
func TestMCPTools(t *testing.T) {
	g, err := MCPGuard()
	runGuard(t, g, err)
}

func TestMCPToolLines(t *testing.T) {
	str := map[string]any{"type": "string", "description": "any text"}
	tool := func(input map[string]any) []mcp.Tool { return []mcp.Tool{{Name: "t", InputSchema: input}} }
	got, err := MCPTools(append(tool(map[string]any{
		"type": "object", "required": []string{"key"},
		"properties": map[string]any{
			"key":  str,
			"mode": map[string]any{"type": "string", "enum": []string{"fast", "safe"}},
			"meta": map[string]any{
				"type": "object", "required": []string{"type"},
				"properties": map[string]any{"type": str},
			},
		},
	}), mcp.Tool{Name: "a", InputSchema: map[string]any{"type": "object"}}))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"a tool", "t tool", "t.key required-argument string", "t.meta argument object",
		"t.meta.type required-argument string", "t.mode argument string enum", "t.mode.fast value", "t.mode.safe value",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	property := func(p map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": map[string]any{"key": p}}
	}
	for _, tc := range []struct {
		name  string
		tools []mcp.Tool
		want  string
	}{
		{"unknown keyword", tool(property(map[string]any{"type": "string", "pattern": "x"})), "pattern"},
		{"no type", tool(property(map[string]any{})), "no type"},
		{"not an object", tool(str), "want object"},
		{"no schema", tool(nil), "want object"},
		{"required without a schema", tool(map[string]any{"type": "object", "required": []string{"key"}}), `"key" has no schema`},
		{"not JSON", tool(map[string]any{"type": func() {}}), "unsupported type"},
		{"same name twice", append(tool(property(str)), tool(property(str))...), "listed twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := MCPTools(tc.tools)
			wantErr(t, err, tc.want)
		})
	}
}

// TestCHeader compares the header of the C library with the committed list.
func TestCHeader(t *testing.T) {
	t.Parallel()
	g, err := CHeaderGuard(t.Context(), "../..")
	runGuard(t, g, err)
}

func TestCHeaderLines(t *testing.T) {
	const start = "/* Code generated */\n\n" + headerPreamble + "\n\n#line 3 \"main.go\"\n #include <stdlib.h>\n"
	const middle = "\n#line 1 \"cgo-generated-wrapper\"\n\n/* End of preamble from import \"C\" comments.  */\n\n" +
		headerPrologue + "\ntypedef long long GoInt64;\n" + headerExports + "\n\n#ifdef __cplusplus\nextern \"C\" {\n#endif\n\n"
	const functions = "// Get reads.\nextern int Get(int handle, char* key, char** keys);\n" +
		"extern char* Version(void);\nextern void Free(char*);\n"
	const end = "\n#ifdef __cplusplus\n}\n#endif\n"
	got, err := CHeader(start + middle + functions + end)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"<stdlib.h> include", "Free function void (char*)", "Get function int (int, char*, char**)",
		"Version function char* (void)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, tc := range []struct{ name, header, want string }{
		{"empty", "", "sections"},
		{"no exports section", start + headerPrologue, "sections"},
		{"no function", start + middle + end, "no function"},
		{"type in the preamble", start + "typedef int handle_t;\n" + middle + functions + end, "handle_t"},
		{"struct among the functions", start + middle + "struct Get_return {\n" + functions + end, "Get_return"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CHeader(tc.header)
			wantErr(t, err, tc.want)
		})
	}
	if _, err := CHeaderGuard(t.Context(), t.TempDir()); err == nil {
		t.Error("a tree without the library: no error")
	}
}

func TestCommandLines(t *testing.T) {
	run := func(*cobra.Command, []string) {}
	root := &cobra.Command{Use: "tool", Version: "1"}
	root.PersistentFlags().StringP("output", "o", "text", "")
	get := &cobra.Command{Use: "get <key> [file]", Aliases: []string{"read"}, Args: cobra.RangeArgs(1, 2), Run: run, Hidden: true}
	get.Flags().Bool("raw", false, "")
	get.Flags().String("range", "", "")
	if err := get.MarkFlagRequired("range"); err != nil {
		t.Fatal(err)
	}
	if err := get.Flags().MarkDeprecated("raw", "use --range"); err != nil {
		t.Fatal(err)
	}
	root.AddCommand(get, &cobra.Command{Use: "policy"})
	root.InitDefaultHelpFlag()

	first := Commands(root)
	var got []string
	for _, line := range first {
		// These two commands belong to cobra.
		if !strings.HasPrefix(line, "tool/help") && !strings.HasPrefix(line, "tool/completion") {
			got = append(got, line)
		}
	}
	want := []string{
		"tool command",
		`tool.--help flag bool = "false"`,
		`tool.--help without-value "true"`,
		`tool.--output persistent-flag string = "text"`,
		`tool.--version flag bool = "false"`,
		`tool.--version without-value "true"`,
		"tool.-h shorthand --help",
		"tool.-o shorthand --output",
		"tool.-v shorthand --version",
		"tool/get accepts 1 arguments",
		"tool/get accepts 2 arguments",
		"tool/get alias read",
		"tool/get command",
		"tool/get runs",
		`tool/get.--help flag bool = "false"`,
		`tool/get.--help without-value "true"`,
		`tool/get.--range required-flag string = ""`,
		`tool/get.--raw flag bool = "false"`,
		`tool/get.--raw without-value "true"`,
		"tool/get.-h shorthand --help",
		"tool/get.1 required-argument <key>",
		"tool/get.2 argument [file]",
		"tool/policy command",
		`tool/policy.--help flag bool = "false"`,
		`tool/policy.--help without-value "true"`,
		"tool/policy.-h shorthand --help",
	}
	if d := CompareLines(want, got); !d.Empty() {
		t.Error("the list differs from the wanted one:\n" + d.String())
	}
	if second := Commands(root); !slices.Equal(first, second) {
		t.Errorf("a second list differs:\n%s", CompareLines(first, second))
	}
}

// TestHelpArgumentLimit gives the help command, which takes any number of
// arguments, a maximum and compares it with the committed baseline.
func TestHelpArgumentLimit(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("../..", CommandFile))
	if err != nil {
		t.Fatal(err)
	}
	committed, err := parseLines(string(data))
	if err != nil {
		t.Fatal(err)
	}
	isHelp := func(line string) bool {
		command, _, _ := strings.Cut(symbolOf(line), ".")
		return command == "objstore/help"
	}
	help := func(lines []string) []string {
		return slices.DeleteFunc(lines, func(line string) bool { return !isHelp(line) })
	}
	committed = help(committed)
	for _, tc := range []struct {
		name string
		args cobra.PositionalArgs
		same bool
	}{
		{"no maximum", nil, true},
		{"at most 9", cobra.MaximumNArgs(9), false},
		{"at most 10", cobra.MaximumNArgs(10), false},
		{"at most 1000", cobra.MaximumNArgs(1000), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &cobra.Command{Use: "objstore"}
			root.AddCommand(&cobra.Command{Use: "get", Run: func(*cobra.Command, []string) {}})
			root.InitDefaultHelpCmd()
			for _, cmd := range root.Commands() {
				if cmd.Name() == "help" {
					cmd.Args = tc.args
				}
			}
			d := CompareCommands(committed, help(Commands(root)))
			if d.Empty() != tc.same || d.Incompatible() == tc.same {
				t.Errorf("incompatible = %v, want %v:\n%s", d.Incompatible(), !tc.same, d)
			}
		})
	}
}

// TestCommandArgumentCounts changes what a command accepts and leaves its
// usage text as it is.
func TestCommandArgumentCounts(t *testing.T) {
	list := func(args cobra.PositionalArgs) []string {
		root := &cobra.Command{Use: "tool"}
		root.AddCommand(&cobra.Command{Use: "get <key> [file]", Args: args, Run: func(*cobra.Command, []string) {}})
		return Commands(root)
	}
	for _, tc := range []struct {
		name         string
		old, current cobra.PositionalArgs
		incompatible bool
	}{
		{"an optional argument refused", cobra.RangeArgs(1, 2), cobra.ExactArgs(1), true},
		{"an optional argument required", cobra.RangeArgs(1, 2), cobra.ExactArgs(2), true},
		{"any number limited", cobra.ArbitraryArgs, cobra.MaximumNArgs(maxArguments), true},
		{"any number limited to one more", cobra.ArbitraryArgs, cobra.MaximumNArgs(maxArguments + 1), true},
		{"any number limited to many", cobra.ArbitraryArgs, cobra.MaximumNArgs(1000), true},
		{"no validator, then a limit", nil, cobra.RangeArgs(0, 2), true},
		{"a large limit lowered", cobra.MaximumNArgs(12), cobra.MaximumNArgs(11), true},
		{"a large limit raised", cobra.MaximumNArgs(11), cobra.MaximumNArgs(12), false},
		{"a large limit lifted", cobra.MaximumNArgs(12), cobra.ArbitraryArgs, false},
		{"a limit lifted and a minimum set", cobra.MaximumNArgs(12), cobra.MinimumNArgs(1), true},
		{"one more accepted", cobra.RangeArgs(1, 2), cobra.RangeArgs(1, 3), false},
		{"none accepted too", cobra.RangeArgs(1, 2), cobra.MaximumNArgs(2), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := CompareCommands(list(tc.old), list(tc.current))
			if d.Incompatible() != tc.incompatible || d.Empty() {
				t.Errorf("incompatible = %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
}

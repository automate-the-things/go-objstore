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
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// TestRustModuleFiles gives the reader crates where the compiler takes another
// file than the one the reader opens.
func TestRustModuleFiles(t *testing.T) {
	const generated = "pub mod pb { include!(\"proto/objstore.v1.rs\"); }\n"
	for _, tc := range []struct {
		name, source, manifest string
		// refused holds the text of an error. Without it, lines has the API.
		refused, lines string
	}{
		{"public module", "#[path = \"b.rs\"]\npub mod a;\n", "", "path = \"b.rs\"", ""},
		{"private module", "pub struct B;\n#[path = \"b.rs\"]\nmod a;\n", "", "path = \"b.rs\"", ""},
		{"after another attribute", "#[doc = \"x\"]\n#[path = \"b.rs\"]\npub mod a;\n", "", "path = \"b.rs\"", ""},
		{"inline module", "#[path = \"b\"]\npub mod c { pub mod a; }\n", "", "path = \"b\"", ""},
		{"inside an inline module", "pub mod c { #![path = \"b\"] pub struct D; pub mod a; }\n", "", "path = \"b\"", ""},
		{"raw name", "#[r#path = \"b.rs\"]\npub mod a;\n", "", "path = \"b.rs\"", ""},
		{"with a condition", "#[cfg_attr(unix, path = \"b.rs\")]\npub mod a;\n", "", "a condition", ""},
		{"included file", "pub mod pb { include!(\"b.rs\"); }\n", "", "include!(\"b.rs\")", ""},
		{"code after the included file", "pub mod pb { include!(\"proto/objstore.v1.rs\"); pub struct B; }\n", "", "pub struct B", ""},
		{"library file", "pub mod a;\n", "[package]\nname = \"a\"\n\n[ lib ] # x\nname = \"a\"\n\"path\" = 'src/b.rs'\n", "Cargo.toml:6", ""},
		{"library file as a key", "pub mod a;\n", "lib.path = \"src/b.rs\"\n[package]\nname = \"a\"\n", "Cargo.toml:1", ""},
		{"library as a value", "pub mod a;\n", "lib = { path = \"src/b.rs\" }\n", "Cargo.toml:1", ""},

		{"module of the tests", "pub mod a;\n#[cfg(test)]\n#[path = \"b.rs\"]\nmod c;\n", "", "", "a module; a.A struct"},
		{"generated module", "pub mod a;\n" + generated, "", "", "a module; a.A struct; pb generated-module"},
		{"usual library file", "pub mod a;\n", "[lib]\npath = \"src/lib.rs\"\n\n[[example]]\npath = \"examples/a.rs\"\n", "", "a module; a.A struct"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := fstest.MapFS{
				"src/lib.rs":   {Data: []byte(tc.source)},
				"src/a.rs":     {Data: []byte("pub struct A { b: u8 }\n")},
				"src/c/a.rs":   {Data: []byte("pub struct A { b: u8 }\n")},
				"src/b.rs":     {Data: []byte("pub struct A { b: u8 }\n")},
				"src/b/a.rs":   {Data: []byte("pub struct A { b: u8 }\n")},
				"src/c/b/a.rs": {Data: []byte("pub struct A { b: u8 }\n")},
			}
			if tc.manifest != "" {
				source["Cargo.toml"] = &fstest.MapFile{Data: []byte(tc.manifest)}
			}
			wantRead(t, source, "rust", tc.refused, tc.lines)
		})
	}
}

// TestCSharpCompiledFiles gives the reader projects that compile other files
// than all those in the directory of the SDK.
func TestCSharpCompiledFiles(t *testing.T) {
	const (
		start = "<Project Sdk=\"Microsoft.NET.Sdk\">\n"
		tests = "<ItemGroup><Compile Remove=\"Tests/**\" /></ItemGroup>\n"
		all   = "A class; A.new() constructor; b.B class; b.B.new() constructor"
	)
	group := func(items string) string { return start + tests + "<ItemGroup>" + items + "</ItemGroup>\n</Project>\n" }
	property := func(text string) string {
		return start + tests + "<PropertyGroup>" + text + "</PropertyGroup>\n</Project>\n"
	}
	for _, tc := range []struct {
		name, project string
		// extra is the name of one more file.
		extra string
		// refused holds the text of an error. Without it, lines has the API.
		refused, lines string
	}{
		{"file left out", group(`<Compile Remove="b/B.cs" />`), "", `A.csproj:3: `, ""},
		{"file left out names the rule", group(`<Compile Remove="b/B.cs" />`), "", `<Project/ItemGroup/Compile Remove="b/B.cs">`, ""},
		{"file from another place", group(`<Compile Include="../C.cs" />`), "", `Include="../C.cs"`, ""},
		{"file changed", group(`<Compile Update="b/B.cs"><Link>C.cs</Link></Compile>`), "", `Update="b/B.cs"`, ""},
		{"tests left out on a condition", start + `<ItemGroup><Compile Remove="Tests/**" Condition="'$(A)' == ''" /></ItemGroup></Project>`, "", "Condition=", ""},
		{"tests left out in a group with a condition", start + `<ItemGroup Condition="'$(A)' == ''"><Compile Remove="Tests/**" /></ItemGroup></Project>`, "", "ItemGroup/Compile", ""},
		{"no files by default", property("<EnableDefaultCompileItems>false</EnableDefaultCompileItems>"), "", "EnableDefaultCompileItems", ""},
		{"more files left out by default", property("<DefaultItemExcludes>b/**</DefaultItemExcludes>"), "", "DefaultItemExcludes", ""},
		{"name in other letters", property("<defaultitemexcludes>b/**</defaultitemexcludes>"), "", "defaultitemexcludes", ""},
		{"other build directory", property("<BaseOutputPath>b/</BaseOutputPath>"), "", "BaseOutputPath", ""},
		{"import", start + tests + "<Import Project=\"b.targets\" /></Project>", "", `Import Project="b.targets"`, ""},
		{"target", start + tests + "<Target Name=\"X\"><ItemGroup><Compile Remove=\"b/B.cs\" /></ItemGroup></Target></Project>", "", "Project/Target", ""},
		{"choice", start + tests + "<Choose><When Condition=\"true\"><ItemGroup><Compile Remove=\"b/B.cs\" /></ItemGroup></When></Choose></Project>", "", "Project/Choose", ""},
		{"no SDK", "<Project></Project>", "", "<Project>", ""},
		{"other SDK", "<Project Sdk=\"Other\"></Project>", "", `Sdk="Other"`, ""},
		{"no end", start, "", "A.csproj:2: ", ""},
		{"imported properties", start + tests + "</Project>", "Directory.Build.props", "Directory.Build.props", ""},
		{"imported targets", start + tests + "</Project>", "Directory.Build.targets", "Directory.Build.targets", ""},
		{"imported arguments", start + tests + "</Project>", "Directory.Build.rsp", "Directory.Build.rsp", ""},
		{"imported versions", start + tests + "</Project>", "Directory.Packages.props", "Directory.Packages.props", ""},
		{"imported settings of a user", start + tests + "</Project>", "A.csproj.user", "A.csproj.user", ""},
		{"second project", start + tests + "</Project>", "B.csproj", "B.csproj", ""},
		{"project in a directory", start + tests + "</Project>", "b/B.csproj", "b/B.csproj", ""},
		{"tests in the library", start + "</Project>", "", "", "A class; A.new() constructor; T class; T.new() constructor; b.B class; b.B.new() constructor"},
		{"directory with a dot", start + tests + "</Project>", ".b/C.cs", "", all},
		{"directory with a dot in another", start + tests + "</Project>", "b/.c/C.cs", "", all},

		{"file with a dot", start + tests + "</Project>", ".C.cs", "", "A class; A.new() constructor; C class; C.new() constructor; b.B class; b.B.new() constructor"},
		{"other items and properties", start + tests + "<PropertyGroup><Version>1</Version></PropertyGroup><ItemGroup><None Include=\"b\"><Pack>true</Pack></None></ItemGroup></Project>", "", "", all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := fstest.MapFS{
				"A.csproj":   {Data: []byte(tc.project)},
				"A.cs":       {Data: []byte("public class A { }\n")},
				"b/B.cs":     {Data: []byte("namespace b { public class B { } }\n")},
				"Tests/T.cs": {Data: []byte("public class T { }\n")},
				"obj/O.cs":   {Data: []byte("public class O { }\n")},
			}
			if tc.extra != "" {
				source[tc.extra] = &fstest.MapFile{Data: []byte("public class C { }\n")}
			}
			wantRead(t, source, "csharp", tc.refused, tc.lines)
		})
	}
}

// TestCSharpImportedAbove puts a file that the build imports in each directory
// above the SDK.
func TestCSharpImportedAbove(t *testing.T) {
	for _, dir := range []string{".", "api", "api/sdks"} {
		root := t.TempDir()
		for file, text := range map[string]string{
			"api/sdks/csharp/A.csproj": "<Project Sdk=\"Microsoft.NET.Sdk\"></Project>",
			"api/sdks/csharp/A.cs":     "public class A { }\n",
		} {
			writeFile(t, filepath.Join(root, file), text)
		}
		if _, err := SDKGuard(root, "csharp"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, dir, "Directory.Build.props"), "<Project />")
		_, err := SDKGuard(root, "csharp")
		wantErr(t, err, errSDKSourceForm.Error())
		wantErr(t, err, path.Join(dir, "Directory.Build.props")+": ")
	}
}

// wantRead reads the SDK in source, and wants the error refused or, without
// one, the lines.
// TestCSharpRequiredMembers checks that the guard refuses a member that a
// caller of a constructor has to set from now on.
func TestCSharpRequiredMembers(t *testing.T) {
	const constructor = "[System.Diagnostics.CodeAnalysis.SetsRequiredMembersAttribute] public A() { }"
	for _, tc := range []struct {
		name, old, changed string
		// incompatible holds the line that the guard refuses. Empty means that
		// the change is an addition.
		incompatible string
	}{
		{"added required field", "", "public required int B;", "A.B required-field int"},
		{"field that becomes required", "public int B;", "public required int B;", "A.B required-field int"},
		{"required field with a value", "", "public required int B = 1;", "A.B required-field int"},
		{"constructor that no longer sets the members", constructor, "public A() { }", "A.new() sets-required-members"},
		{"added field", "", "public int B;", ""},
		{"constructor that sets the members", "public A() { }", constructor, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := func(member string) fstest.MapFS {
				return fstest.MapFS{"A.cs": {Data: []byte("public class A { " + member + " }\n")}}
			}
			wantChange(t, "csharp", source(tc.old), source(tc.changed), tc.incompatible)
		})
	}
}

// wantChange compares the API of two sources of an SDK. The guard has to
// refuse the change with the line incompatible, or to take it as an addition
// when that is empty.
func wantChange(t *testing.T, sdk string, old, changed fstest.MapFS, incompatible string) {
	t.Helper()
	before, err := SDKAPI(old, sdk)
	if err != nil {
		t.Fatal(err)
	}
	after, err := SDKAPI(changed, sdk)
	if err != nil {
		t.Fatal(err)
	}
	d := CompareLines(before, after)
	if incompatible == "" {
		if d.Incompatible() || d.Empty() {
			t.Errorf("the change is no addition: %+v", d)
		}
		return
	}
	if !slices.Contains(slices.Concat(d.Removed, d.Changed, d.Required), incompatible) {
		t.Errorf("the change %+v does not refuse %q", d, incompatible)
	}
}

func wantRead(t *testing.T, source fstest.MapFS, sdk, refused, lines string) {
	t.Helper()
	got, err := SDKAPI(source, sdk)
	if refused != "" {
		if err == nil {
			t.Fatalf("the source is read as %q", got)
		}
		wantErr(t, err, errSDKSourceForm.Error())
		wantErr(t, err, refused)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if text := strings.Join(got, "; "); text != lines {
		t.Errorf("the lines are %q, want %q", text, lines)
	}
}

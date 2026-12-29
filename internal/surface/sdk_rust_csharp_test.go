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
		all   = "A class; A.new() constructor; assembly name A; assembly package A; b.B class; b.B.new() constructor"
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
		{"tests in the library", start + "</Project>", "", "", "A class; A.new() constructor; T class; T.new() constructor; assembly name A; assembly package A; b.B class; b.B.new() constructor"},
		{"directory with a dot", start + tests + "</Project>", ".b/C.cs", "", all},
		{"directory with a dot in another", start + tests + "</Project>", "b/.c/C.cs", "", all},

		{"file with a dot", start + tests + "</Project>", ".C.cs", "", "A class; A.new() constructor; C class; C.new() constructor; assembly name A; assembly package A; b.B class; b.B.new() constructor"},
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
// TestRustSerdeNames checks that the guard refuses a change of the names that
// the types of the crate have in the serialized text.
func TestRustSerdeNames(t *testing.T) {
	const (
		derive  = "#[derive(Serialize, Deserialize)]\n"
		lower   = derive + "#[serde(rename_all = \"lowercase\")]\npub enum A { B }"
		structs = derive + "pub struct A { pub b: u8 }"
		renamed = derive + "pub struct A { #[serde(rename = \"c\")] pub b: u8 }"
		private = derive + "pub struct A { b: u8 }"
	)
	for _, tc := range []struct {
		name, old, changed string
		// incompatible holds the line that the guard refuses. Empty means that
		// the change is an addition.
		incompatible string
	}{
		{"removed rule of an enum", lower, derive + "pub enum A { B }", `A.serde required-rename_all "lowercase"`},
		{"added rule of an enum", derive + "pub enum A { B }", lower, `A.serde required-rename_all "lowercase"`},
		{"other rule of an enum", lower, strings.Replace(lower, "lowercase", "UPPERCASE", 1), `A.serde required-rename_all "UPPERCASE"`},
		{"removed name of a field", renamed, structs, `A.b.serde required-rename "c"`},
		{"added name of a field", structs, renamed, `A.b.serde required-rename "c"`},
		{
			"added name for one direction", structs, derive + "pub struct A { #[serde(rename(serialize = \"c\"))] pub b: u8 }",
			`A.b.serde required-rename (serialize = "c")`,
		},
		{"added name of a variant", derive + "pub enum A { B }", derive + "pub enum A { #[serde(rename = \"c\")] B }", `A.B.serde required-rename "c"`},
		{
			"added name of a field of a variant", derive + "pub enum A { B { c: u8 } }",
			derive + "pub enum A { B { #[serde(rename = \"d\")] c: u8 } }", `A.B.serde required-rename c "d"`,
		},
		{"added skip", structs, derive + "pub struct A { #[serde(default, skip)] pub b: u8 }", "A.b.serde required-skip"},
		{"added tag", derive + "pub enum A { B }", derive + "#[serde(tag = \"t\")]\npub enum A { B }", `A.serde required-tag "t"`},
		{"removed default", derive + "pub struct A { #[serde(default)] pub b: u8 }", structs, "A.b.serde default"},
		{"renamed private field", private, derive + "pub struct A { c: u8 }", "A.b serialized-field u8"},
		{
			"name of a private field", private, derive + "pub struct A { #[serde(rename = \"c\")] pub(crate) b: u8 }",
			`A.b.serde required-rename "c"`,
		},
		{"added default", structs, derive + "pub struct A { #[serde(default)] pub b: u8 }", ""},
		{"added alias", structs, derive + "pub struct A { #[serde(alias = \"c\")] pub b: u8 }", ""},
		{"added type with names", "pub struct C;", "pub struct C;\n" + lower, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := func(text string) fstest.MapFS { return fstest.MapFS{"src/lib.rs": {Data: []byte(text + "\n")}} }
			wantChange(t, "rust", source(tc.old), source(tc.changed), tc.incompatible)
		})
	}
}

// TestRustSerdeForms checks which attributes of serde the reader refuses,
// because code decides the names, and which it reads.
func TestRustSerdeForms(t *testing.T) {
	const typ = "#[derive(serde::Serialize)]\npub struct A { pub b: u8 }\n"
	for _, tc := range []struct {
		name, source string
		// refused holds the text of an error. Without it, lines has the API.
		refused, lines string
	}{
		{"code for a field", "#[derive(Serialize)]\npub struct A { #[serde(with = \"m\")] pub b: u8 }\n", `with = "m"`, ""},
		{"other type", "#[serde(into = \"B\")]\n" + typ, `into = "B"`, ""},
		{"unknown argument", "#[serde(unknown)]\n" + typ, "unknown", ""},
		{"name that is no text", "#[serde(rename = NAME)]\n" + typ, "rename = NAME", ""},
		{"no arguments", "#[serde]\n" + typ, "a serde attribute", ""},
		{"code for a type", "pub struct A;\nimpl serde::Serialize for A { }\n", "serde::Serialize", ""},
		{"code to read a type", "pub struct A;\nimpl<'de> Deserialize<'de> for A { }\n", "Deserialize<'de>", ""},
		{"code of a private type", "pub struct A;\nstruct B;\nimpl Serialize for B { }\n#[serde(into = \"B\")]\nstruct C;\n", "", "A struct"},
		{
			"several arguments", "#[serde(rename_all = \"lowercase\", crate = \"s\")]\n#[serde(deny_unknown_fields,)]\n" + typ, "",
			"A derives serde::Serialize; A exhaustive; A struct; A.b required-field u8; A.serde required-deny_unknown_fields; A.serde required-rename_all \"lowercase\"",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantRead(t, fstest.MapFS{"src/lib.rs": {Data: []byte(tc.source)}}, "rust", tc.refused, tc.lines)
		})
	}
}

// TestCSharpIdentity checks that the guard refuses a library that a consumer
// can no longer refer to: another assembly, another package or a framework less.
func TestCSharpIdentity(t *testing.T) {
	const net9 = "<TargetFramework>net9.0</TargetFramework>"
	for _, tc := range []struct {
		name, file, old, changed string
		// incompatible holds the line that the guard refuses. Empty means that
		// the change is an addition.
		incompatible string
	}{
		{"renamed assembly", "A.csproj", "<AssemblyName>B</AssemblyName>", "<AssemblyName>C</AssemblyName>", "assembly name B"},
		{"assembly that gets the name of the project", "A.csproj", "<AssemblyName>B</AssemblyName>", "", "assembly name B"},
		{"renamed project", "B.csproj", "", "", "assembly name A"},
		{"renamed package", "A.csproj", "<PackageId>B</PackageId>", "<PackageId>C</PackageId>", "assembly package B"},
		{"package with the name of the assembly", "A.csproj", "", "<PackageId>C</PackageId>", "assembly package A"},
		{"other framework", "A.csproj", net9, "<TargetFramework>net10.0</TargetFramework>", "assembly framework net9.0"},
		{
			"framework less", "A.csproj", "<TargetFrameworks>net9.0; net10.0</TargetFrameworks>", "<TargetFramework>net10.0</TargetFramework>",
			"assembly framework net9.0",
		},
		{"one more framework", "A.csproj", net9, "<TargetFrameworks>net9.0;net10.0;</TargetFrameworks>", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantChange(t, "csharp", csharpSource("A.csproj", tc.old), csharpSource(tc.file, tc.changed), tc.incompatible)
		})
	}
}

// TestCSharpIdentityForms checks the values that the reader takes for the name
// and the frameworks of the library, and those that it refuses.
func TestCSharpIdentityForms(t *testing.T) {
	const class = "A class; A.new() constructor; "
	for _, tc := range []struct {
		name, properties string
		// refused holds the text of an error. Without it, lines has the API.
		refused, lines string
	}{
		{"value of another property", "<AssemblyName>$(Company).SDK</AssemblyName>", "$(Company).SDK", ""},
		{"condition", `<TargetFramework Condition="'$(A)' == ''">net9.0</TargetFramework>`, "Condition=", ""},
		{"condition of the group", `</PropertyGroup><PropertyGroup Condition="'$(A)' == ''"><AssemblyName>B</AssemblyName>`, "PropertyGroup/AssemblyName", ""},
		{"one framework and several", "<TargetFramework>net9.0</TargetFramework><TargetFrameworks>net8.0</TargetFrameworks>", "which frameworks", ""},
		{"several frameworks as one", "<TargetFramework>net9.0;net8.0</TargetFramework>", "which frameworks", ""},
		{
			"last value and spaces", "<AssemblyName>B</AssemblyName><AssemblyName>\n C<!-- x -->.D \n</AssemblyName><Company>E</Company>", "",
			class + "assembly name C.D; assembly package C.D",
		},
		{
			"all of them", "<PackageId>P</PackageId><AssemblyName>B</AssemblyName><TargetFramework>net9.0</TargetFramework>", "",
			class + "assembly framework net9.0; assembly name B; assembly package P",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantRead(t, csharpSource("A.csproj", tc.properties), "csharp", tc.refused, tc.lines)
		})
	}
	t.Run("no public type", func(t *testing.T) {
		t.Parallel()
		source := csharpSource("A.csproj", "")
		source["A.cs"].Data = []byte("class A { }\n")
		wantRead(t, source, "csharp", "no public name", "")
	})
}

// csharpSource returns an SDK with one class and a project with properties.
func csharpSource(project, properties string) fstest.MapFS {
	return fstest.MapFS{
		project: {Data: []byte("<Project Sdk=\"Microsoft.NET.Sdk\"><PropertyGroup>" + properties + "</PropertyGroup></Project>\n")},
		"A.cs":  {Data: []byte("public class A { }\n")},
	}
}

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
// TestCSharpJSONNames checks that the guard refuses a change of the names that
// the types of the SDK have in JSON.
func TestCSharpJSONNames(t *testing.T) {
	const (
		plain = "public class A { public int B { get; set; } }"
		named = "public class A { [JsonPropertyName(\"b\")] public int B { get; set; } }"
	)
	for _, tc := range []struct {
		name, old, changed string
		// incompatible holds the line that the guard refuses. Empty means that
		// the change is an addition.
		incompatible string
	}{
		{"removed name", named, plain, `A.B.json required-JsonPropertyName ("b")`},
		{"added name", plain, named, `A.B.json required-JsonPropertyName ("b")`},
		{"other name", named, strings.Replace(named, `"b"`, `"c"`, 1), `A.B.json required-JsonPropertyName ("c")`},
		{
			"added name with a target", "public class A { public int B; }",
			"public class A { [Obsolete, field: System.Text.Json.Serialization.JsonPropertyNameAttribute(\"b\")] public int B; }",
			`A.B.json required-JsonPropertyName ("b")`,
		},
		{
			"name of a member that is not public", "public class A { [JsonInclude, JsonPropertyName(\"b\")] internal int B { get; set; } }",
			"public class A { internal int B { get; set; } }", `A.B.json required-JsonPropertyName ("b")`,
		},
		{"removed converter", "[JsonConverter(typeof(C))] public enum A { B }", "public enum A { B }", "A.json required-JsonConverter (typeof(C))"},
		{
			"added name of a value", "public enum A { B }", "public enum A { [JsonStringEnumMemberName(\"b\")] B }",
			`A.B.json required-JsonStringEnumMemberName ("b")`,
		},
		{"added property with a name", "public class A { }", named, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := func(text string) fstest.MapFS { return fstest.MapFS{"A.cs": {Data: []byte(text + "\n")}} }
			wantChange(t, "csharp", source(tc.old), source(tc.changed), tc.incompatible)
		})
	}
}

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

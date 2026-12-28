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

// wantRead reads the SDK in source, and wants the error refused or, without
// one, the lines.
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

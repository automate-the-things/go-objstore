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

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// TestRustModuleFiles gives the reader crates where the compiler takes another
// file than the one the reader opens.
func TestRustModuleFiles(t *testing.T) {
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
		{"included file in a private module", "pub struct B;\nmod pb { include!(\"b.rs\"); }\n", "", "include!(\"b.rs\")", ""},
		{"code after the included file", "pub mod pb { include!(\"proto/objstore.v1.rs\"); pub struct B; }\n", "", "pub struct B", ""},
		{"library file", "pub mod a;\n", "[package]\nname = \"a\"\n\n[ lib ] # x\nname = \"a\"\n\"path\" = 'src/b.rs'\n", "Cargo.toml:6", ""},
		{"library file as a key", "pub mod a;\n", "lib.path = \"src/b.rs\"\n[package]\nname = \"a\"\n", "Cargo.toml:1", ""},
		{"library as a value", "pub mod a;\n", "lib = { path = \"src/b.rs\" }\n", "Cargo.toml:1", ""},

		{"private inline module", "pub struct B;\nmod c { pub struct D; pub fn e() {} }\n", "", "", "B struct"},
		{"generated code in a private module", "pub struct B;\nmod pb { include!(\"proto/objstore.v1.rs\"); }\n", "", "", "B struct"},
		{"module of the tests", "pub mod a;\n#[cfg(test)]\n#[path = \"b.rs\"]\nmod c;\n", "", "", "a module; a.A struct"},
		{"usual library file", "pub mod a;\n", "[package]\nname = \"a-b\"\nrust-version = \"1.85\"\n[lib]\npath = \"src/lib.rs\"\n\n[[example]]\nname = \"c\"\npath = \"examples/a.rs\"\n", "", "a module; a.A struct; crate name a_b; crate package a-b; crate runtime rust >=1.85"},
		{"library with its own name", "pub mod a;\n", "lib.name = 'c' # x\n[package]\nname = \"a-b\"\nrust-version = \"1.85\"\n", "", "a module; a.A struct; crate name c; crate package a-b; crate runtime rust >=1.85"},
		{"no public name", "mod a;\n", "[package]\nname = \"a\"\nrust-version = \"1.85\"\n", "no public name", ""},
		{"no name", "pub mod a;\n", "[package]\nversion = \"1\"\n", "the package has no name", ""},
		{"package as a value", "pub mod a;\n", "package = { name = \"a\" }\n", "Cargo.toml:1", ""},
		{"name with a space", "pub mod a;\n", "[package]\nname = \"a b\"\n", "Cargo.toml:2", ""},
		{"name with an escape", "pub mod a;\n", "[package]\nname = \"\\u0061\"\n", "Cargo.toml:2", ""},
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

// TestRustPrivateModules changes the impl blocks of private modules. A caller
// sees no name of such a module, but every method that it gives a public type.
func TestRustPrivateModules(t *testing.T) {
	const method = "pub struct A;\nmod a { use super::A; impl A { pub fn b(&self) {} } }\n"
	for _, tc := range []struct {
		name, old, changed string
		// incompatible holds the line that the guard refuses. Empty means that
		// the change is an addition.
		incompatible string
	}{
		{"removed method", method, strings.Replace(method, "pub fn b(&self) {}", "", 1), "A.b method (&self)"},
		{"method that is no longer public", method, strings.Replace(method, "pub fn b", "fn b", 1), "A.b method (&self)"},
		{"method in a module of the module", strings.Replace(method, "mod a {", "mod a { mod c {", 1) + "}", "pub struct A;", "A.b method (&self)"},
		{"module only in tests", method, strings.Replace(method, "mod a", "#[cfg(test)]\nmod a", 1), "A.b method (&self)"},
		{"removed trait", "pub struct A;\nmod a { impl Drop for super::A { } }", "pub struct A;", "A implements Drop"},
		{"added method", "pub struct A;\nmod a { }", method, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := func(text string) fstest.MapFS { return fstest.MapFS{"src/lib.rs": {Data: []byte(text + "\n")}} }
			wantChange(t, "rust", source(tc.old), source(tc.changed), tc.incompatible)
		})
	}
}

// TestRustImports changes what a name in a public type stands for, while the
// name itself stays.
func TestRustImports(t *testing.T) {
	t.Parallel()
	const (
		std   = "use std::fmt::Result as R;\n"
		io    = "use std::io::Result as R;\n"
		mods  = "pub mod a { pub struct X; pub struct Y; pub(crate) struct Z; struct W; }\npub mod b { pub use crate::a::X; pub(crate) use super::a::Y as V; pub struct Y; }\n"
		field = "pub struct S { pub x: X }\n"
		same  = "" // the change is none for a caller
	)
	for _, tc := range []struct{ name, old, current, want string }{
		{"field", std + "pub struct S { pub x: R }", io + "pub struct S { pub x: R }", "S.x required-field std::fmt::Result"},
		{"field of a tuple", std + "pub struct S(pub R);", io + "pub struct S(pub R);", "S.0 required-field std::fmt::Result"},
		{"variant", std + "pub enum E { A(R), B { r: R } }", io + "pub enum E { A(R), B { r: R } }", "E.B required-variant {r: std::fmt::Result}"},
		{"result", std + "pub fn f() -> Option<R> {}", io + "pub fn f() -> Option<R> {}", "f function () -> Option<std::fmt::Result>"},
		{"parameter", std + "pub fn f(r: &R) {}", io + "pub fn f(r: &R) {}", "f.1 required-parameter r: &std::fmt::Result"},
		{"receiver", "use std::rc::Rc as P;\npub trait T { fn f(self: P<Self>); }", "use std::sync::Arc as P;\npub trait T { fn f(self: P<Self>); }", "T.f required-method (self: std::rc::Rc<Self>)"},
		{"bound", std + "pub fn f<A: Into<R>>(a: A) {}", io + "pub fn f<A: Into<R>>(a: A) {}", "f function <A: Into<std::fmt::Result>>()"},
		{"bound of a trait", "use m::B;\npub trait T: B {}", "use n::B;\npub trait T: B {}", "T trait : m::B"},
		{"type", std + "pub type A<R2> = (R, R2);", io + "pub type A<R2> = (R, R2);", "A type <R2> = (std::fmt::Result, R2)"},
		{"constant", std + "pub const A: R = B;", io + "pub const A: R = B;", "A const std::fmt::Result"},
		{"constant of a type", std + "pub struct S;\nimpl S { pub const A: R = B; }", io + "pub struct S;\nimpl S { pub const A: R = B; }", "S.A const std::fmt::Result"},
		{"length of an array", "use m::N;\npub type A = [u8; N];", "use n::N;\npub type A = [u8; N];", "A type = [u8; m::N]"},
		{"trait", "use m::B;\npub struct S;\nimpl B for S {}", "use n::B;\npub struct S;\nimpl B for S {}", "S implements m::B"},
		{"derive", "use m::Error;\n#[derive(Error)]\npub enum Error { }", "use n::Error;\n#[derive(Error)]\npub enum Error { }", "Error derives m::Error"},
		{"conversion", std + "pub enum E { A(#[from] R) }", io + "pub enum E { A(#[from] R) }", "E implements From<std::fmt::Result>"},
		{"name in a list", "use std::{fmt::{self, Result as R}, io};\npub type A = (R, fmt::Error);", "use std::{fmt::{self}, io::{self as fmt, Result as R}};\npub type A = (R, fmt::Error);", "A type = (std::fmt::Result, std::fmt::Error)"},
		{"associated type", std + "pub fn f() -> impl Iterator<Item = R> {}", io + "pub fn f() -> impl Iterator<Item = R> {}", "f function () -> impl Iterator<Item = std::fmt::Result>"},
		{"import instead of a built-in name", "pub type A = String;", "use m::String;\npub type A = String;", "A type = String"},
		{"declaration instead of an import", "use m::B;\npub type A = B;", "struct B;\npub type A = B;", "A type = m::B"},
		{"everything of another crate", "use m::*;\npub type A = B;", "use n::*;\npub type A = B;", "A type = B or m::B"},
		{"everything of another crate through a module", "mod c { pub(crate) use m::*; }\nuse c::*;\npub type A = B;", "mod c { pub(crate) use n::*; }\nuse c::*;\npub type A = B;", "A type = B or m::B"},
		{"everything of another module", mods + "use a::*;\npub type A = Y;", mods + "use b::*;\npub type A = Y;", "A type = crate::a::Y"},
		{"import in a module of the file", "pub mod c { use m::B; pub type A = B; }", "use m::B;\npub mod c { use n::B; pub type A = B; }", "c.A type = m::B"},
		{"crate with the name of the import", "use foo::foo;\npub type A = foo;", "use bar::foo;\npub type A = foo;", "A type = foo::foo"},
		{"name that an attribute and a type share", "use m::B;\nuse n::B;\npub type A = B;", "use m::B;\nuse o::B;\npub type A = B;", "A type = m::B or n::B"},
		{"path that starts at the crates", "mod m { pub struct B; }\npub type A = ::m::B;", "mod m { pub struct B; }\npub type A = m::B;", "A type = m::B"},
		{"path in full", mods + "use a::X;\n" + field, mods + "pub struct S { pub x: crate::a::X }", same},
		{"path through another module", mods + "use a::X;\n" + field, mods + "use self::b::X;\n" + field, same},
		{"another name for the import", mods + "use a::Y as X;\n" + field, mods + "use b::V;\npub struct S { pub x: V }", same},
		{"everything of the module instead of a name", mods + "use a::X;\n" + field, mods + "use a::*;\n" + field, same},
		{"name that only the crate sees", mods + "use a::Z;\npub type A = Z;", mods + "use a::*;\npub type A = Z;", same},
		{"import only in tests", std + "pub type A = R;", std + "pub type A = R;\n#[cfg(test)]\nuse std::io::R;", same},
		{"module with the name of a primitive type", "pub type A = (str, str::Chars);\nuse std::str;", "pub type A = (str, std::str::Chars);", same},
		{"type parameter with the name of an import", "use m::T;\npub fn f<T>(t: T) -> T::B {}", "use n::T;\npub fn f<T>(t: T) -> T::B {}", same},
		{"name of a parameter", "pub fn f(r: u8) {}", "use m::r;\npub fn f(r: u8) {}", same},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := func(text string) []string {
				lines, err := SDKAPI(fstest.MapFS{"src/lib.rs": {Data: []byte(text + "\n")}}, "rust")
				if err != nil {
					t.Fatal(err)
				}
				return slices.DeleteFunc(lines, func(l string) bool { return tc.want == same && strings.Contains(l, " use ") })
			}
			old, current := read(tc.old), read(tc.current)
			diff := CompareLines(old, current)
			if tc.want == same && !diff.Empty() || tc.want != same && !slices.Contains(slices.Concat(diff.Removed, diff.Changed), tc.want) {
				t.Errorf("the change must refuse %q:\n%s\n%s", tc.want, diff, strings.Join(old, "\n"))
			}
		})
	}
	source := fstest.MapFS{"src/lib.rs": {Data: []byte("mod a { struct W; }\npub type A = crate::a::V;\n")}}
	wantRead(t, source, "rust", "the crate has no crate::a::V", "")
}

// TestRustCrateRenamed renames the crate under the freeze. Neither the check nor
// the update of the baseline accepts that.
func TestRustCrateRenamed(t *testing.T) {
	lines := func(t *testing.T, manifest string) []string {
		t.Helper()
		got, err := SDKAPI(fstest.MapFS{
			"src/lib.rs": {Data: []byte("pub struct A;\n")},
			"Cargo.toml": {Data: []byte(manifest)},
		}, "rust")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	const old = "[package]\nname = \"a-b\"\nrust-version = \"1.85\"\n[lib]\nname = \"b\"\n"
	for _, tc := range []struct{ name, manifest, refused string }{
		{"library", strings.Replace(old, "\"b\"", "\"c\"", 1), "crate name b"},
		{"library that gets the name of the package", strings.Replace(old, "name = \"b\"\n", "", 1), "crate name b"},
		{"package", strings.Replace(old, "a-b", "a-c", 1), "crate package a-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			committed := LineGuard("API", SDKFile("rust"), lines(t, old))
			root := guardTree(t, "1.0.0", committed.File, committed.Current)
			if err := committed.Run(root, true); err != nil {
				t.Fatal(err)
			}
			for _, update := range []bool{false, true} {
				err := LineGuard("API", SDKFile("rust"), lines(t, tc.manifest)).Run(root, update)
				wantErr(t, err, errIncompatible.Error())
				wantErr(t, err, tc.refused)
			}
		})
	}
}

// TestRustDiscriminants reads the numbers that a cast of a variant gives.
func TestRustDiscriminants(t *testing.T) {
	for _, tc := range []struct{ name, variants, refused, lines string }{
		{"counted", "A, B", "", "E.A required-variant = 0; E.B required-variant = 1"},
		{"another order", "B, A", "", "E.A required-variant = 1; E.B required-variant = 0"},
		{"after a value", "A = 0x1_0u8, B, C = -5, D, F = 010, G", "",
			"E.A required-variant = 16; E.B required-variant = 17; E.C required-variant = -5; E.D required-variant = -4; E.F required-variant = 10; E.G required-variant = 11"},
		{"empty fields", "A(), B {}, C", "", "E.A required-variant () = 0; E.B required-variant {} = 1; E.C required-variant = 2"},
		{"variant of the tests", "#[cfg(test)] T, A", "", "E.A required-variant = 0"},
		{"fields", "A, B(u8)", "", "E.A required-variant; E.B required-variant (u8)"},
		{"constant", "A = X, B", "the value of a variant", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := fstest.MapFS{"src/lib.rs": {Data: []byte("pub enum E { " + tc.variants + " }\n")}}
			wantRead(t, source, "rust", tc.refused, "E enum; E exhaustive; "+tc.lines)
		})
	}
}

// TestRustGenerated lists what a build generates from a small contract.
func TestRustGenerated(t *testing.T) {
	const contract = `file {
  name: "p.proto" package: "p.v1" syntax: "proto3"
  message_type {
    name: "PutReq"
    field { name: "key" number: 1 label: LABEL_OPTIONAL type: TYPE_STRING }
    field { name: "tags" number: 2 label: LABEL_REPEATED type: TYPE_MESSAGE type_name: ".p.v1.PutReq.TagsEntry" }
    field { name: "last_part" number: 3 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".p.v1.PutReq.Part" }
    field { name: "at" number: 4 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".google.protobuf.Timestamp" }
    field { name: "sizes" number: 5 label: LABEL_REPEATED type: TYPE_INT64 }
    field { name: "size" number: 6 label: LABEL_OPTIONAL type: TYPE_UINT32 proto3_optional: true oneof_index: 1 }
    field { name: "raw_data" number: 7 label: LABEL_OPTIONAL type: TYPE_BYTES oneof_index: 0 }
    field { name: "part" number: 8 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".p.v1.PutReq.Part" oneof_index: 0 }
    field { name: "mode" number: 9 label: LABEL_OPTIONAL type: TYPE_ENUM type_name: ".p.v1.Mode" }
    oneof_decl { name: "body" }
    oneof_decl { name: "_size" }
    nested_type { name: "Part" }
    nested_type {
      name: "TagsEntry" options { map_entry: true }
      field { name: "key" number: 1 label: LABEL_OPTIONAL type: TYPE_STRING }
      field { name: "value" number: 2 label: LABEL_OPTIONAL type: TYPE_BOOL }
    }
  }
  enum_type { name: "Mode" value { name: "MODE_FAST" number: 0 } value { name: "NOT_SAFE" number: 4 } }
  service {
    name: "Store"
    method { name: "PutAll" input_type: ".p.v1.PutReq" output_type: ".p.v1.PutReq.Part" client_streaming: true }
    method { name: "Get" input_type: ".p.v1.PutReq" output_type: ".p.v1.PutReq" server_streaming: true }
  }
}`
	read := func(t *testing.T, text string) (lines []string, err error) {
		t.Helper()
		defer func() {
			if failure, ok := recover().(sdkFailure); ok {
				err = failure.err
			}
		}()
		return rustProtoLines(parseProtoSet(t, text).GetFile()[0], "pb"), nil
	}
	got, err := read(t, contract)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(`
pb.PutReq struct
pb.PutReq exhaustive
pb.put_req.Part struct
pb.put_req.Part exhaustive
pb.PutReq.key field String
pb.PutReq.key required-initializer
pb.PutReq.tags field HashMap<String, bool>
pb.PutReq.tags required-initializer
pb.PutReq.last_part field Option<put_req::Part>
pb.PutReq.last_part required-initializer
pb.PutReq.at field Option<prost_types::Timestamp>
pb.PutReq.at required-initializer
pb.PutReq.sizes field Vec<i64>
pb.PutReq.sizes required-initializer
pb.PutReq.size field Option<u32>
pb.PutReq.size required-initializer
pb.PutReq.mode field i32
pb.PutReq.mode required-initializer
pb.PutReq.body field Option<put_req::Body>
pb.PutReq.body required-initializer
pb.put_req.Body enum
pb.put_req.Body exhaustive
pb.put_req.Body.RawData variant (Vec<u8>)
pb.put_req.Body.RawData required-match-arm
pb.put_req.Body.Part variant (put_req::Part)
pb.put_req.Body.Part required-match-arm
pb.Mode enum
pb.Mode exhaustive
pb.Mode.Fast required-variant = 0
pb.Mode.NotSafe required-variant = 4
pb.store_client.StoreClient struct <T>
pb.store_client.StoreClient derives Debug
pb.store_client.StoreClient derives Clone
pb.store_client.StoreClient.connect.1 required-parameter dst: D
pb.store_client.StoreClient.connect method async <D>() -> Result<Self, transport::Error> where D: TryInto<Endpoint>, D::Error: Into<StdError>
pb.store_client.StoreClient.new.1 required-parameter inner: T
pb.store_client.StoreClient.new method () -> Self
pb.store_client.StoreClient.with_origin.1 required-parameter inner: T
pb.store_client.StoreClient.with_origin.2 required-parameter origin: Uri
pb.store_client.StoreClient.with_origin method () -> Self
pb.store_client.StoreClient.with_interceptor.1 required-parameter inner: T
pb.store_client.StoreClient.with_interceptor.2 required-parameter interceptor: F
pb.store_client.StoreClient.with_interceptor method <F>() -> StoreClient<InterceptedService<T, F>> where F: Interceptor, T::ResponseBody: Default, T: Service<Request<BoxBody>, Response = Response<<T as GrpcService<BoxBody>>::ResponseBody>>, <T as Service<Request<BoxBody>>>::Error: Into<StdError> + Send + Sync
pb.store_client.StoreClient.send_compressed.1 required-parameter encoding: CompressionEncoding
pb.store_client.StoreClient.send_compressed method (mut self) -> Self
pb.store_client.StoreClient.accept_compressed.1 required-parameter encoding: CompressionEncoding
pb.store_client.StoreClient.accept_compressed method (mut self) -> Self
pb.store_client.StoreClient.max_decoding_message_size.1 required-parameter limit: usize
pb.store_client.StoreClient.max_decoding_message_size method (mut self) -> Self
pb.store_client.StoreClient.max_encoding_message_size.1 required-parameter limit: usize
pb.store_client.StoreClient.max_encoding_message_size method (mut self) -> Self
pb.store_client.StoreClient.put_all method async (&mut self) -> Result<Response<put_req::Part>, Status>
pb.store_client.StoreClient.put_all.1 required-parameter request: impl IntoStreamingRequest<Message = PutReq>
pb.store_client.StoreClient.get method async (&mut self) -> Result<Response<Streaming<PutReq>>, Status>
pb.store_client.StoreClient.get.1 required-parameter request: impl IntoRequest<PutReq>`), "\n")
	if !slices.Equal(got, want) {
		t.Errorf("the generated types are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	for _, tc := range []struct{ name, old, text, refused string }{
		{"keyword", `"key" number: 1 label: LABEL_OPTIONAL type: TYPE_STRING }
    field { name: "tags"`, `"type" number: 1 label: LABEL_OPTIONAL type: TYPE_STRING }
    field { name: "tags"`, `"type"`},
		{"field in other letters", `"last_part"`, `"lastPart"`, `"lastPart"`},
		{"message in other letters", `name: "Store"`, `name: "S3Store_"`, `"S3Store_"`},
		{"value in other letters", `"NOT_SAFE"`, `"notSafe"`, `"notSafe"`},
		{"group", "TYPE_UINT32", "TYPE_GROUP", `"size"`},
		{"message of another package", ".google.protobuf.Timestamp", ".google.protobuf.Any", "Any"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Replace(contract, tc.old, tc.text, 1)
			if text == contract {
				t.Fatalf("the contract does not hold %q", tc.old)
			}
			_, err := read(t, text)
			wantErr(t, err, errSDKSourceForm.Error())
			wantErr(t, err, tc.refused)
		})
	}
}

// TestRustGeneratedChanges changes the gRPC contract and compares the types that
// the Rust SDK then has. A new message or RPC is accepted, as in the contract
// itself. A new field is not: it breaks the literals and matches of a caller.
func TestRustGeneratedChanges(t *testing.T) {
	message := func(t *testing.T, file *descriptorpb.FileDescriptorProto, name string) *descriptorpb.DescriptorProto {
		t.Helper()
		for _, m := range file.GetMessageType() {
			if m.GetName() == name {
				return m
			}
		}
		t.Fatalf("the contract has no message %s", name)
		return nil
	}
	field := func(name string, number int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{
			Name: proto.String(name), Number: proto.Int32(number),
			Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
		}
	}
	const client = "grpc_client.pb.object_store_client.ObjectStoreClient."
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, file *descriptorpb.FileDescriptorProto)
		// added is a line of an accepted change, refused one of an incompatible change.
		added, refused string
	}{
		{"added field", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			put := message(t, file, "PutRequest")
			put.Field = append(put.Field, field("added", 99))
		}, "", "grpc_client.pb.PutRequest.added required-initializer"},
		{"added field in a oneof", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			put := message(t, file, "PutStreamRequest")
			added := field("added", 99)
			added.OneofIndex = proto.Int32(0)
			put.Field = append(put.Field, added)
		}, "", "grpc_client.pb.put_stream_request.Payload.Added required-match-arm"},
		{"added oneof", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			put := message(t, file, "PutRequest")
			added := field("added", 99)
			added.OneofIndex = proto.Int32(int32(len(put.GetOneofDecl())))
			put.OneofDecl = append(put.OneofDecl, &descriptorpb.OneofDescriptorProto{Name: proto.String("choice")})
			put.Field = append(put.Field, added)
		}, "", "grpc_client.pb.PutRequest.choice required-initializer"},
		{"added message", func(_ *testing.T, file *descriptorpb.FileDescriptorProto) {
			file.MessageType = append(file.MessageType, &descriptorpb.DescriptorProto{
				Name: proto.String("Added"), Field: []*descriptorpb.FieldDescriptorProto{field("key", 1)},
			})
		}, "grpc_client.pb.Added.key field String", ""},
		{"added RPC", func(_ *testing.T, file *descriptorpb.FileDescriptorProto) {
			service := file.GetService()[0]
			service.Method = append(service.Method, &descriptorpb.MethodDescriptorProto{
				Name: proto.String("Added"), InputType: proto.String(".objstore.v1.PutRequest"), OutputType: proto.String(".objstore.v1.PutResponse"),
			})
		}, client + "added method async (&mut self) -> Result<Response<PutResponse>, Status>", ""},

		{"removed field", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			put := message(t, file, "PutRequest")
			put.Field = put.Field[1:]
		}, "", "grpc_client.pb.PutRequest.key field String"},
		{"renamed field", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			message(t, file, "PutRequest").Field[0].Name = proto.String("name")
		}, "", "grpc_client.pb.PutRequest.key field String"},
		{"field of another type", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			message(t, file, "PutRequest").Field[0].Type = descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum()
		}, "", "grpc_client.pb.PutRequest.key field String"},
		{"removed field of a oneof", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			put := message(t, file, "PutStreamRequest")
			put.Field = put.Field[:1]
		}, "", "grpc_client.pb.put_stream_request.Payload.Chunk variant (Vec<u8>)"},
		{"field of a oneof of another type", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			message(t, file, "PutStreamRequest").Field[1].Type = descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()
		}, "", "grpc_client.pb.put_stream_request.Payload.Chunk variant (Vec<u8>)"},
		{"removed message", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			removed := message(t, file, "ExistsResponse")
			file.MessageType = slices.DeleteFunc(file.MessageType, func(m *descriptorpb.DescriptorProto) bool { return m == removed })
		}, "", "grpc_client.pb.ExistsResponse struct"},
		{"renamed message", func(t *testing.T, file *descriptorpb.FileDescriptorProto) {
			message(t, file, "ExistsResponse").Name = proto.String("ExistsAnswer")
		}, "", "grpc_client.pb.ExistsResponse struct"},
		{"removed RPC", func(_ *testing.T, file *descriptorpb.FileDescriptorProto) {
			service := file.GetService()[0]
			service.Method = slices.DeleteFunc(service.Method, func(m *descriptorpb.MethodDescriptorProto) bool { return m.GetName() == "Put" })
		}, "", client + "put method async (&mut self) -> Result<Response<PutResponse>, Status>"},
		{"renamed RPC", func(_ *testing.T, file *descriptorpb.FileDescriptorProto) {
			for _, m := range file.GetService()[0].GetMethod() {
				if m.GetName() == "Put" {
					m.Name = proto.String("Store")
				}
			}
		}, "", client + "put method async (&mut self) -> Result<Response<PutResponse>, Status>"},
		{"RPC with another request", func(_ *testing.T, file *descriptorpb.FileDescriptorProto) {
			for _, m := range file.GetService()[0].GetMethod() {
				if m.GetName() == "Put" {
					m.InputType = proto.String(".objstore.v1.GetRequest")
				}
			}
		}, "", client + "put.1 required-parameter request: impl IntoRequest<PutRequest>"},
		{"RPC with another response", func(_ *testing.T, file *descriptorpb.FileDescriptorProto) {
			for _, m := range file.GetService()[0].GetMethod() {
				if m.GetName() == "Put" {
					m.ServerStreaming = proto.Bool(true)
				}
			}
		}, "", client + "put method async (&mut self) -> Result<Response<PutResponse>, Status>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := ProtoSet()
			if err != nil {
				t.Fatal(err)
			}
			after := proto.CloneOf(before)
			file := after.GetFile()[len(after.GetFile())-1]
			tc.change(t, file)
			d := CompareLines(rustProtoLines(before.GetFile()[len(before.GetFile())-1], "grpc_client.pb"), rustProtoLines(file, "grpc_client.pb"))
			if tc.refused != "" {
				if !d.Incompatible() || !slices.Contains(slices.Concat(d.Removed, d.Required), tc.refused) {
					t.Errorf("the Rust types: %+v\nwant %q refused", d, tc.refused)
				}
				return
			}
			wire, err := CompareProto(before, after)
			if err != nil || len(wire.Breaking) != 0 || len(wire.Added) == 0 {
				t.Fatalf("the gRPC contract refuses the change: %+v, %v", wire, err)
			}
			if d.Incompatible() || !slices.Contains(d.Added, tc.added) {
				t.Errorf("the Rust types: %+v\nwant %q as a compatible addition", d, tc.added)
			}
		})
	}
	t.Run("in the SDK", func(t *testing.T) {
		lines, err := SDKAPI(sdkWith(t, "rust", "src/lib.rs", "", ""), "rust")
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"grpc_client.pb.PutRequest.key field String",
			"grpc_client.pb generated-with tonic-build 0.11",
			client + "new method () -> Self",
			client + "max_decoding_message_size method (mut self) -> Self",
		} {
			if !slices.Contains(lines, want) {
				t.Errorf("the API of the SDK has no line %q", want)
			}
		}
	})
	for _, tc := range []struct{ name, file, old, text, refused string }{
		{"other options of the build", rustBuildFile, ".build_server(false)", ".build_server(true)", `"true"`},
		{"other contract", rustBuildFile, `("../../proto/objstore.proto",`, `("../../proto/old/objstore.proto",`, "old/objstore.proto"},
		{"other contract before the build", rustBuildFile, "    // Configure tonic", "    let proto_file = \"old.proto\";\n    // Configure tonic", `"let"`},
		{"build without its end", rustBuildFile, "    Ok(())\n}\n", "", `"Ok"`},
		{"other version of the generator", rustManifest, "tonic-build = \"0.11\"", "tonic-build = \"0.12\"", "tonic-build 0.11"},
		{"other version of the library", rustManifest, "tonic = \"0.11\"", "tonic = \"0.12\"", "tonic 0.11"},
		{"other version of the messages", rustManifest, "prost = \"0.12\"", "prost = \"0.13\"", "prost 0.12"},
		{"other options of the generator", rustManifest, "tonic-build = \"0.11\"", "tonic-build = { version = \"0.11\", default-features = false }", "default-features"},
		{"other source of the generator", rustManifest, "[build-dependencies]\n", "[patch.crates-io]\ntonic-build = { path = \"b\" }\n[build-dependencies]\n", "patch.crates-io.tonic-build"},
		{"other script", rustManifest, "[package]\n", "[package]\nbuild = \"generate.rs\"\n", "generate.rs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := SDKAPI(sdkWith(t, "rust", tc.file, tc.old, tc.text), "rust")
			wantErr(t, err, tc.file)
			wantErr(t, err, tc.refused)
		})
	}
	t.Run("no script", func(t *testing.T) {
		source := sdkWith(t, "rust", rustBuildFile, "", "")
		delete(source, rustBuildFile)
		_, err := SDKAPI(source, "rust")
		wantErr(t, err, rustBuildFile)
	})
	t.Run("another comment", func(t *testing.T) {
		if _, err := SDKAPI(sdkWith(t, "rust", rustBuildFile, "// Configure tonic", "// Tell tonic"), "rust"); err != nil {
			t.Error(err)
		}
	})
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

// TestCSharpImports changes what a file imports. Each type keeps the name that
// the API writes, but code compiled against another one no longer finds it.
func TestCSharpImports(t *testing.T) {
	const (
		types   = "namespace N.M { public class A { } }\nnamespace N.O { public class A { } }\n"
		field   = types + "namespace N { using N.M; public class C { public A F; } }"
		alias   = "using B = N.M.A;\n" + types + "namespace N.P { public interface C { B F(B b); } }"
		generic = "using B = System.Collections.Generic.List<N.M.A>;\n" + types + "public class C { public B F; }"
		names   = "using System.Text.Json.Serialization;\npublic class C { [JsonPropertyName(\"f\")] public int F; }"
		code    = "using System.Text.Json.Serialization;\n" + types + "namespace N { using N.M; public class C { [JsonConverter(typeof(A))] public int F; } }"
		kinds   = "namespace N.M { public enum K { X } }\nnamespace N.O { public enum K { X } }\n"
		first   = kinds + "namespace N { using V = N.M.K; public class C { public void F(int k = V.X) { } } }"
		logger  = "using Microsoft.Extensions.Logging;\npublic class C { public ILogger F; }"
	)
	source := func(text string) fstest.MapFS { return fstest.MapFS{"A.cs": {Data: []byte(text + "\n")}} }
	other := func(text string) string {
		text = strings.Replace(text, "using N.M;", "using N.O;", 1)
		return strings.Replace(strings.Replace(text, "= N.M.", "= N.O.", 1), "<N.M.", "<N.O.", 1)
	}
	for _, tc := range []struct {
		name, old, changed string
		// incompatible holds the line that the guard refuses. Empty means that
		// both are the same API.
		incompatible string
	}{
		{"other namespace", field, other(field), "N.C.F field N.M.A"},
		{"other target of an alias", alias, other(alias), "N.P.C.F(N:M:A) required-method N.M.A"},
		{"other type in the target of an alias", generic, other(generic), "C.F field System.Collections.Generic.List<N.M.A>"},
		{"other base", strings.Replace(field, "C {", "C : A {", 1), strings.Replace(other(field), "C {", "C : A {", 1), "N.C extends N.M.A"},
		{"other constraint", strings.Replace(field, "C {", "C<T> where T : A {", 1), strings.Replace(other(field), "C {", "C<T> where T : A {", 1), "N.C<T> constraint where T: N.M.A"},
		{"other type in an attribute", code, other(code), "N.C.F.json required-JsonConverter (typeof(N.M.A))"},
		{"other type of a default", first, other(first), "N.C.F(int).1 default N.M.K.X"},
		{"nearer type", field, strings.Replace(field, "public class C {", "public class A { } public class C {", 1), "N.C.F field N.M.A"},
		{"nested type", field, strings.Replace(field, "F;", "F; public class A { }", 1), "N.C.F field N.M.A"},

		{"name in full", field, strings.Replace(field, "A F", "N.M.A F", 1), ""},
		{"start of the namespace left out", field, strings.Replace(field, "A F", "M.A F", 1), ""},
		{"name from the root", field, strings.Replace(field, "A F", "global::N.M.A F", 1), ""},
		{"alias in place of the namespace", field, "using X = N.M;\n" + strings.Replace(field, "A F", "X::A F", 1), ""},
		{"alias in place of the type", field, "using X = N.M.A;\n" + strings.Replace(field, "A F", "X F", 1), ""},
		{"import for the file", field, "using N.M;\n" + strings.Replace(field, "using N.M; ", "", 1), ""},
		{"namespace for the file", field, "using N.M;\nnamespace N;\npublic class C { public A F; }", ""},
		{"import in one more namespace", logger, "using System;\n" + logger, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			changed := source(tc.changed)
			if tc.name == "namespace for the file" { // it takes a file of its own
				changed["B.cs"] = &fstest.MapFile{Data: []byte(types)}
			}
			if tc.incompatible != "" {
				old, err := SDKAPI(source(tc.old), "csharp")
				if err != nil || !slices.Contains(old, tc.incompatible) {
					t.Fatalf("the API is %q, %v, without %q", old, err, tc.incompatible)
				}
				now, err := SDKAPI(changed, "csharp")
				if err != nil {
					t.Fatal(err)
				}
				if d := CompareLines(old, now); !slices.Contains(d.Removed, tc.incompatible) {
					t.Errorf("the change is %+v, want %q refused", d, tc.incompatible)
				}
				return
			}
			old, err := SDKAPI(source(tc.old), "csharp")
			if err != nil {
				t.Fatal(err)
			}
			now, err := SDKAPI(changed, "csharp")
			if err != nil || !slices.Equal(old, now) {
				t.Errorf("the API is\n%s\n%v\nwant\n%s", strings.Join(now, "\n"), err, strings.Join(old, "\n"))
			}
		})
	}

	for _, tc := range []struct{ name, source, refused string }{
		{"type of an unknown namespace", "using X.Y;\npublic class C { public Z F; }", `the namespace of "Z"`},
		{"other namespace for a known type", strings.Replace(logger, "Microsoft.Extensions.Logging", "X.Y", 1), `the namespace of "ILogger"`},
		{"two namespaces with the type", types + "namespace N { using N.M; using N.O; public class C { public A F; } }", "N.M.A or N.O.A"},
		{"type in an unknown one", "using X.Y;\npublic class C { public Z.W F; }", `the namespace of "Z.W"`},
		{"alias for an attribute", "using P = System.ObsoleteAttribute;\npublic class C { [P] public int F; }", "[P]"},
		{"attribute of another library", strings.Replace(names, "[Json", "[X.Json", 1), "[X.JsonPropertyName]"},
		{"attribute of an unknown namespace", strings.Replace(names, "System.Text.Json.Serialization", "X.Y", 1), "JsonPropertyNameAttribute"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantRead(t, source(tc.source), "csharp", tc.refused, "")
		})
	}
	t.Run("not public", func(t *testing.T) {
		t.Parallel()
		wantRead(t, source("using X.Y;\npublic static class C { internal static Z F(Z z) { } private Z g; }"), "csharp", "", "C static-class")
	})
	t.Run("imports for every file", func(t *testing.T) {
		t.Parallel()
		files := func(target string) fstest.MapFS {
			return fstest.MapFS{
				"A.cs": {Data: []byte("public class C { public B F; }\n")},
				"B.cs": {Data: []byte("global using B = " + target + ";\n" + types)},
			}
		}
		wantChange(t, "csharp", files("N.M.A"), files("N.O.A"), "C.F field N.M.A")
	})
	t.Run("imports of the project", func(t *testing.T) {
		t.Parallel()
		files := csharpSource("A.csproj", "<ImplicitUsings>enable</ImplicitUsings>")
		files["A.cs"].Data = []byte("public class A { public Task F; }\n")
		wantRead(t, files, "csharp", "", "A class; A.F field System.Threading.Tasks.Task; A.new() constructor; assembly name A; assembly package A")
		files["A.cs"].Data = []byte("public class A { public Z F; }\n")
		wantRead(t, files, "csharp", `the namespace of "Z"`, "")
	})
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
// TestCSharpGenerated checks that the guard refuses a project that no longer
// generates a public type from a .proto file.
func TestCSharpGenerated(t *testing.T) {
	const (
		file   = `<Protobuf Include="../../proto/a.proto" `
		client = file + `GrpcServices="Client" />`
		line   = "assembly protobuf ../../proto/a.proto "
	)
	for _, tc := range []struct {
		name, old, changed string
		// incompatible holds the line that the guard refuses. Empty means that
		// the change is an addition.
		incompatible string
	}{
		{"hidden types", client, file + `GrpcServices="Client" Access="Internal" />`, line + "Access Public"},
		{"hidden types by an element", client, file + `GrpcServices="Client"><Access>Internal</Access></Protobuf>`, line + "Access Public"},
		{"hidden client", client, file + `GrpcServices="Client" Access="Internal" />`, line + "GrpcServices Client"},
		{"no client", client, file + `GrpcServices="None" />`, line + "GrpcServices Client"},
		{"server for the client", client, file + `GrpcServices="Server" />`, line + "GrpcServices Client"},
		{"no server any more", file + "/>", client, line + "GrpcServices Server"},
		{"no item", client, "", line + "Access Public"},
		{"other file", client, strings.Replace(client, "a.proto", "b.proto", 1), line + "Access Public"},
		{"server as well", client, file + "/>", ""},
		{"client where there was none", file + `GrpcServices="None" />`, client, ""},
		{"types that were hidden", file + `Access="Internal" />`, file + "/>", ""},
		{"one more file", client, client + strings.Replace(client, "a.proto", "b.proto", 1), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantChange(t, "csharp", csharpProtobuf(tc.old), csharpProtobuf(tc.changed), tc.incompatible)
		})
	}
}

// TestCSharpGeneratedForms checks how the reader takes the settings of a
// Protobuf item, and which it refuses.
func TestCSharpGeneratedForms(t *testing.T) {
	const (
		start = `<Protobuf Include="../../proto/a.proto" `
		class = "A class; A.new() constructor; assembly name A; assembly package A"
		line  = "; assembly protobuf ../../proto/a.proto "
		all   = class + line + "Access Public" + line + "GrpcServices Client" + line + "GrpcServices Server"
	)
	for _, tc := range []struct {
		name, items string
		// refused holds the text of an error. Without it, lines has the API.
		refused, lines string
	}{
		{"defaults", start + "/>", "", all},
		{"defaults written out", start + `Access="Public" GrpcServices="Both" />`, "", all},
		{"elements", start + "><Access>Public</Access><GrpcServices>Both</GrpcServices></Protobuf>", "", all},
		{"longer path", `<Protobuf Include="../../proto/./a.proto" />`, "", all},
		{"hidden", start + `Access="Internal" />`, "", class},
		{"access in other letters", start + `Access="internal" />`, `Access="internal"`, ""},
		{"access from a property", start + `Access="$(A)" />`, `Access="$(A)"`, ""},
		{"services in other letters", start + `GrpcServices="client" />`, `GrpcServices="client"`, ""},
		{"options of the compiler", start + `OutputOptions="internal_access" />`, "OutputOptions=", ""},
		{"options in an element", start + "><GrpcOutputOptions>no_client</GrpcOutputOptions></Protobuf>", "GrpcOutputOptions=", ""},
		{"code that is not compiled", start + `CompileOutputs="false" />`, "CompileOutputs=", ""},
		{"condition", start + `Condition="'$(A)' == ''" />`, "Condition=", ""},
		{"condition of an element", start + `><Access Condition="'$(A)' == ''">Internal</Access></Protobuf>`, "<Access>", ""},
		{"condition of the group", `</ItemGroup><ItemGroup Condition="'$(A)' == ''">` + start + "/>", "the group of a Protobuf item", ""},
		{"setting given twice", start + `Access="Public"><Access>Internal</Access></Protobuf>`, `Access="Internal"`, ""},
		{"item given twice", start + "/>" + start + `Access="Internal" />`, "two Protobuf items", ""},
		{"changed later", start + `/><Protobuf Update="../../proto/a.proto" Access="Internal" />`, "Update=", ""},
		{"removed later", start + `/><Protobuf Remove="../../proto/a.proto" />`, "Remove=", ""},
		{"several files", `<Protobuf Include="../../proto/*.proto" />`, "*.proto", ""},
		{"file that is not in the contract", `<Protobuf Include="a.proto" />`, `Include="a.proto"`, ""},
		{"no file", "<Protobuf />", "without Include", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantRead(t, csharpProtobuf(tc.items), "csharp", tc.refused, tc.lines)
		})
	}
}

// TestCSharpEnumValues reads the number of each value, which callers store.
func TestCSharpEnumValues(t *testing.T) {
	for _, tc := range []struct{ name, values, refused, lines string }{
		{"counted", "A, B", "", "E.A value 0; E.B value 1"},
		{"after a value", "A = 10, B, C = 20", "", "E.A value 10; E.B value 11; E.C value 20"},
		{"the same in another order", "C = 20, B, A = 10", "", "E.A value 10; E.B value 21; E.C value 20"},
		{"other forms", "A = 0x1_0UL, B, C = -5, D, F = 010, G = 0b11u", "",
			"E.A value 16; E.B value 17; E.C value -5; E.D value -4; E.F value 10; E.G value 3"},
		{"attribute", "[Old] A = 2, [Old] B", "", "E.A value 2; E.B value 3"},
		{"other value", "A = 1, B = A", "the number of a value", ""},
		{"expression", "A = 1 | 2, B", "the number of a value", ""},
		{"no value", "A = , B", "the number of a value", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := fstest.MapFS{"A.cs": {Data: []byte("public enum E { " + tc.values + " }\n")}}
			wantRead(t, source, "csharp", tc.refused, "E enum; "+tc.lines)
		})
	}
}

// csharpProtobuf returns an SDK with one class and a project with items.
func csharpProtobuf(items string) fstest.MapFS {
	return csharpSource("A.csproj", "</PropertyGroup><ItemGroup>"+items+"</ItemGroup><PropertyGroup>")
}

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

// TestCSharpDefaults reads the values that the compiler copies into the code of
// a caller: the defaults of parameters and the public constants.
func TestCSharpDefaults(t *testing.T) {
	source := func(member string) fstest.MapFS {
		return fstest.MapFS{"A.cs": {Data: []byte("public class A { " + member + " }\npublic enum E { X, Y }\n")}}
	}
	for _, tc := range []struct{ name, old, changed, incompatible string }{
		{"text", `public void F(string b = "x") { }`, `public void F(string b = "y") { }`, `A.F(string).1 default "x"`},
		{"value of an enum", "public A(E e = E.X) { }", "public A(E e = E.Y) { }", "A.new(E).1 default E.X"},
		{"constant", "public const int B = 1;", "public const int B = -2;", "A.B value 1"},
		{"default without its type", "public void F(T b = default(T)) { }", "public void F(T b = default) { }\npublic int C;", ""},
		{"parameter that gets a default", "public void F(int b) { }", "public void F(int b = 1) { }", ""},
		{"first value", "public int B { get; set; } = 3;", "public int B { get; set; } = 4;", "A.B default 3"},
		{"first value of a field", "public static readonly E B = E.X;", "public static readonly E B = E.Y;", "A.B default E.X"},
		{"first value that is taken away", "public int B { get; set; } = 3;", "public int B { get; set; }", "A.B default 3"},
		{"first value that is made", "public T B { get; } = new() { C = 1 };", "public T B { get; } = new() { C = 2 };", "A.B default new(){C = 1}"},
		{"first value of a private property", "", "private int B { get; set; } = C; private const int C = 1; public int D;", ""},
		{"private method", "", "private void F(int b = C) { } private const int C = 1; public int D;", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantChange(t, "csharp", source(tc.old), source(tc.changed), tc.incompatible)
		})
	}
	for _, value := range []string{"C", "C.D", "(E)1", "1 + E.X", "E.X | E.Y", "nameof(A)", "default(T) + 1", `$"{C}"`} {
		t.Run(value, func(t *testing.T) {
			wantRead(t, source("public void F(int b = "+value+") { }"), "csharp", "a default", "")
		})
	}
	for _, member := range []string{"public int B { get; } = C;", "public int B = C.D;"} {
		t.Run(member, func(t *testing.T) { wantRead(t, source(member), "csharp", "a default", "") })
	}
	t.Run("attribute", func(t *testing.T) {
		wantRead(t, source("public void F([Optional, DefaultParameterValue(1)] int b) { }"), "csharp", "a default", "")
	})
}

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

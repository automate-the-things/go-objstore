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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// protoTree copies the .proto file and its baselines to a new tree.
func protoTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, file := range []string{ProtoSourceFile, ProtoSumFile, ProtoFile} {
		writeFile(t, filepath.Join(root, file), readFile(t, filepath.Join("../..", file)))
	}
	return root
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// editProto adds a message to the .proto file and generates nothing.
func editProto(t *testing.T, root string) {
	t.Helper()
	name := filepath.Join(root, ProtoSourceFile)
	writeFile(t, name, readFile(t, name)+"\nmessage NotGenerated {}\n")
}

func TestCheckProtoSource(t *testing.T) {
	t.Parallel()
	root := protoTree(t)
	if err := CheckProtoSource(root); err != nil {
		t.Fatal(err)
	}
	editProto(t, root)
	err := CheckProtoSource(root)
	if !errors.Is(err, errProtoSource) {
		t.Fatalf("got %v, want %v", err, errProtoSource)
	}
	wantErr(t, err, generateProto)

	if err := os.Remove(filepath.Join(root, ProtoSumFile)); err != nil {
		t.Fatal(err)
	}
	wantErr(t, CheckProtoSource(root), ProtoSumFile)
	wantErr(t, CheckProtoSource(t.TempDir()), ProtoSourceFile)
}

// TestStaleGeneratedCode changes the .proto file and commits its new checksum,
// but no new generated code. This must fail without protoc.
func TestStaleGeneratedCode(t *testing.T) {
	t.Parallel()
	const (
		stale  = "" // the source is read and differs from the generated code
		option = "option go_package"
	)
	for _, tc := range []struct{ name, old, text, want string }{
		{"new message", option, "message NotGenerated {}\n" + option, stale},
		{"new enum", option, "enum NotGenerated { NONE = 0; }\n" + option, stale},
		{"renamed package", "package objstore.v1;", "package objstore.v2;", stale},
		{"renamed Go package", "api/proto;objstorepb", "api/proto;objstorev1", stale},
		{"changed type", "message GetRequest {", "message GetRequest {\n  int64 extra = 9;", stale},
		{"new nested message", "message GetRequest {", "message GetRequest {\n  message Part { Part next = 1; }", stale},
		{"new field of a oneof", "oneof payload {", "oneof payload {\n    bytes extra = 9;", stale},
		{"renamed oneof", "oneof payload {", "oneof content {", stale},
		{"changed map", "map<string, string> custom", "map<string, bytes> custom", stale},
		{"changed number", "custom = 6;", "custom = 60;", stale},
		{"removed RPC", "rpc Exists(ExistsRequest) returns (ExistsResponse);", "", stale},
		{"changed stream", "returns (stream GetResponse)", "returns (GetResponse)", stale},
		{"changed response", "returns (ExistsResponse)", "returns (GetResponse)", stale},
		{"new field of an imported type", "message GetRequest {", "message GetRequest {\n  google.protobuf.Timestamp extra = 9;", stale},
		{"changed syntax", `"proto3"`, `"proto2"`, stale},

		{"import", option, "import \"other.proto\";\n" + option, "an import"},
		{"public import", "import \"", "import public \"", "a string"},
		{"extension", option, "extend GetRequest {}\n" + option, "an item"},
		{"other option", option, "option java_package = \"a\";\n" + option, "an option"},
		{"field option", "custom = 6;", "custom = 6 [deprecated = true];", protoField},
		{"optional field", "message GetRequest {", "message GetRequest {\n  optional int64 extra = 9;", stale},
		{"optional field of a oneof", "oneof payload {", "oneof payload {\n    optional bytes extra = 9;", protoField},
		{"optional map", "map<string, string> custom", "optional map<string, string> custom", protoField},
		{"reserved number", "message GetRequest {", "message GetRequest {\n  reserved 9;", protoField},
		{"message option", "message GetRequest {", "message GetRequest {\n  option deprecated = true;", protoField},
		{"unknown type", "message GetRequest {", "message GetRequest {\n  Missing extra = 9;", "a type"},
		{"map without a value", "map<string, string> custom", "map<string> custom", "a map"},
		{"RPC with options", "returns (ExistsResponse);", "returns (ExistsResponse) {}", "an RPC"},
		{"syntax without a string", `"proto3"`, "proto3", "a string"},
		{"string with a wrong escape", `"proto3"`, `"\q"`, "a string"},
		{"repeated number", "custom = 6;", "custom = 1;", ProtoSourceFile},
		{"no end", "message GetRequest {", "message GetRequest {{", "has no end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := protoTree(t)
			name := filepath.Join(root, ProtoSourceFile)
			source := readFile(t, name)
			if !strings.Contains(source, tc.old) {
				t.Fatalf("%s does not hold %q", ProtoSourceFile, tc.old)
			}
			writeFile(t, name, strings.Replace(source, tc.old, tc.text, 1))
			sum, err := protoSum(root)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(root, ProtoSumFile), sum)
			err = CheckProtoSource(root)
			if errors.Is(err, errNotGenerated) != (tc.want == stale) {
				t.Fatalf("got %v, want a contract that differs: %v", err, tc.want == stale)
			}
			wantErr(t, err, tc.want)
		})
	}
}

// TestProtoExplicitPresence adds a message with optional fields to the .proto
// file. The source must read as protoc compiles it, equal the code generated
// from it, and be an addition to the released contract.
func TestProtoExplicitPresence(t *testing.T) {
	t.Parallel()
	root := protoTree(t)
	name := filepath.Join(root, ProtoSourceFile)
	writeFile(t, name, readFile(t, name)+`
message ExplicitPresence {
  optional int64 count = 1;
  optional GetRequest request = 2;
  oneof _count {
    string text = 3;
    bytes data = 4;
  }
  optional bool _flag = 5;
  string plain = 6;
}
`)
	message := &descriptorpb.DescriptorProto{}
	if err := prototext.Unmarshal([]byte(`
		name: "ExplicitPresence"
		field { name: "count" number: 1 label: LABEL_OPTIONAL type: TYPE_INT64 json_name: "count" proto3_optional: true oneof_index: 1 }
		field { name: "request" number: 2 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".objstore.v1.GetRequest" json_name: "request" proto3_optional: true oneof_index: 2 }
		field { name: "text" number: 3 label: LABEL_OPTIONAL type: TYPE_STRING json_name: "text" oneof_index: 0 }
		field { name: "data" number: 4 label: LABEL_OPTIONAL type: TYPE_BYTES json_name: "data" oneof_index: 0 }
		field { name: "_flag" number: 5 label: LABEL_OPTIONAL type: TYPE_BOOL json_name: "Flag" proto3_optional: true oneof_index: 3 }
		field { name: "plain" number: 6 label: LABEL_OPTIONAL type: TYPE_STRING json_name: "plain" }
		oneof_decl { name: "_count" }
		oneof_decl { name: "X_count" }
		oneof_decl { name: "_request" }
		oneof_decl { name: "X_flag" }
	`), message); err != nil {
		t.Fatal(err)
	}
	released, err := ProtoSet()
	if err != nil {
		t.Fatal(err)
	}
	generated, ok := proto.Clone(released).(*descriptorpb.FileDescriptorSet)
	if !ok {
		t.Fatal("the clone has another type")
	}
	file := generated.GetFile()[len(generated.GetFile())-1]
	file.MessageType = append(file.MessageType, message)

	source, err := readProto(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkGenerated(source, generated); err != nil {
		t.Errorf("%v\ngot %v\nwant %v", err, source.GetMessageType()[len(source.GetMessageType())-1], message)
	}
	if _, err := exec.LookPath("protoc"); err == nil {
		compiled, err := compileProto(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkGenerated(compiled, generated); err != nil {
			t.Errorf("protoc: %v", err)
		}
	}

	difference, err := CompareProto(released, generated)
	if err != nil {
		t.Fatal(err)
	}
	if difference.Empty() || difference.Incompatible() {
		t.Errorf("a new message with optional fields is no addition: %v", difference)
	}
}

func TestRecordProtoSource(t *testing.T) {
	set, err := ProtoSet()
	if err != nil {
		t.Fatal(err)
	}
	generated := set.GetFile()[len(set.GetFile())-1]
	larger, ok := proto.Clone(generated).(*descriptorpb.FileDescriptorProto)
	if !ok {
		t.Fatal("the clone has another type")
	}
	larger.MessageType = append(larger.MessageType, &descriptorpb.DescriptorProto{Name: new("NotGenerated")})
	oldContract, err := marshalProto(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{larger}})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		change func(t *testing.T, root string)
		// source is what protoc gives. With nil it must not run.
		source   *descriptorpb.FileDescriptorProto
		want     error
		recorded bool
	}{
		{"no change", func(*testing.T, string) {}, nil, nil, true},
		{"source changed, not generated", editProto, larger, errNotGenerated, false},
		{"source changed, same contract", editProto, generated, nil, true},
		{"no checksum yet", func(t *testing.T, root string) {
			t.Helper()
			if err := os.Remove(filepath.Join(root, ProtoSumFile)); err != nil {
				t.Fatal(err)
			}
		}, generated, nil, true},
		{"generated code changed, source did not", func(t *testing.T, root string) {
			t.Helper()
			writeFile(t, filepath.Join(root, ProtoFile), string(oldContract))
		}, larger, errNotGenerated, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := protoTree(t)
			tc.change(t, root)
			err := recordProtoSource(root, func() (*descriptorpb.FileDescriptorProto, error) {
				if tc.source == nil {
					t.Error("protoc runs without a change")
				}
				return tc.source, nil
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if err := checkProtoSum(root); (err == nil) != tc.recorded {
				t.Errorf("after the update: %v, want the checksum recorded: %v", err, tc.recorded)
			}
		})
	}
}

// TestCompileProto compares the real .proto file with the generated code, as
// protoc reads it. TestCheckProtoSource does so without protoc.
func TestCompileProto(t *testing.T) {
	if _, err := exec.LookPath("protoc"); err != nil {
		t.Skip("protoc is not installed")
	}
	set, err := ProtoSet()
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileProto(t.Context(), "../..")
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(got, set.GetFile()[len(set.GetFile())-1]) {
		t.Errorf("%s and the generated code differ: run %s", ProtoSourceFile, generateProto)
	}

	root := protoTree(t)
	editProto(t, root)
	if err := RecordProtoSource(t.Context(), root); !errors.Is(err, errNotGenerated) {
		t.Errorf("got %v, want %v", err, errNotGenerated)
	}
	writeFile(t, filepath.Join(root, ProtoSourceFile), strings.Repeat("}", 3))
	if _, err := compileProto(t.Context(), root); err == nil {
		t.Error("a source with a syntax error: no error")
	}
}

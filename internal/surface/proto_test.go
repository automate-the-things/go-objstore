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
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
)

// TestProto compares the contract in the generated code with the committed one,
// and the .proto file with the one the generated code was compared with.
func TestProto(t *testing.T) {
	if *update {
		if err := RecordProto(t.Context(), "../.."); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckProtoSource("../.."); err != nil {
		t.Fatal(err)
	}
	g, err := ProtoGuard()
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Run("../..", false); err != nil {
		t.Error(err)
	}
}

// TestRecordProto updates the baseline and the checksum of a changed source. A
// refused update must leave the bytes of both.
func TestRecordProto(t *testing.T) {
	t.Parallel()
	current, err := ProtoSet()
	if err != nil {
		t.Fatal(err)
	}
	// with returns the contract with a message more or an RPC less.
	with := func(change func(file *descriptorpb.FileDescriptorProto)) string {
		set, ok := proto.Clone(current).(*descriptorpb.FileDescriptorSet)
		if !ok {
			t.Fatal("the clone has another type")
		}
		change(set.GetFile()[len(set.GetFile())-1])
		data, err := marshalProto(set)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	larger := with(func(file *descriptorpb.FileDescriptorProto) {
		file.MessageType = append(file.MessageType, &descriptorpb.DescriptorProto{Name: new("Removed")})
	})
	smaller := with(func(file *descriptorpb.FileDescriptorProto) {
		service := file.GetService()[0]
		service.Method = service.GetMethod()[1:]
	})
	accept := func(root string) error {
		return recordProtoSource(root, func() (*descriptorpb.FileDescriptorProto, error) { return readProto(root) })
	}
	refuse := func(string) error { return errNotGenerated }

	for _, tc := range []struct {
		name, version, committed string
		source                   func(root string) error
		want                     string // the text of the refusal
	}{
		{"incompatible under the freeze", "1.0.0", larger, accept, "is frozen"},
		{"unreadable baseline under the freeze", "1.0.0", "no descriptor", accept, "cannot be compared"},
		{"version that is none", "one", larger, accept, versionFile},
		{"source that was not generated", "0.9.0-alpha", larger, refuse, errNotGenerated.Error()},
		{"incompatible before the freeze", "0.9.0-alpha", larger, accept, ""},
		{"compatible under the freeze", "1.0.0", smaller, accept, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := protoTree(t)
			const stale = "an old checksum\n"
			writeFile(t, filepath.Join(root, versionFile), tc.version+"\n")
			writeFile(t, filepath.Join(root, ProtoSumFile), stale)
			writeFile(t, filepath.Join(root, ProtoFile), tc.committed)
			commitAll(t, root, true)

			guard, err := ProtoGuard()
			if err != nil {
				t.Fatal(err)
			}
			err = recordProto(guard, root, tc.source)
			sum, set := readFile(t, filepath.Join(root, ProtoSumFile)), readFile(t, filepath.Join(root, ProtoFile))
			if tc.want != "" {
				wantErr(t, err, tc.want)
				if sum != stale || set != tc.committed {
					t.Errorf("the refused update writes the checksum: %t, the baseline: %t", sum != stale, set != tc.committed)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := checkProtoSum(root); err != nil {
				t.Error(err)
			}
			if set != string(guard.Current) {
				t.Error("the accepted update does not write the baseline")
			}
		})
	}
}

func TestProtoCheck(t *testing.T) {
	t.Parallel()
	const (
		one = `file { name: "p.proto" package: "p" syntax: "proto3" message_type { name: "A" } }`
		two = `file { name: "p.proto" package: "p" syntax: "proto3" message_type { name: "A" } message_type { name: "B" } }`
	)
	for _, tc := range []struct {
		name, old, current string
		want               []string
	}{
		{"same", one, one, nil},
		{"incompatible", two, one, []string{"gRPC contract has an incompatible change", "message p.B removed", "make surface-update", ProtoFile}},
		{"additive", one, two, []string{"gRPC contract has a compatible addition", "message p.B", "make surface-update", ProtoFile}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			committed, err := marshalProto(parseProtoSet(t, tc.old))
			if err != nil {
				t.Fatal(err)
			}
			err = checkProtoAt(t, committed, tc.current)
			if tc.want == nil && err != nil {
				t.Fatalf("got %v, want no error", err)
			}
			for _, text := range tc.want {
				wantErr(t, err, text)
			}
		})
	}
	t.Run("damaged file", func(t *testing.T) {
		wantErr(t, checkProtoAt(t, []byte("damaged"), one), ProtoFile)
	})
}

// TestProtoRegistered changes the contract and leaves the generated server as
// it is, as when only objstore.pb.go is written again.
func TestProtoRegistered(t *testing.T) {
	var server registrar
	objstorepb.RegisterObjectStoreServer(&server, objstorepb.UnimplementedObjectStoreServer{})
	type rpc = descriptorpb.MethodDescriptorProto
	// edit changes the RPC with the name, and keeps the name.
	edit := func(name string, change func(*rpc)) func(*descriptorpb.FileDescriptorProto) {
		return func(f *descriptorpb.FileDescriptorProto) {
			methods := f.GetService()[0].GetMethod()
			change(methods[slices.IndexFunc(methods, func(m *rpc) bool { return m.GetName() == name })])
		}
	}
	const other = ".objstore.v1.HealthResponse"
	for _, tc := range []struct {
		name   string
		change func(*descriptorpb.FileDescriptorProto)
		want   []string
	}{
		{"same", func(*descriptorpb.FileDescriptorProto) {}, nil},
		{"an RPC added", func(f *descriptorpb.FileDescriptorProto) {
			added := proto.CloneOf(f.GetService()[0].GetMethod()[0])
			added.Name = new("Rename")
			f.Service[0].Method = append(f.Service[0].Method, added)
		}, []string{`only in the contract: ["objstore.v1.ObjectStore.Rename(`, "only on the server: []"}},
		{"an RPC removed", func(f *descriptorpb.FileDescriptorProto) {
			f.Service[0].Method = slices.DeleteFunc(f.Service[0].Method, func(m *rpc) bool { return m.GetName() == "Exists" })
		}, []string{"only in the contract: []", `only on the server: ["objstore.v1.ObjectStore.Exists(`}},
		{"a service added", func(f *descriptorpb.FileDescriptorProto) {
			added := proto.CloneOf(f.GetService()[0])
			added.Name = new("Second")
			f.Service = append(f.Service, added)
		}, []string{"objstore.v1.Second.Get("}},
		{
			"now a client stream", edit("Exists", func(m *rpc) { m.ClientStreaming = new(true) }),
			[]string{"Exists(stream objstore.v1.ExistsRequest)", "Exists(objstore.v1.ExistsRequest)"},
		},
		{
			"no longer a server stream", edit("Get", func(m *rpc) { m.ServerStreaming = nil }),
			[]string{"returns (objstore.v1.GetResponse)", "returns (stream objstore.v1.GetResponse)"},
		},
		{
			"another response", edit("Exists", func(m *rpc) { m.OutputType = new(other) }),
			[]string{"returns (objstore.v1.HealthResponse)", "returns (objstore.v1.ExistsResponse)"},
		},
		{
			"another request", edit("Exists", func(m *rpc) { m.InputType = new(other) }),
			[]string{"Exists(objstore.v1.HealthResponse)", "Exists(objstore.v1.ExistsRequest)"},
		},
		{
			"another streamed response", edit("Get", func(m *rpc) { m.OutputType = new(other) }),
			[]string{"returns (stream objstore.v1.HealthResponse)", "returns (stream objstore.v1.GetResponse)"},
		},
		{
			"another request of a server stream", edit("Get", func(m *rpc) { m.InputType = new(other) }),
			[]string{"Get(objstore.v1.HealthResponse)", "Get(objstore.v1.GetRequest)"},
		},
		{
			"another streamed request", edit("PutStream", func(m *rpc) { m.InputType = new(other) }),
			[]string{"PutStream(stream objstore.v1.HealthResponse)", "PutStream(stream objstore.v1.PutStreamRequest)"},
		},
		{
			"another response of a client stream", edit("PutStream", func(m *rpc) { m.OutputType = new(other) }),
			[]string{"returns (objstore.v1.HealthResponse)", "returns (objstore.v1.PutResponse)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract := protodesc.ToFileDescriptorProto(objstorepb.File_objstore_proto)
			tc.change(contract)
			file, err := protodesc.NewFile(contract, protoregistry.GlobalFiles)
			if err != nil {
				t.Fatal(err)
			}
			err = checkRegistered(server, file.Services())
			if tc.want == nil {
				if err != nil {
					t.Error(err)
				}
				return
			}
			for _, text := range append(tc.want, generateProto) {
				wantErr(t, err, text)
			}
		})
	}
}

// TestRegisteredRPCs covers the forms of a stream that the contract does not
// use, and handlers whose messages cannot be read.
func TestRegisteredRPCs(t *testing.T) {
	type (
		request  = objstorepb.ExistsRequest
		response = objstorepb.ExistsResponse
	)
	stream := func(handler any) *grpc.ServiceDesc {
		return &grpc.ServiceDesc{ServiceName: "p.S", HandlerType: handler, Streams: []grpc.StreamDesc{
			{StreamName: "Watch", ClientStreams: true, ServerStreams: true},
		}}
	}
	got, err := registeredRPCs(stream((*interface {
		Watch(stream grpc.BidiStreamingServer[request, response]) error
	})(nil)))
	want := []string{"p.S.Watch(stream objstore.v1.ExistsRequest) returns (stream objstore.v1.ExistsResponse)"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q and %v, want %q", got, err, want)
	}
	for name, service := range map[string]*grpc.ServiceDesc{
		"no method": stream((*interface{ Other() })(nil)),
		"no stream": stream((*interface{ Watch(request *request) error })(nil)),
		"a stream without a use": stream((*interface {
			Watch(stream grpc.ServerStream) error
		})(nil)),
		"no message": {
			ServiceName: "p.S", HandlerType: (*interface {
				Get(key *string) (string, error)
			})(nil),
			Methods: []grpc.MethodDesc{{MethodName: "Get"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkRegistered([]*grpc.ServiceDesc{service}, objstorepb.File_objstore_proto.Services())
			if !errors.Is(err, errNoSignature) {
				t.Errorf("got %v, want %v", err, errNoSignature)
			}
		})
	}
}

// checkProtoAt runs the guard for the contract current in a tree with the
// baseline committed.
func checkProtoAt(t *testing.T, committed []byte, current string) error {
	t.Helper()
	g, err := protoGuard(parseProtoSet(t, current))
	if err != nil {
		t.Fatal(err)
	}
	return g.Run(guardTree(t, "0.9.0-alpha", ProtoFile, committed), false)
}

// TestProtoSnapshot checks what the baseline must have: the imports, the JSON
// names the comparison reads, no source information, and stable bytes.
func TestProtoSnapshot(t *testing.T) {
	var runs [2][]byte
	for i := range runs {
		set, err := ProtoSet()
		if err != nil {
			t.Fatal(err)
		}
		var files []string
		for _, f := range set.GetFile() {
			files = append(files, f.GetName())
			if f.GetSourceCodeInfo() != nil {
				t.Errorf("%s has source information", f.GetName())
			}
			for _, m := range f.GetMessageType() {
				for _, field := range m.GetField() {
					if field.JsonName == nil {
						t.Errorf("%s.%s has no JSON name", m.GetName(), field.GetName())
					}
				}
			}
		}
		if want := []string{"google/protobuf/timestamp.proto", "objstore.proto"}; !slices.Equal(files, want) {
			t.Errorf("files %q, want %q", files, want)
		}
		if runs[i], err = marshalProto(set); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(runs[0], runs[1]) {
		t.Error("two runs give different bytes")
	}
}

// protoMap is the entry message of the map field in protoFixture.
const protoMap = `nested_type {
      name: "TagsEntry" options { map_entry: true }
      field { name: "key" number: 1 label: LABEL_OPTIONAL type: TYPE_STRING }
      field { name: "value" number: 2 label: LABEL_OPTIONAL type: TYPE_STRING }
    }`

// protoOptions are the options of the file in protoFixture.
const protoOptions = `options { go_package: "example.com/api;pb" csharp_namespace: "Example.Api" }`

// protoFixture is a small contract with every kind of element.
const protoFixture = `
file {
  name: "p.proto" package: "p.v1" syntax: "proto3" ` + protoOptions + `
  message_type {
    name: "Req"
    field { name: "tags" number: 20 label: LABEL_REPEATED type: TYPE_MESSAGE type_name: ".p.v1.Req.TagsEntry" }
    ` + protoMap + `
    field { name: "key" number: 1 label: LABEL_OPTIONAL type: TYPE_STRING }
    field { name: "size" number: 2 label: LABEL_OPTIONAL type: TYPE_INT64 }
    field { name: "mode" number: 3 label: LABEL_OPTIONAL type: TYPE_ENUM type_name: ".p.v1.Mode" }
    field { name: "text" number: 4 label: LABEL_OPTIONAL type: TYPE_STRING oneof_index: 0 }
    field { name: "part" number: 5 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".p.v1.Req.Part" }
    oneof_decl { name: "body" }
    nested_type { name: "Part" }
    enum_type { name: "State" value { name: "IDLE" number: 0 } }
    reserved_range { start: 10 end: 13 }
    reserved_name: "old"
  }
  message_type { name: "Resp" }
  enum_type {
    name: "Mode"
    value { name: "FAST" number: 0 }
    value { name: "SAFE" number: 1 }
    reserved_range { start: 5 end: 6 }
    reserved_name: "SLOW"
  }
  service {
    name: "Store"
    method { name: "Get" input_type: ".p.v1.Req" output_type: ".p.v1.Resp" server_streaming: true }
    method { name: "Put" input_type: ".p.v1.Req" output_type: ".p.v1.Resp" }
  }
}`

func parseProtoSet(t *testing.T, text string) *descriptorpb.FileDescriptorSet {
	t.Helper()
	set := &descriptorpb.FileDescriptorSet{}
	if err := prototext.Unmarshal([]byte(text), set); err != nil {
		t.Fatal(err)
	}
	return set
}

// TestProtoCompare changes the fixture by replacing text in it. The pairs of
// edit are the old and the new text, one after the other.
func TestProtoCompare(t *testing.T) {
	const (
		sizeField = `field { name: "size" number: 2 label: LABEL_OPTIONAL type: TYPE_INT64 }`
		putRPC    = `method { name: "Put" input_type: ".p.v1.Req" output_type: ".p.v1.Resp" }`
		oneof     = `oneof_decl { name: "body" }`
		field     = `field { label: LABEL_OPTIONAL type: TYPE_STRING `
	)
	for _, tc := range []struct {
		name string
		edit []string
		want ProtoDiff
	}{
		{"same", nil, ProtoDiff{}},
		{"removed field", []string{sizeField, ""}, ProtoDiff{Breaking: []string{"field p.v1.Req.size removed"}}},
		{
			"removed and reserved field",
			[]string{sizeField, `reserved_range { start: 2 end: 3 } reserved_name: "size"`},
			ProtoDiff{
				Breaking: []string{"field p.v1.Req.size removed"},
				Added:    []string{"message p.v1.Req: reserves 2", "message p.v1.Req: reserves the name size"},
			},
		},
		{
			"renamed field",
			[]string{`"size"`, `"length"`},
			ProtoDiff{Breaking: []string{"field p.v1.Req.size renamed to length"}},
		},
		{
			"renamed and retyped field",
			[]string{sizeField, field + `name: "length" number: 2 }`},
			ProtoDiff{Breaking: []string{
				"field p.v1.Req.size renamed to length",
				"field p.v1.Req.size: type changed from int64 to string",
			}},
		},
		{
			"renumbered field",
			[]string{`"size" number: 2`, `"size" number: 7`},
			ProtoDiff{Breaking: []string{"field p.v1.Req.size renumbered from 2 to 7"}},
		},
		{
			"changed type",
			[]string{"TYPE_INT64", "TYPE_INT32"},
			ProtoDiff{Breaking: []string{"field p.v1.Req.size: type changed from int64 to int32"}},
		},
		{
			"changed message type",
			[]string{`type_name: ".p.v1.Req.Part"`, `type_name: ".p.v1.Resp"`},
			ProtoDiff{Breaking: []string{"field p.v1.Req.part: type changed from message p.v1.Req.Part to message p.v1.Resp"}},
		},
		{
			"changed cardinality",
			[]string{`"size" number: 2 label: LABEL_OPTIONAL`, `"size" number: 2 label: LABEL_REPEATED`},
			ProtoDiff{Breaking: []string{"field p.v1.Req.size: cardinality changed from singular to repeated"}},
		},
		{
			"map written as a repeated entry message",
			[]string{
				protoMap, strings.Replace(protoMap, " options { map_entry: true }", "", 1),
			},
			ProtoDiff{Breaking: []string{"field p.v1.Req.tags: cardinality changed from map to repeated"}},
		},
		{
			"added optional keyword",
			[]string{`"size" number: 2`, `"size" proto3_optional: true oneof_index: 1 number: 2`, oneof, oneof + ` oneof_decl { name: "_size" }`},
			ProtoDiff{Breaking: []string{"field p.v1.Req.size: cardinality changed from singular to optional"}},
		},
		{
			"moved into a oneof",
			[]string{`"part" number: 5`, `"part" oneof_index: 0 number: 5`},
			ProtoDiff{Breaking: []string{"field p.v1.Req.part: oneof changed from none to body"}},
		},
		{
			"changed JSON name",
			[]string{`"size" number: 2`, `"size" json_name: "Size" number: 2`},
			ProtoDiff{Breaking: []string{"field p.v1.Req.size: JSON name changed from size to Size"}},
		},
		{
			"default JSON name made explicit",
			[]string{`"size" number: 2`, `"size" json_name: "size" number: 2`},
			ProtoDiff{},
		},
		{
			"removed message",
			[]string{`type_name: ".p.v1.Req.Part"`, `type_name: ".p.v1.Resp"`, `nested_type { name: "Part" }`, ""},
			ProtoDiff{Breaking: []string{
				"field p.v1.Req.part: type changed from message p.v1.Req.Part to message p.v1.Resp",
				"message p.v1.Req.Part removed",
			}},
		},
		{
			"renamed message",
			[]string{`".p.v1.Resp"`, `".p.v1.Reply"`, `"Resp"`, `"Reply"`},
			ProtoDiff{
				Breaking: []string{
					"RPC p.v1.Store.Get: response changed from stream p.v1.Resp to stream p.v1.Reply",
					"RPC p.v1.Store.Put: response changed from p.v1.Resp to p.v1.Reply",
					"message p.v1.Resp removed",
				},
				Added: []string{"message p.v1.Reply"},
			},
		},
		{
			"removed enum",
			[]string{`enum_type { name: "State" value { name: "IDLE" number: 0 } }`, ""},
			ProtoDiff{Breaking: []string{"enum p.v1.Req.State removed"}},
		},
		{
			"removed enum value",
			[]string{`value { name: "SAFE" number: 1 }`, ""},
			ProtoDiff{Breaking: []string{"enum value p.v1.SAFE of p.v1.Mode removed"}},
		},
		{
			"renamed enum value",
			[]string{`"SAFE"`, `"SURE"`},
			ProtoDiff{Breaking: []string{"enum value p.v1.SAFE of p.v1.Mode renamed to SURE"}},
		},
		{
			"renumbered enum value",
			[]string{`"SAFE" number: 1`, `"SAFE" number: 2`},
			ProtoDiff{Breaking: []string{"enum value p.v1.SAFE of p.v1.Mode renumbered from 1 to 2"}},
		},
		{
			"removed service",
			[]string{"service {", "service { name: \"Other\" }\n#", `name: "Store"`, "", `method { name: "Get"`, `#`, putRPC + "\n  }", ""},
			ProtoDiff{Breaking: []string{"service p.v1.Store removed"}, Added: []string{"service p.v1.Other"}},
		},
		{"removed RPC", []string{putRPC, ""}, ProtoDiff{Breaking: []string{"RPC p.v1.Store.Put removed"}}},
		{
			"changed request and response",
			[]string{putRPC, `method { name: "Put" input_type: ".p.v1.Resp" output_type: ".p.v1.Req" }`},
			ProtoDiff{Breaking: []string{
				"RPC p.v1.Store.Put: request changed from p.v1.Req to p.v1.Resp",
				"RPC p.v1.Store.Put: response changed from p.v1.Resp to p.v1.Req",
			}},
		},
		{
			"changed streaming mode",
			[]string{"server_streaming", "client_streaming"},
			ProtoDiff{Breaking: []string{
				"RPC p.v1.Store.Get: request changed from p.v1.Req to stream p.v1.Req",
				"RPC p.v1.Store.Get: response changed from stream p.v1.Resp to p.v1.Resp",
			}},
		},
		{
			"changed package",
			[]string{"p.v1", "p.v2", sizeField, ""},
			ProtoDiff{Breaking: []string{"file p.proto: package changed from p.v1 to p.v2"}},
		},
		{
			"changed Go import path with the same package name",
			[]string{"example.com/api;pb", "example.com/v2/api;pb"},
			ProtoDiff{Breaking: []string{
				`file p.proto: go_package changed from "example.com/api;pb" to "example.com/v2/api;pb"`,
			}},
		},
		{
			"changed package and Go import path",
			[]string{"p.v1", "p.v2", "example.com/api;pb", "example.com/v2/api;pb"},
			ProtoDiff{Breaking: []string{
				`file p.proto: go_package changed from "example.com/api;pb" to "example.com/v2/api;pb"`,
				"file p.proto: package changed from p.v1 to p.v2",
			}},
		},
		{
			"removed, emptied and added name options",
			[]string{
				protoOptions,
				`options { csharp_namespace: "" java_package: "com.example" java_multiple_files: true ruby_package: "Example" }`,
			},
			ProtoDiff{Breaking: []string{
				`file p.proto: csharp_namespace changed from "Example.Api" to ""`,
				`file p.proto: go_package changed from "example.com/api;pb" to none`,
				"file p.proto: java_multiple_files changed from false to true",
				`file p.proto: java_package changed from none to "com.example"`,
				`file p.proto: ruby_package changed from none to "Example"`,
			}},
		},
		{
			"changed option that sets no name",
			[]string{protoOptions, strings.Replace(protoOptions, "options {", "options { deprecated: true", 1)},
			ProtoDiff{},
		},
		{
			"renamed file",
			[]string{"p.proto", "q.proto"},
			ProtoDiff{Breaking: []string{"file p.proto removed"}, Added: []string{"file q.proto"}},
		},
		{
			"renamed file with another Go import path",
			[]string{"p.proto", "q.proto", "example.com/api;pb", "example.com/v2/api;pb"},
			ProtoDiff{Breaking: []string{
				"file p.proto removed",
				`file p.proto, now q.proto: go_package changed from "example.com/api;pb" to "example.com/v2/api;pb"`,
			}, Added: []string{"file q.proto"}},
		},
		{
			"added field",
			[]string{oneof, oneof + field + `name: "tag" number: 6 }`},
			ProtoDiff{Added: []string{"field p.v1.Req.tag = 6"}},
		},
		{
			"added message, enum value and RPC",
			[]string{
				`message_type { name: "Resp" }`, `message_type { name: "Resp" } message_type { name: "New" ` + field + `name: "a" number: 1 } }`,
				`value { name: "SAFE" number: 1 }`, `value { name: "SAFE" number: 1 } value { name: "BOTH" number: 2 }`,
				putRPC, putRPC + ` method { name: "Del" input_type: ".p.v1.New" output_type: ".p.v1.Resp" }`,
			},
			ProtoDiff{Added: []string{"RPC p.v1.Store.Del", "enum value p.v1.BOTH of p.v1.Mode = 2", "message p.v1.New"}},
		},
		{
			"reused reserved number",
			[]string{"start: 10 end: 13", "start: 10 end: 12", oneof, oneof + field + `name: "tag" number: 12 }`},
			ProtoDiff{Breaking: []string{
				"field p.v1.Req.tag added with the reserved number 12",
				"message p.v1.Req: no longer reserves 10 to 12",
			}},
		},
		{
			"reused reserved name",
			[]string{`reserved_name: "old"`, field + `name: "old" number: 6 }`},
			ProtoDiff{Breaking: []string{
				"field p.v1.Req.old added with a reserved name",
				"message p.v1.Req: no longer reserves the name old",
			}},
		},
		{
			"reused reserved enum number, the last of its range",
			[]string{"start: 5 end: 6", "start: 5 end: 5", `value { name: "SAFE" number: 1 }`, `value { name: "SAFE" number: 1 } value { name: "BOTH" number: 6 }`},
			ProtoDiff{Breaking: []string{
				"enum p.v1.Mode: no longer reserves 5 to 6",
				"enum value p.v1.BOTH of p.v1.Mode added with the reserved number 6",
			}},
		},
		{
			"reserved range written as two",
			[]string{"start: 10 end: 13", "start: 11 end: 13 } reserved_range { start: 10 end: 11"},
			ProtoDiff{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := protoFixture
			for pair := range slices.Chunk(tc.edit, 2) {
				if !strings.Contains(text, pair[0]) {
					t.Fatalf("the fixture has no %q", pair[0])
				}
				text = strings.ReplaceAll(text, pair[0], pair[1])
			}
			got, err := CompareProto(parseProtoSet(t, protoFixture), parseProtoSet(t, text))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got:\n%swant:\n%s", got, tc.want)
			}
			if want := len(tc.want.Breaking) > 0; got.Incompatible() != want {
				t.Errorf("Incompatible() = %v, want %v", got.Incompatible(), want)
			}
			if want := reflect.DeepEqual(tc.want, ProtoDiff{}); got.Empty() != want {
				t.Errorf("Empty() = %v, want %v", got.Empty(), want)
			}
			for _, line := range slices.Concat(tc.want.Breaking, tc.want.Added) {
				if !strings.Contains(got.String(), line+"\n") {
					t.Errorf("the text of the difference does not name %q", line)
				}
			}
		})
	}

	t.Run("elements moved to another file", func(t *testing.T) {
		const (
			resp    = `message_type { name: "Resp" }`
			store   = "service {\n    name: \"Store\""
			state   = `enum_type { name: "Level" value { name: "LOW" number: 0 } }`
			newFile = `file { name: "q.proto" package: "p.v1" syntax: "proto3" ` + protoOptions
			private = `dependency: "q.proto"`
			public  = private + ` public_dependency: 0`
		)
		moved := func(imports string) string {
			return newFile + resp + ` }` + strings.Replace(protoFixture, resp, imports, 1)
		}
		withLevel := strings.Replace(protoFixture, resp, resp+state, 1)
		// The first path is the one of q.proto.
		otherPackage := strings.Replace(moved(private), "example.com/api;pb", "example.com/other;pb", 1)
		const respMoved = "message p.v1.Resp: now in q.proto, which an import of p.proto does not include"
		for _, tc := range []struct {
			name, old, current string
			want               ProtoDiff
		}{
			{"message", protoFixture, moved(private), ProtoDiff{Breaking: []string{respMoved}, Added: []string{"file q.proto"}}},
			{
				"enum", withLevel, newFile + state + ` }` + protoFixture,
				ProtoDiff{
					Breaking: []string{"enum p.v1.Level: now in q.proto, which an import of p.proto does not include"},
					Added:    []string{"file q.proto"},
				},
			},
			{
				"service", protoFixture + `file { name: "q.proto" package: "p.v1" syntax: "proto3" ` + protoOptions + ` service { name: "Extra" } }`,
				strings.Replace(protoFixture, store, "service { name: \"Extra\" }\n  "+store, 1) + newFile + ` }`,
				ProtoDiff{Breaking: []string{"service p.v1.Extra: now in p.proto, which an import of q.proto does not include"}},
			},
			{"message with a public import", protoFixture, moved(public), ProtoDiff{Added: []string{"file q.proto"}}},
			{"public import no longer public", moved(public), moved(private), ProtoDiff{Breaking: []string{respMoved}}},
			{
				"message with another Go import path", protoFixture, otherPackage,
				ProtoDiff{
					Breaking: []string{
						`file p.proto, now q.proto: go_package changed from "example.com/api;pb" to "example.com/other;pb"`,
						respMoved,
					},
					Added: []string{"file q.proto"},
				},
			},
		} {
			got, err := CompareProto(parseProtoSet(t, tc.old), parseProtoSet(t, tc.current))
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: got error %v and:\n%swant:\n%s", tc.name, err, got, tc.want)
			}
		}
	})

	t.Run("set without an import", func(t *testing.T) {
		good := parseProtoSet(t, protoFixture)
		bad := parseProtoSet(t, strings.Replace(protoFixture, `syntax: "proto3"`, `syntax: "proto3" dependency: "gone.proto"`, 1))
		_, err := CompareProto(bad, good)
		wantErr(t, err, "the old set")
		_, err = CompareProto(good, bad)
		wantErr(t, err, "the current set")
	})
}

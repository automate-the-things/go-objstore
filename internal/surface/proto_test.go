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
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// TestProto compares the contract in the generated code with the committed one,
// and the .proto file with the one the generated code was compared with.
func TestProto(t *testing.T) {
	source := CheckProtoSource
	if *update {
		source = func(root string) error { return RecordProtoSource(t.Context(), root) }
	}
	if err := source("../.."); err != nil {
		t.Fatal(err)
	}
	g, err := ProtoGuard()
	runGuard(t, g, err)
}

func TestProtoCheck(t *testing.T) {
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
// it is, as when only one of the two generated files is written again.
func TestProtoRegistered(t *testing.T) {
	const rpcs = `method { name: "Get" input_type: ".p.A" output_type: ".p.A" }
      method { name: "Watch" input_type: ".p.A" output_type: ".p.A" server_streaming: true }`
	services := func(text string) protoreflect.ServiceDescriptors {
		t.Helper()
		set := parseProtoSet(t, `file { name: "p.proto" package: "p" syntax: "proto3" message_type { name: "A" } `+text+` }`)
		file, err := protodesc.NewFile(set.GetFile()[0], nil)
		if err != nil {
			t.Fatal(err)
		}
		return file.Services()
	}
	service := func(methods string) string { return `service { name: "S" ` + methods + ` }` }
	server := map[string]grpc.ServiceInfo{"p.S": {Methods: []grpc.MethodInfo{
		{Name: "Get"}, {Name: "Watch", IsServerStream: true},
	}}}
	for _, tc := range []struct{ name, contract, want string }{
		{"same", service(rpcs), ""},
		{"an RPC added", service(rpcs + ` method { name: "Put" input_type: ".p.A" output_type: ".p.A" }`), `only in the contract: ["p.S.Put(request) returns (response)"]`},
		{"an RPC removed", service(strings.Split(rpcs, "\n")[0]), `only on the server: ["p.S.Watch(request) returns (stream response)"]`},
		{"now a client stream", service(strings.Replace(rpcs, `".p.A" }`, `".p.A" client_streaming: true }`, 1)), "p.S.Get(stream request)"},
		{"no longer a server stream", service(strings.Replace(rpcs, "server_streaming: true", "", 1)), "p.S.Watch(request) returns (response)"},
		{"a service added", service(rpcs) + ` service { name: "T" method { name: "Get" input_type: ".p.A" output_type: ".p.A" } }`, "p.T.Get"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkRegistered(server, services(tc.contract))
			if tc.want == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			wantErr(t, err, tc.want)
			wantErr(t, err, generateProto)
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

// protoFixture is a small contract with every kind of element.
const protoFixture = `
file {
  name: "p.proto" package: "p.v1" syntax: "proto3"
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

	t.Run("message moved to another file", func(t *testing.T) {
		const resp = `message_type { name: "Resp" }`
		moved := `file { name: "q.proto" package: "p.v1" syntax: "proto3" ` + resp + ` }` +
			strings.Replace(protoFixture, resp, `dependency: "q.proto"`, 1)
		got, err := CompareProto(parseProtoSet(t, protoFixture), parseProtoSet(t, moved))
		if err != nil || !got.Empty() {
			t.Errorf("got %v and error %v, want no difference", got, err)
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

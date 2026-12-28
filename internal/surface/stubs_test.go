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
	"fmt"
	"slices"
	"testing"
	"testing/fstest"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// TestPythonStubNames renames what a caller of the generated Python client
// uses, and keeps the RPC on the wire.
func TestPythonStubNames(t *testing.T) {
	const file = "objstore/proto/objstore_pb2_grpc.py"
	const recorded = "proto.objstore.v1.ObjectStore.Put rpc unary_unary PutRequest PutResponse as objstore_pb2_grpc.ObjectStoreStub.Put"
	for _, tc := range []struct{ name, old, text string }{
		{"renamed attribute", "self.Put = channel", "self.Upload = channel"},
		{"renamed class", "class ObjectStoreStub(object)", "class StoreStub(object)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, "python", file, tc.old, tc.text), "python")
			if err != nil {
				t.Fatal(err)
			}
			err = LineGuard("API", SDKFile("python"), lines).Run("../..", false)
			wantErr(t, err, errIncompatible.Error())
			wantErr(t, err, recorded)
		})
	}
}

// TestPythonStubEntryPoints changes what a program imports from the generated
// Python code to call the RPCs without a stub and to serve them.
func TestPythonStubEntryPoints(t *testing.T) {
	const file = "objstore/proto/objstore_pb2_grpc.py"
	const register = "add_ObjectStoreServicer_to_server"
	const put = "proto.objstore.v1.ObjectStore.Put "
	for _, tc := range []struct{ name, old, text, refused string }{
		{"renamed client", "class ObjectStore(object)", "class Store(object)", "objstore_pb2_grpc.ObjectStore class"},
		{"renamed servicer", "class ObjectStoreServicer(object)", "class Servicer(object)", "objstore_pb2_grpc.ObjectStoreServicer class"},
		{"renamed registration", "def " + register, "def register", "objstore_pb2_grpc." + register + " function"},
		{"renamed servicer method", "def Put(self, request, context)", "def Upload(self, request, context)", "objstore_pb2_grpc.ObjectStoreServicer.Put method"},
		{"swapped servicer parameters", "def Put(self, request, context)", "def Put(self, context, request)", "objstore_pb2_grpc.ObjectStoreServicer.Put.1 required-parameter request"},
		{"swapped registration parameters", "(servicer, server)", "(server, servicer)", "objstore_pb2_grpc." + register + ".1 required-parameter servicer"},
		{"removed client parameter", "            timeout=None,\n", "", "objstore_pb2_grpc.ObjectStore.Put.9 parameter timeout"},
		{"client parameter without a default", "            options=(),\n", "            options,\n", "objstore_pb2_grpc.ObjectStore.Put.3 parameter options"},
		{"stub without a channel", "def __init__(self, channel)", "def __init__(self, channel, name)", "objstore_pb2_grpc.ObjectStoreStub.__init__.2 required-parameter name"},
		{
			"client method of another RPC", "'/objstore.v1.ObjectStore/Put',\n            objstore", "'/objstore.v1.ObjectStore/Get',\n            objstore",
			put + "rpc unary_unary PutRequest PutResponse as objstore_pb2_grpc.ObjectStore.Put",
		},
		{
			"handler of another method", "servicer.Put,", "servicer.Upload,",
			put + "handler unary_unary PutRequest PutResponse as objstore_pb2_grpc." + register + ".Put",
		},
		{
			"handler of another RPC", "'Put': grpc.", "'Upload': grpc.",
			put + "handler unary_unary PutRequest PutResponse as objstore_pb2_grpc." + register + ".Put",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, "python", file, tc.old, tc.text), "python")
			if err != nil {
				t.Fatal(err)
			}
			err = LineGuard("API", SDKFile("python"), lines).Run("../..", false)
			wantErr(t, err, errIncompatible.Error())
			wantErr(t, err, tc.refused)
		})
	}
}

// TestPythonStubModule gives the module of the messages another name.
func TestPythonStubModule(t *testing.T) {
	const file = "objstore/proto/objstore_pb2.py"
	source := sdkWith(t, "python", file, "", "")
	source["objstore/proto/store_pb2.py"] = source[file]
	delete(source, file)
	lines, err := SDKAPI(source, "python")
	if err != nil {
		t.Fatal(err)
	}
	err = LineGuard("API", SDKFile("python"), lines).Run("../..", false)
	wantErr(t, err, errIncompatible.Error())
	wantErr(t, err, "objstore_pb2 module")
}

// TestPythonStubUnreadable gives the reader calls and handlers that it cannot
// bind to an RPC.
func TestPythonStubUnreadable(t *testing.T) {
	const handler = `def add(servicer, server):
    rpc_method_handlers = {
            'Put': grpc.unary_unary_rpc_method_handler(
                    servicer.Put,
                    request_deserializer=a__pb2.R.FromString,
                    response_serializer=a__pb2.R.SerializeToString,
            ),
    }
`
	for _, tc := range []struct{ name, source, want string }{
		{"handler of an unknown form", "def add(servicer, server):\n    h = grpc.unary_unary_rpc_method_handler(servicer.Put)\n", "a form the reader does not know"},
		{"handler without a service", handler, "has no service"},
		{"call of an unknown form", "class S(object):\n    def Put(request):\n        return grpc.experimental.unary_unary(request)\n", "a form the reader does not know"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, err := SDKAPI(fstest.MapFS{
				sdkEntry["python"]:             {Data: []byte("def a():\n    pass\n")},
				"objstore/proto/a_pb2_grpc.py": {Data: []byte(tc.source)},
			}, "python")
			if err == nil {
				t.Fatalf("it is read as %q", lines)
			}
			wantErr(t, err, errSDKSourceForm.Error())
			wantErr(t, err, tc.want)
		})
	}
}

// TestPythonStubOutsideClass gives the reader a call that no class holds, so
// it cannot tell which name a caller uses.
func TestPythonStubOutsideClass(t *testing.T) {
	const call = `self.Put = channel.unary_unary(
    '/a.S/Put',
    request_serializer=a__pb2.R.SerializeToString,
    response_deserializer=a__pb2.R.FromString)
`
	lines, err := SDKAPI(fstest.MapFS{
		sdkEntry["python"]:             {Data: []byte("def a():\n    pass\n")},
		"objstore/proto/a_pb2_grpc.py": {Data: []byte(call + "class S(object):\n    pass\n")},
	}, "python")
	if err == nil {
		t.Fatalf("it is read as %q", lines)
	}
	wantErr(t, err, errSDKSourceForm.Error())
	wantErr(t, err, "outside a class")
}

// TestRubyMessageNames changes the constant that a caller of the generated Ruby
// code makes a message with, and keeps the descriptor.
// TestStubMapFields changes only the descriptor that an SDK ships. The guard of
// the proto file does not see that.
func TestStubMapFields(t *testing.T) {
	const entry = `\x43ustomEntry\x12\x0b\n\x03key\x18\x01 \x01(\t\x12\r\n\x05value\x18\x02 \x01(\t:\x02\x38`
	for sdk, file := range map[string]string{
		"python": "objstore/proto/objstore_pb2.py", "ruby": "lib/objstore/proto/objstore_pb.rb",
	} {
		t.Run(sdk+" map to list", func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, sdk, file, entry+`\x01`, entry+`\x00`), sdk)
			if err != nil {
				t.Fatal(err)
			}
			err = LineGuard("API", SDKFile(sdk), lines).Run("../..", false)
			wantErr(t, err, errIncompatible.Error())
			wantErr(t, err, "proto.objstore.v1.Metadata.CustomEntry map-entry")
		})
		// Every field has a presence in proto2, and an enum takes no unknown
		// value.
		t.Run(sdk+" syntax", func(t *testing.T) {
			t.Parallel()
			_, err := SDKAPI(sdkWith(t, sdk, file, `b\x06proto3`, `b\x06proto2`), sdk)
			wantErr(t, err, errSDKSourceForm.Error())
			wantErr(t, err, `the syntax "proto2"`)
		})
	}
}

func TestRubyMessageNames(t *testing.T) {
	const file = "lib/objstore/proto/objstore_pb.rb"
	const lookup = ` = ::Google::Protobuf::DescriptorPool.generated_pool.lookup("objstore.v1.PutRequest").msgclass` + "\n"
	const put = "    PutRequest" + lookup
	const recorded = "Objstore.V1.PutRequest message-class objstore.v1.PutRequest"
	for _, tc := range []struct{ name, old, text, refused string }{
		{"renamed constant", put, "    Upload" + lookup, recorded},
		{"removed constant", put, "", recorded},
		{"other type", `lookup("objstore.v1.PutRequest")`, `lookup("objstore.v1.GetRequest")`, recorded},
		{"renamed module", "  module V1\n", "  module V2\n", recorded},
		{"second constant", put, put + "    Upload" + lookup, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, "ruby", file, tc.old, tc.text), "ruby")
			if err != nil {
				t.Fatal(err)
			}
			err = LineGuard("API", SDKFile("ruby"), lines).Run("../..", false)
			if tc.refused == "" {
				wantErr(t, err, errUnrecorded.Error())
				return
			}
			wantErr(t, err, errIncompatible.Error())
			wantErr(t, err, tc.refused)
		})
	}
}

// rubyMessages reads generated Ruby code with a message M, which holds a
// message N, and an enum E. The constants follow the descriptor.
func rubyMessages(t *testing.T, constants string) ([]string, error) {
	t.Helper()
	data, err := proto.Marshal(&descriptorpb.FileDescriptorProto{
		Name: proto.String("a.proto"), Package: proto.String("a"), Syntax: proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("M"), NestedType: []*descriptorpb.DescriptorProto{{Name: proto.String("N")}},
		}},
		EnumType: []*descriptorpb.EnumDescriptorProto{{Name: proto.String("E")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	literal := ""
	for _, b := range data {
		literal += fmt.Sprintf(`\x%02x`, b)
	}
	return SDKAPI(fstest.MapFS{
		sdkEntry["ruby"]:             {Data: []byte("require_relative \"objstore/proto/a_pb\"\nclass A\nend\n")},
		"lib/objstore/proto/a_pb.rb": {Data: []byte("descriptor_data = \"" + literal + "\"\n" + constants)},
	}, "ruby")
}

// TestRubyMessageForms reads the constants of a nested message and of an enum.
func TestRubyMessageForms(t *testing.T) {
	const pool = " = ::Google::Protobuf::DescriptorPool.generated_pool.lookup"
	lines, err := rubyMessages(t, "module A\n  M"+pool+"(\"a.M\").msgclass\n  M::N"+pool+"(\"a.M.N\").msgclass\n"+
		"  module B\n    E"+pool+"(\"a.E\").enummodule\n  end\n  E"+pool+"(\"a.E\").enummodule\nend\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"A.M message-class a.M", "A.M.N message-class a.M.N", "A.B.E enum-module a.E", "A.E enum-module a.E"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the lines are %q, want %q", lines, want)
		}
	}
}

// TestRubyMessageUnreadable gives the reader constants that it must refuse,
// because it cannot tell what type a caller gets.
func TestRubyMessageUnreadable(t *testing.T) {
	const pool = "::Google::Protobuf::DescriptorPool.generated_pool.lookup"
	for _, tc := range []struct{ name, constants, want string }{
		{"other lookup", "module A\n  M = pool.lookup(\"a.M\").msgclass\nend\n", "does not know the line"},
		{"other statement", "module A\n  private_constant :M\nend\n", "does not know the line"},
		{"outside a module", "M = make(\"a.M\")\n", "does not know the line"},
		{"undeclared type", "M = " + pool + "(\"a.X\").msgclass\n", "does not declare"},
		{"enum as a message", "E = " + pool + "(\"a.E\").msgclass\n", "does not declare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, err := rubyMessages(t, tc.constants)
			if err == nil {
				t.Fatalf("it is read as %q", lines)
			}
			wantErr(t, err, errSDKSourceForm.Error())
			wantErr(t, err, tc.want)
		})
	}
}

// TestRubyStubNames changes the constant that a caller of the generated Ruby
// client uses, and keeps the service on the wire.
func TestRubyStubNames(t *testing.T) {
	const file = "lib/objstore/proto/objstore_services_pb.rb"
	const binding = "      Stub = Service.rpc_stub_class\n"
	for _, tc := range []struct{ name, old, text, refused string }{
		{"renamed constant", binding, "      Client = Service.rpc_stub_class\n", "Objstore.V1.ObjectStore.Stub stub-class objstore.v1.ObjectStore"},
		{"removed constant", binding, "", "Objstore.V1.ObjectStore.Stub stub-class objstore.v1.ObjectStore"},
		{"renamed module", "module ObjectStore\n", "module Store\n", "Objstore.V1.ObjectStore.Stub stub-class objstore.v1.ObjectStore"},
		{"second constant", binding, binding + "      Client = Service.rpc_stub_class\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, "ruby", file, tc.old, tc.text), "ruby")
			if err != nil {
				t.Fatal(err)
			}
			err = LineGuard("API", SDKFile("ruby"), lines).Run("../..", false)
			if tc.refused == "" {
				wantErr(t, err, errUnrecorded.Error())
				return
			}
			wantErr(t, err, errIncompatible.Error())
			wantErr(t, err, tc.refused)
		})
	}
}

// TestRubyStubUnreadable gives the reader stub constants that it cannot bind
// to a service.
func TestRubyStubUnreadable(t *testing.T) {
	const service = "module A\n  class Service\n    self.service_name = 'a.S'\n  end\nend\n"
	for _, tc := range []struct{ name, source, want string }{
		{"unknown form", service + "Stub = make(A::Service.rpc_stub_class)\n", "does not know the stub"},
		{"class without a service", "module A\n  Stub = Service.rpc_stub_class\nend\n", "has no service"},
		{"service of another module", service + "module B\n  Stub = Service.rpc_stub_class\nend\n", "has no service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, err := SDKAPI(fstest.MapFS{
				sdkEntry["ruby"]:                      {Data: []byte("require_relative \"objstore/proto/a_services_pb\"\nclass A\nend\n")},
				"lib/objstore/proto/a_services_pb.rb": {Data: []byte(tc.source)},
			}, "ruby")
			if err == nil {
				t.Fatalf("it is read as %q", lines)
			}
			wantErr(t, err, errSDKSourceForm.Error())
			wantErr(t, err, tc.want)
		})
	}
}

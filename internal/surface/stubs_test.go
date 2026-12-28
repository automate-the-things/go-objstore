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
	"testing"
	"testing/fstest"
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

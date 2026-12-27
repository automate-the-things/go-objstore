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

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

import "testing"

// TestTypeScriptContract changes how the package.json of the TypeScript SDK
// ships the contract, which the gRPC client reads when it starts.
func TestTypeScriptContract(t *testing.T) {
	t.Parallel()
	const (
		step      = " && npm run copy:proto"
		clean     = "npm run clean:dist && "
		files     = "\"files\": [\n    \"dist\""
		notBuilt  = "the build does not write dist/proto/objstore.proto"
		leftOut   = "the field files can leave out dist/proto/objstore.proto"
		wrongStep = `the command "npm run copy:proto"`
	)
	for _, tc := range []struct{ name, old, text, unreadable string }{
		{"as it is", step, step, ""},
		{"each directory by its name", files, `"files": ["dist/cjs", "dist/esm", "dist/proto"`, ""},
		{"the file by its name", files, `"files": ["dist/cjs", "dist/esm", "./dist/proto/objstore.proto"`, ""},
		{"no copy", step, "", notBuilt},
		{"copy that is not published", files, `"files": ["dist/cjs", "dist/esm"`, leftOut},
		{"directory with a longer name", files, `"files": ["dist/cjs", "dist/esm", "dist/pro"`, leftOut},
		{"copy that is excluded", files, files + `, "!dist/proto"`, leftOut},
		{"copy of another file", "cp ../../proto/objstore.proto", "cp proto/objstore.proto", wrongStep},
		{"copy to another directory", "proto dist/proto/objstore.proto", "proto dist/objstore.proto", wrongStep},
		{"no script for the copy", `"copy:proto"`, `"copy"`, wrongStep},
		{"copy that is removed", clean, "npm run copy:proto && " + clean, `the command "npm run clean:dist"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := SDKAPI(sdkWith(t, "typescript", typescriptManifest, tc.old, tc.text), "typescript")
			if tc.unreadable == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantErr(t, err, errSDKSourceForm.Error())
			wantErr(t, err, tc.unreadable)
		})
	}
}

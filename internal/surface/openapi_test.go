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
	"io/fs"
	"strings"
	"testing"
)

// TestOpenAPI compares the parameters and schemas of the OpenAPI document with
// their committed list, and under the freeze with that of the main branch.
func TestOpenAPI(t *testing.T) {
	g, err := OpenAPIGuard("../..")
	runGuard(t, g, err)
}

// TestOpenAPIChanges changes the real document and compares it with the
// committed baseline.
func TestOpenAPIChanges(t *testing.T) {
	data, err := fs.ReadFile(repoRoot(), openAPIDocument)
	if err != nil {
		t.Fatal(err)
	}
	const operations = `
paths:
  /a:
    post:
      parameters: [{name: q, in: query, schema: {type: string}}]
      requestBody:
        content:
          application/json:
            schema: {type: object, required: [a], properties: {a: {type: string}, b: {type: string}}}
      responses:
        200:
          content:
            application/json:
              schema: {type: object, required: [c], properties: {c: {type: string}, d: {type: string}}}
`
	for _, tc := range []struct {
		name, document, old, text string
		incompatible              bool
	}{
		{"removed response property", "", "        version:\n          type: string\n", "        build:\n          type: string\n", true},
		{"integer to string", "", "        size:\n          type: integer\n", "        size:\n          type: string\n", true},
		{"renamed operation ID", "", "operationId: listObjects\n", "operationId: findObjects\n", true},
		{"added optional parameter", operations, "parameters: [", "parameters: [{name: r, in: query}, ", false},
		{"added required parameter", operations, "parameters: [", "parameters: [{name: r, in: query, required: true}, ", true},
		{"parameter made required", operations, "name: q,", "name: q, required: true,", true},
		{"request property made required", operations, "required: [a]", "required: [a, b]", true},
		{"request property made optional", operations, "required: [a], ", "", false},
		{"added required request property", operations, "required: [a], properties: {", "required: [a, e], properties: {e: {type: string}, ", true},
		{"response property made optional", operations, "required: [c], ", "", true},
		{"response property always there", operations, "required: [c]", "required: [c, d]", false},
		{"removed response", operations, "        200:", "        201:", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.document
			if before == "" {
				before = string(data)
			}
			if !strings.Contains(before, tc.old) {
				t.Fatalf("the document does not hold %q", tc.old)
			}
			old, err := openAPILines([]byte(before))
			if err != nil {
				t.Fatal(err)
			}
			current, err := openAPILines([]byte(strings.Replace(before, tc.old, tc.text, 1)))
			if err != nil {
				t.Fatal(err)
			}
			d := CompareLines(old, current)
			if d.Empty() || d.Incompatible() != tc.incompatible {
				t.Errorf("incompatible = %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
}

// TestOpenAPIUnreadable gives the guard forms it does not know, which must not
// pass as a document that offers nothing.
func TestOpenAPIUnreadable(t *testing.T) {
	const op = "paths:\n  /a:\n    get:\n"
	for _, tc := range []struct{ document, want string }{
		{"paths: {}\n", "no operation"},
		{"paths: [\n", "yaml"},
		{op + "      security: []\n", `"security"`},
		{op + "      parameters: [{$ref: x}]\n", `"$ref"`},
		{op + "      responses: {200: {content: {a/b: {schema: {allOf: []}}}}}\n", `"allOf"`},
		{op + "      responses: {200: {content: {a/b: {schema: {$ref: '#/x'}}}}}\n", "refers to"},
	} {
		lines, err := openAPILines([]byte(tc.document))
		if err == nil {
			t.Errorf("%q is read as %q", tc.document, lines)
			continue
		}
		wantErr(t, err, errOpenAPIForm.Error())
		wantErr(t, err, tc.want)
	}
}

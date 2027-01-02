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
	"slices"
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
	const tagged = `
paths:
  /a:
    get: {}
    put: {tags: [a, b]}
`
	const defaults = `
paths:
  /a:
    get:
      parameters:
        - {name: q, in: query, schema: {type: boolean, default: false}}
        - {name: r, in: query, schema: {$ref: '#/components/schemas/Names'}}
      responses:
        200:
          headers: {X-Wait: {schema: {type: integer, default: 5}}}
components:
  schemas:
    Names: {type: array, default: [x]}
`
	const required = `
paths:
  /a:
    post:
      requestBody:
        content:
          application/json:
            schema: {type: object, required: [a, e], properties: {a: {type: string}, b: {type: object}}, additionalProperties: {type: string}}
      responses:
        200:
          content:
            application/json:
              schema: {type: object, required: [c, e], properties: {c: {type: string}}}
`
	const values = `
paths:
  /a:
    get:
      parameters:
        - {name: q, in: query, schema: {type: array, items: {type: string, enum: [a, b]}}}
        - {name: r, in: query, schema: {$ref: '#/components/schemas/Filter'}}
        - {name: s, in: query, schema: {type: object, additionalProperties: {type: integer}}}
        - {name: t, in: query, schema: {type: object, additionalProperties: true}}
      responses:
        200:
          headers:
            X-List: {schema: {type: array, items: {type: integer}}}
            X-Map: {schema: {type: object, additionalProperties: {type: string}}}
            X-Object: {schema: {type: object, properties: {c: {type: boolean}}}}
components:
  schemas:
    Filter: {type: object, properties: {a: {type: string}, b: {type: number}}}
`
	const shared = `
paths:
  /a:
    parameters:
      - {name: q, in: query, schema: {type: string}}
      - {name: X-Q, in: header, schema: {type: string}}
    get:
      parameters: [{name: r, in: query}]
`
	const numbers = `
paths:
  /a:
    get:
      parameters:
        - {name: q, in: query, schema: {enum: [1, 2]}}
        - {name: r, in: query, schema: {enum: ['', a]}}
`
	const enums = `
paths:
  /a:
    post:
      parameters:
        - {name: q, in: query, schema: {type: string, enum: [p]}}
        - {name: r, in: query, schema: {type: string}}
      requestBody:
        content:
          application/json:
            schema: {type: object, properties: {a: {enum: [b]}, m: {$ref: '#/components/schemas/Mode'}}}
      responses:
        200:
          headers: {X-A: {schema: {enum: [h]}}}
          content:
            application/json:
              schema: {type: object, properties: {c: {enum: [d]}, m: {$ref: '#/components/schemas/Mode'}}}
components:
  schemas:
    Mode: {type: string, enum: [s]}
`
	const headers = `
paths:
  /a:
    get:
      responses:
        200:
          headers:
            X-Always: {required: true, schema: {type: string}}
            X-Name: {required: true, schema: {$ref: '#/components/schemas/Name'}}
            X-Maybe: {required: false, schema: {type: string}}
components:
  schemas:
    Name: {type: string}
`
	const keyScheme = `
components: {securitySchemes: {Key: {type: apiKey, in: header, name: X-Key}}}
`
	const keyed = "\nsecurity: [{Key: []}]" + keyScheme
	const secured = `
security: [{Key: []}]
paths:
  /a:
    get: {}
    put:
      security: [{}, {Key: []}]
    post:
      security: [{Token: []}, {Key: []}]
    delete:
      security: []
components:
  securitySchemes:
    Key: {type: apiKey, in: header, name: X-Key}
    Token: {type: http, scheme: bearer, bearerFormat: JWT}
`
	const servers = `
servers: [{url: http://a}, {url: http://b}]
paths:
  /a:
    get: {}
  /b:
    servers: [{url: http://c}]
    get: {}
    put:
      servers: [{url: http://d}]
`
	for _, tc := range []struct {
		name, document, old, text string
		incompatible              bool
	}{
		{"other default server", "", "  - url: http://localhost:8080\n", "  - url: http://localhost:9090\n", true},
		{"servers in another order", servers, "{url: http://a}, {url: http://b}", "{url: http://b}, {url: http://a}", true},
		{"new default server", servers, "[{url: http://a}", "[{url: http://e}, {url: http://a}", true},
		{"server at the end", servers, "{url: http://b}]", "{url: http://b}, {url: http://e}]", false},
		{"removed server", servers, ", {url: http://b}", "", true},
		{"no server left in the document", servers, "servers: [{url: http://a}, {url: http://b}]\n", "", true},
		{"first server of a document", tagged, "\npaths:", "\nservers: [{url: http://a}]\npaths:", true},
		{"other server of a path", servers, "http://c", "http://e", true},
		{"path without its own server", servers, "    servers: [{url: http://c}]\n", "", true},
		{"other server of an operation", servers, "http://d", "http://e", true},
		{"operation without its own server", servers, "    put:\n      servers: [{url: http://d}]\n", "    put: {}\n", true},
		{"first server of an operation", servers, "  /a:\n    get: {}", "  /a:\n    get: {servers: [{url: http://e}]}", true},
		{"removed response property", "", "        version:\n          type: string\n", "        build:\n          type: string\n", true},
		{"integer to string", "", "        size:\n          type: integer\n", "        size:\n          type: string\n", true},
		{"renamed operation ID", "", "operationId: listObjects\n", "operationId: findObjects\n", true},
		{"operation in another tag", "", "    get:\n      tags:\n        - objects\n", "    get:\n      tags:\n        - listing\n", true},
		{"operation without its tag", tagged, "tags: [a, b]", "tags: [b]", true},
		{"operation with no tag left", tagged, "tags: [a, b]", "tags: []", true},
		{"operation in one more tag", tagged, "tags: [a, b]", "tags: [a, b, c]", false},
		{"first tag of an operation", tagged, "get: {}", "get: {tags: [a]}", true},
		{"added optional parameter", operations, "parameters: [", "parameters: [{name: r, in: query}, ", false},
		{"added required parameter", operations, "parameters: [", "parameters: [{name: r, in: query, required: true}, ", true},
		{"parameter of the path narrowed for an operation", shared, "parameters: [", "parameters: [{name: q, in: query, schema: {type: integer}}, ", true},
		{"header of the path narrowed in other letters", shared, "parameters: [", "parameters: [{name: x-q, in: header, schema: {type: integer}}, ", true},
		{"parameter of the path required for an operation", shared, "parameters: [", "parameters: [{name: q, in: query, required: true, schema: {type: string}}, ", true},
		{"same name in another location", shared, "parameters: [", "parameters: [{name: q, in: header, schema: {type: integer}}, ", false},
		{"parameter made required", operations, "name: q,", "name: q, required: true,", true},
		{"request property made required", operations, "required: [a]", "required: [a, b]", true},
		{"request property made optional", operations, "required: [a], ", "", false},
		{"added required request property", operations, "required: [a], properties: {", "required: [a, e], properties: {e: {type: string}, ", true},
		{"added required name without a property", operations, "required: [a]", "required: [a, e]", true},
		{"required name without a property made optional", required, "required: [a, e], properties: {", "required: [a], properties: {e: {type: string}, ", false},
		{"first required name of an object", required, "{type: object}", "{type: object, required: [f]}", true},
		{"another type for the names without a property", required, "additionalProperties: {type: string}", "additionalProperties: {type: integer}", true},
		{"response name without a property", operations, "required: [c]", "required: [c, e]", false},
		{"response name without a property made optional", required, "required: [c, e]", "required: [c]", true},
		{"response property made optional", operations, "required: [c], ", "", true},
		{"response property always there", operations, "required: [c]", "required: [c, d]", false},
		{"removed query form of the trigger", "", "        - name: policy_id\n          in: query\n", "        - name: policy\n          in: query\n", true},
		{"changed default of a parameter", "", "            default: 100\n", "            default: 50\n", true},
		{"removed default of a parameter", "", "            default: 100\n", "", true},
		{"changed default of a body field", "", "          default: transparent\n", "          default: opaque\n", true},
		{"removed default of a body field", "", "          default: transparent\n", "", true},
		{"default of another type", defaults, "default: false", "default: 'false'", true},
		{"changed default of a header", defaults, "default: 5", "default: 6", true},
		{"changed default of a component", defaults, "default: [x]", "default: [x, y]", true},
		{"default added to a parameter", operations, "schema: {type: string}", "schema: {type: string, default: x}", false},
		{"default added to a body field", operations, "a: {type: string}", "a: {type: string, default: x}", false},
		{"other items of a parameter", values, "enum: [a, b]", "enum: [a]", true},
		{"items of a parameter joined to one", values, "enum: [a, b]", "enum: ['a|b']", true},
		{"items of a parameter joined with quotes", values, "enum: [a, b]", "enum: ['a\",\"b']", true},
		{"actions of a policy joined to one", "", "enum: [delete, archive]", "enum: ['archive|delete']", true},
		{"number to text in an enum", numbers, "enum: [1, 2]", "enum: ['1', 2]", true},
		{"empty text to no value in an enum", numbers, "enum: ['', a]", "enum: [null, a]", true},
		{"further value of a body field", "", "            - opaque\n", "            - opaque\n            - both\n", false},
		{"lost value of a body field", "", "            - opaque\n", "", true},
		{"further value of a parameter", enums, "enum: [p]", "enum: [o, p]", false},
		{"further item of a parameter", values, "enum: [a, b]", "enum: [a, b, c]", false},
		{"another value of a request", enums, "enum: [b]", "enum: [e]", true},
		{"first enum of a parameter", enums, "name: r, in: query, schema: {type: string}", "name: r, in: query, schema: {type: string, enum: [p]}", true},
		{"further value in a response", enums, "enum: [d]", "enum: [d, e]", true},
		{"further value of a header", enums, "enum: [h]", "enum: [h, i]", true},
		{"lost value in a response", enums, "enum: [d]", "enum: []", true},
		{"further value in a request and a response", enums, "enum: [s]", "enum: [s, t]", true},
		{"lost value in a request and a response", enums, "enum: [s]", "enum: []", true},
		{"other type of a parameter property", values, "b: {type: number}", "b: {type: string}", true},
		{"parameter property made required", values, "Filter: {type: object,", "Filter: {type: object, required: [a],", true},
		{"added parameter property", values, "properties: {a:", "properties: {d: {type: string}, a:", false},
		{"other values of a parameter", values, "{type: integer}}}\n        - {name: t", "{type: string}}}\n        - {name: t", true},
		{"parameter without other names", values, "additionalProperties: true", "additionalProperties: false", true},
		{"first limit on the other names of a body", operations, "properties: {a:", "additionalProperties: {type: string}, properties: {a:", true},
		{"no other names in a body", operations, "properties: {a:", "additionalProperties: false, properties: {a:", true},
		{"other names of a body described", operations, "properties: {a:", "additionalProperties: {description: any}, properties: {a:", false},
		{"first limit on the other names of a body property", required, "{type: object}", "{type: object, additionalProperties: {type: string}}", true},
		{"first limit on the other names of a parameter", values, "additionalProperties: true", "additionalProperties: {type: string}", true},
		{"first limit on the other names of a component", values, "Filter: {type: object,", "Filter: {type: object, additionalProperties: {type: string},", true},
		{"other names of a response described", operations, "properties: {c:", "additionalProperties: {type: string}, properties: {c:", false},
		{"other items of a header", values, "items: {type: integer}", "items: {type: string}", true},
		{"other values of a header", values, "additionalProperties: {type: string}", "additionalProperties: {type: integer}", true},
		{"other type of a header property", values, "c: {type: boolean}", "c: {type: string}", true},
		{"header made optional", headers, "required: true", "required: false", true},
		{"header optional by default", headers, "required: true, ", "", true},
		{"component header made optional", headers, "required: true, schema: {$ref", "schema: {$ref", true},
		{"header always there", headers, "required: false", "required: true", false},
		{"header property always there", values, "{type: object, properties: {c:", "{type: object, required: [c], properties: {c:", false},
		{"removed response", operations, "        200:", "        201:", true},
		{"credentials for every operation", operations, "\npaths:", keyed + "\npaths:", true},
		{"credentials for one operation", operations + keyScheme, "    post:\n", "    post:\n      security: [{Key: []}]\n", true},
		{"credentials that a client can leave out", operations + keyScheme, "    post:\n", "    post:\n      security: [{}, {Key: []}]\n", false},
		{"credentials no longer optional", secured, "[{}, {Key: []}]", "[{Key: []}]", true},
		{"operation without the exception", secured, "      security: []\n", "", true},
		{"second scheme to choose", secured, "security: [{Key: []}]", "security: [{Key: []}, {Token: []}]", false},
		{"second scheme to add", secured, "security: [{Key: []}]", "security: [{Key: [], Token: []}]", true},
		{"scheme no longer accepted", secured, "[{Token: []}, {Key: []}]", "[{Key: []}]", true},
		{"key in another header", secured, "name: X-Key", "name: X-Token", true},
		{"key in the query", secured, "in: header", "in: query", true},
		{"another HTTP scheme", secured, "scheme: bearer", "scheme: basic", true},
		{"another token format", secured, "bearerFormat: JWT", "bearerFormat: opaque", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.document
			if before == "" {
				before = string(data)
			}
			if !strings.Contains(before, tc.old) {
				t.Fatalf("the document does not hold %q", tc.old)
			}
			old, err := openAPITestLines(before)
			if err != nil {
				t.Fatal(err)
			}
			current, err := openAPITestLines(strings.Replace(before, tc.old, tc.text, 1))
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

// TestOpenAPIAnyOtherNames writes the default of additionalProperties out, which
// changes nothing for a client.
func TestOpenAPIAnyOtherNames(t *testing.T) {
	t.Parallel()
	const document = `
paths:
  /a:
    get:
      parameters:
        - {name: q, in: query, schema: {type: object}}
      responses: {200: {description: ok}}
`
	old, err := openAPITestLines(document)
	if err != nil {
		t.Fatal(err)
	}
	current, err := openAPITestLines(strings.Replace(document, "{type: object}", "{type: object, additionalProperties: true}", 1))
	if err != nil {
		t.Fatal(err)
	}
	if d := CompareLines(old, current); !d.Empty() {
		t.Errorf("the default of additionalProperties is a change:\n%s", d)
	}
}

// TestOpenAPIEffectiveParameters checks that the list has the parameters that
// hold for each operation: its own one, and that of the path only where the
// operation does not replace it.
func TestOpenAPIEffectiveParameters(t *testing.T) {
	t.Parallel()
	lines, err := openAPITestLines(`
paths:
  /a:
    parameters: [{name: q, in: query, required: true, schema: {type: string, default: x}}]
    get:
      parameters: [{name: q, in: query, schema: {type: integer}}]
    put: {}
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/a.get no-security",
		"/a.get no-tag",
		"/a.get operation",
		"/a.get server 0 /",
		"/a.get.query:q parameter integer",
		"/a.put no-security",
		"/a.put no-tag",
		"/a.put operation",
		"/a.put server 0 /",
		`/a.put.query:q default "x"`,
		"/a.put.query:q required-parameter string",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("the lines are\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// TestOpenAPIFrozenUpdate checks that the freeze refuses to record what an
// existing client does not send, and records the rest.
func TestOpenAPIFrozenUpdate(t *testing.T) {
	t.Parallel()
	const before = `
paths:
  /a:
    post:
      parameters: [{name: q, in: query, schema: {type: string}}]
      requestBody:
        content:
          application/json:
            schema: {type: object, required: [a], properties: {a: {type: string}, b: {enum: [x, y]}}}
components: {securitySchemes: {Key: {type: http, scheme: bearer}}}
`
	guard := func(document string) Guard {
		lines, err := openAPITestLines(document)
		if err != nil {
			t.Fatal(err)
		}
		return LineGuard("OpenAPI document", OpenAPIFile, lines)
	}
	old := guard(before)
	for _, tc := range []struct{ name, old, text, want string }{
		{"credentials for every operation", "\npaths:", "\nsecurity: [{Key: []}]\npaths:", "/a.post no-security"},
		{"required name without a property", "required: [a]", "required: [a, e]", "/a.post.request.application/json.schema.e required-property any"},
		{"required parameter with a dot", "[{name: q,", "[{name: client.version, in: query, required: true}, {name: q,", "/a.post.query:client%2Eversion required-parameter any"},
		{"optional parameter with a dot", "[{name: q,", "[{name: client.version, in: query}, {name: q,", ""},
		{"required property with a dot", "required: [a]", "required: [a, e.f]", "/a.post.request.application/json.schema.e%2Ef required-property any"},
		{"further value of an enum", "enum: [x, y]", "enum: [w, x, y]", ""},
		{"lost value of an enum", "enum: [x, y]", "enum: [x]", `/a.post.request.application/json.schema.b accepts "y"`},
		{"optional credentials", "\npaths:", "\nsecurity: [{}, {Key: []}]\npaths:", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			current := guard(strings.Replace(before, tc.old, tc.text, 1))
			root := guardTree(t, "1.0.0", OpenAPIFile, old.Current)
			err := current.Run(root, true)
			if tc.want != "" {
				wantErr(t, err, tc.want)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
}

// TestOpenAPINames checks that names which differ only in a character that the
// list writes in another way have lines of their own.
func TestOpenAPINames(t *testing.T) {
	t.Parallel()
	lines, err := openAPITestLines(`
paths:
  /a:
    get:
      parameters: [{name: a.b, in: query}, {name: a%2Eb, in: query}, {name: a b, in: query}]
      responses:
        200: {content: {application/x.y: {}, application/x_y: {}}}
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/a.get no-security",
		"/a.get no-tag",
		"/a.get operation",
		"/a.get server 0 /",
		"/a.get.query:a%20b parameter any",
		"/a.get.query:a%252Eb parameter any",
		"/a.get.query:a%2Eb parameter any",
		"/a.get.responses.200 response",
		"/a.get.responses.200.application/x%2Ey media",
		"/a.get.responses.200.application/x_y media",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("the lines are\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// TestOpenAPIComponentNames renames a component together with its references,
// and moves a reference to a component with the same content. The data stay the
// same, but a generated client names its types after the components.
func TestOpenAPIComponentNames(t *testing.T) {
	data, err := fs.ReadFile(repoRoot(), openAPIDocument)
	if err != nil {
		t.Fatal(err)
	}
	const document = `
paths:
  /a:
    get:
      parameters: [{name: q, in: query, schema: {$ref: '#/components/schemas/Name'}}]
      responses:
        200:
          headers: {X-Name: {schema: {$ref: '#/components/schemas/Label'}}}
          content: {application/json: {schema: {$ref: '#/components/schemas/Node'}}}
components:
  schemas:
    Name: {type: string, enum: [a, b]}
    Label: {type: string}
    Other: {type: string}
    Node: {type: object, properties: {label: {$ref: '#/components/schemas/Label'}, next: {$ref: '#/components/schemas/Node'}}}
    Unused: {type: string}
`
	lines, err := openAPITestLines(document)
	if err != nil {
		t.Fatal(err)
	}
	const response = "/a.get.responses.200"
	for _, want := range []string{
		"components.schemas.Unused component",
		"/a.get.query:q ref Name",
		"/a.get.query:q parameter string enum",
		`/a.get.query:q accepts "a"`,
		response + ".header:X-Name ref Label",
		response + ".header:X-Name header string",
		response + ".application/json.schema ref Node",
		response + ".application/json.schema.label ref Label",
		response + ".application/json.schema.next property recursive Node",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("no line %q in:\n%s", want, strings.Join(lines, "\n"))
		}
	}

	for _, tc := range []struct{ name, document, old, text string }{
		{"renamed component", string(data), "HealthResponse", "HealthReply"},
		{"renamed unused component", document, "Unused", "Spare"},
		{"parameter refers to another component", document, "schema: {$ref: '#/components/schemas/Name'}", "schema: {$ref: '#/components/schemas/Other'}"},
		{"header refers to another component", document, "X-Name: {schema: {$ref: '#/components/schemas/Label'}}", "X-Name: {schema: {$ref: '#/components/schemas/Other'}}"},
		{"property refers to another component", document, "label: {$ref: '#/components/schemas/Label'}", "label: {$ref: '#/components/schemas/Other'}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.document, tc.old) {
				t.Fatalf("the document does not hold %q", tc.old)
			}
			old, err := openAPITestLines(tc.document)
			if err != nil {
				t.Fatal(err)
			}
			current, err := openAPITestLines(strings.ReplaceAll(tc.document, tc.old, tc.text))
			if err != nil {
				t.Fatal(err)
			}
			if d := CompareLines(old, current); !d.Incompatible() {
				t.Errorf("the guard does not see the new name:\n%s", d)
			}
		})
	}
}

// openAPITestLines returns the lines of a document. One that is only a part of a
// document gets the declaration of its version.
func openAPITestLines(document string) ([]string, error) {
	if !strings.HasPrefix(document, "openapi:") {
		document = "openapi: 3.0.3\n" + document
	}
	return openAPILines([]byte(document))
}

// TestOpenAPIVersion changes only the declaration of the real document. Every
// route stays, but the document is no longer one that the guard can read.
func TestOpenAPIVersion(t *testing.T) {
	t.Parallel()
	data, err := fs.ReadFile(repoRoot(), openAPIDocument)
	if err != nil {
		t.Fatal(err)
	}
	const declared = "openapi: 3.0.3\n"
	if !strings.HasPrefix(string(data), declared) {
		t.Fatalf("the document does not start with %q", declared)
	}
	for name, declaration := range map[string]string{
		"removed":         "",
		"empty":           "openapi:\n",
		"another version": "openapi: 3.1.0\n",
		"Swagger":         "swagger: \"2.0\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := openAPILines([]byte(strings.Replace(string(data), declared, declaration, 1)))
			wantErr(t, err, errOpenAPIForm.Error())
			wantErr(t, err, "OpenAPI version")
		})
	}
}

// TestOpenAPIUnreadable gives the guard forms it does not know, which must not
// pass as a document that offers nothing.
func TestOpenAPIUnreadable(t *testing.T) {
	const op = "paths:\n  /a:\n    get:\n"
	const schemes = "components: {securitySchemes: {Key: "
	for _, tc := range []struct{ document, want string }{
		{"paths: {}\n", "no operation"},
		{"paths: [\n", "yaml"},
		{op + "      callbacks: {}\n", `"callbacks"`},
		{op + "      servers: []\n", "without a server"},
		{op + "      servers: [{description: a}]\n", `the URL ""`},
		{op + "      servers: [{url: 'http://{host}'}]\n", "the URL"},
		{op + "      servers: [{url: http://a, variables: {}}]\n", `"variables"`},
		{"servers: {url: http://a}\n" + op + "      tags: [a]\n", "/a.get"},
		{op + "      security:\n", "without a list"},
		{op + "      security: {Key: []}\n", "/a.get"},
		{op + "      security: [null]\n", "empty entry"},
		{op + "      security: [{Key: []}]\n", `securitySchemes.Key has the type ""`},
		{op + "      security: [{Key: [read]}]\n" + schemes + "{type: http, scheme: bearer}}}\n", "scopes"},
		{op + "      security: [{Key: []}]\n" + schemes + "{type: oauth2, flows: {}}}}\n", `the type "oauth2"`},
		{op + "      security: [{Key: []}]\n" + schemes + "{type: apiKey, in: body, name: k}}}\n", "where the key goes"},
		{op + "      security: [{Key: []}]\n" + schemes + "{type: apiKey, in: query}}}\n", "where the key goes"},
		{op + "      security: [{Key: []}]\n" + schemes + "{type: http}}}\n", "no scheme"},
		{op + "      security: [{Key: []}]\n" + schemes + "{type: http, scheme: basic, x-realm: a}}}\n", `"x-realm"`},
		{op + "      parameters: [{$ref: x}]\n", `"$ref"`},
		{op + "      parameters: [{name: q, in: query}, {name: q, in: query}]\n", "query:q twice"},
		{op + "      parameters: [{name: X-Q, in: header}, {name: x-q, in: header}]\n", "header:x-q twice"},
		{op + "      responses: {200: {content: {a/b: {schema: {allOf: []}}}}}\n", `"allOf"`},
		{op + "      responses: {200: {content: {a/b: {encoding: {a: {contentType: text/plain}}}}}}\n", `"encoding"`},
		{op + "      responses: {200: {headers: {X-A: {required: often}}}}\n", ".header:X-A"},
		{op + "      responses: {200: {content: {a/b: {schema: {$ref: '#/x'}}}}}\n", "refers to"},
		{op + "      parameters: [{name: q, in: query, schema: {$ref: '#/x'}}]\n", "refers to"},
		{op + "      parameters: [{name: q, in: query, schema: {type: number, default: .inf}}]\n", "default that is not JSON"},
		{op + "      parameters: [{name: q, in: query, schema: {type: number, enum: [.inf]}}]\n", "enum that is not JSON"},
	} {
		lines, err := openAPITestLines(tc.document)
		if err == nil {
			t.Errorf("%q is read as %q", tc.document, lines)
			continue
		}
		wantErr(t, err, errOpenAPIForm.Error())
		wantErr(t, err, tc.want)
	}
}

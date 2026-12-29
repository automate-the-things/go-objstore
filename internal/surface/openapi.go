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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// OpenAPIFile is the baseline of the OpenAPI schemas, from the repository root.
const OpenAPIFile = "api/surface/openapi.txt"

// openAPIVersion matches the versions of the OpenAPI format that the guard reads.
// Another version, or none, gives the same text another meaning.
var openAPIVersion = regexp.MustCompile(`^3\.0\.[0-9]+$`)

// openAPIDocument is the OpenAPI document, from the repository root.
const openAPIDocument = "api/openapi/objstore.yaml"

const schemaRef = "#/components/schemas/"

var errOpenAPIForm = errors.New("the OpenAPI document has a form the guard does not know")

// openAPIObject is a mapping of the document whose keys are all known.
type openAPIObject map[string]yaml.Node

// openAPIReader collects the lines of the baseline. The first form it does not
// know stops it.
type openAPIReader struct {
	schemas map[string]yaml.Node
	// servers applies to a path that has no list of its own.
	servers yaml.Node
	// security applies to an operation that has no requirement of its own.
	security        yaml.Node
	securitySchemes map[string]yaml.Node

	lines []string
	err   error
}

// OpenAPIGuard compares the parameters, request bodies and responses of the
// OpenAPI document of the repository at root with OpenAPIFile. The routes have
// their own guard, RESTGuard.
func OpenAPIGuard(root string) (Guard, error) {
	data, err := fs.ReadFile(os.DirFS(root), openAPIDocument)
	if err != nil {
		return Guard{}, fmt.Errorf("%s: %w", openAPIDocument, err)
	}
	lines, err := openAPILines(data)
	if err != nil {
		return Guard{}, fmt.Errorf("%s: %w", openAPIDocument, err)
	}
	return LineGuard("OpenAPI document", OpenAPIFile, lines), nil
}

// openAPILines lists what a client sends and reads, one line each:
//
//	/objects.get operation
//	/objects.get operation-id listObjects
//	/objects.get tag objects
//	/objects.get no-security
//	/objects.get server 0 http://localhost:8080
//	/objects.get.query:limit parameter integer maximum=1000 minimum=1
//	/objects.get.query:limit default 100
//	/objects.get.query:tags parameter array
//	/objects.get.query:tags.[] items string
//	/objects.get.responses.200.application/json.schema ref ListObjectsResponse
//	/objects.get.responses.200.application/json.schema.objects property array
//	components.schemas.ListObjectsResponse component
//
// A generated client names its types after the components, so each component has
// a line and so has each reference to one. What is in a component is listed at
// the places that refer to it. A kind that starts with "required-" is what a
// client must send. In a response a property or a header that is always there
// has a second line, "present", so one that can be absent from then on is a
// removed line.
//
// A generator can make a class for each tag, with the operations that have it as
// methods, and one more class for the operations with no tag. So an operation has
// a line for each of its tags, or "no-tag".
//
// An operation has one line for each security requirement that is enough to call
// it, "no-security" when a call without credentials is. An operation that starts
// to need credentials loses that line. The schemes that the requirements name
// have a line each.
//
// An operation has a line for each server that a client can send it to, with the
// place of the server in the list. A generated client sends to the first one
// when it is told nothing else, and its caller can choose another one by its
// place. So a server can only be added at the end.
//
// The enum of a request has a line for each value, "accepts", so a further value
// is an addition and a lost one is not. The enum of a response is one line,
// because a client can fail on a value that it does not know. A schema that both
// use is listed at both places, so the line of the response decides.
//
// A name with a dot, a space or a percent sign in it is written as in a URL,
// "client%2Eversion", so the part before the last dot of a symbol is what has
// the name.
//
// A default has its own line, in JSON. It says what the server does for a client
// that leaves the value out, so a changed or a removed default is incompatible.
// A default where there was none is an addition: the document did not say before
// what happens without the value, so it takes back no promise.
func openAPILines(data []byte) ([]string, error) {
	var doc struct {
		OpenAPI    string                   `yaml:"openapi"`
		Paths      map[string]openAPIObject `yaml:"paths"`
		Servers    yaml.Node                `yaml:"servers"`
		Security   yaml.Node                `yaml:"security"`
		Components struct {
			Schemas         map[string]yaml.Node `yaml:"schemas"`
			SecuritySchemes map[string]yaml.Node `yaml:"securitySchemes"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", errOpenAPIForm, err)
	}
	if !openAPIVersion.MatchString(doc.OpenAPI) {
		return nil, fmt.Errorf("%w: it declares the OpenAPI version %q, not 3.0.x", errOpenAPIForm, doc.OpenAPI)
	}
	r := &openAPIReader{
		schemas:         doc.Components.Schemas,
		servers:         doc.Servers,
		security:        doc.Security,
		securitySchemes: doc.Components.SecuritySchemes,
	}
	for path, item := range doc.Paths {
		r.path(path, item)
	}
	if r.err == nil && len(r.lines) == 0 {
		r.fail("it documents no operation")
	}
	if r.err != nil {
		return nil, r.err
	}
	for name := range r.schemas {
		r.add("components.schemas."+openAPIName(name), "component", "")
	}
	slices.Sort(r.lines)
	return slices.Compact(r.lines), nil
}

func (r *openAPIReader) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf("%w: %s", errOpenAPIForm, fmt.Sprintf(format, args...))
	}
}

// openAPIName writes a name of the document as one part of a symbol. A dot
// separates the parts and a space ends the symbol, so neither stays as it is.
func openAPIName(name string) string {
	return strings.NewReplacer("%", "%25", ".", "%2E", " ", "%20").Replace(name)
}

func (r *openAPIReader) add(symbol, kind, detail string) {
	line := symbol + " " + kind
	if detail != "" {
		line += " " + detail
	}
	r.lines = append(r.lines, line)
}

func (r *openAPIReader) decode(at string, node yaml.Node, into any) {
	if node.IsZero() {
		return
	}
	if err := node.Decode(into); err != nil {
		r.fail("%s: %v", at, err)
	}
}

// object reads a mapping and refuses a key that is not in known.
func (r *openAPIReader) object(at string, node yaml.Node, known ...string) openAPIObject {
	var o openAPIObject
	r.decode(at, node, &o)
	r.check(at, o, known...)
	return o
}

func (r *openAPIReader) check(at string, o openAPIObject, known ...string) {
	for key := range o {
		if !slices.Contains(known, key) {
			r.fail("%s has the key %q", at, key)
		}
	}
}

func (r *openAPIReader) text(at string, node yaml.Node) string {
	var s string
	r.decode(at, node, &s)
	return s
}

func (r *openAPIReader) flag(at string, node yaml.Node) bool {
	var b bool
	r.decode(at, node, &b)
	return b
}

func (r *openAPIReader) path(path string, item openAPIObject) {
	methods := []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}
	r.check(path, item, append(methods, "parameters", "servers", "summary", "description")...)
	for _, method := range methods {
		node, ok := item[method]
		if !ok {
			continue
		}
		symbol := path + "." + method
		op := r.object(symbol, node, "summary", "description", "operationId", "tags", "servers",
			"parameters", "requestBody", "responses", "security")
		r.add(symbol, "operation", "")
		if id := r.text(symbol, op["operationId"]); id != "" {
			// A generated client names its method after it.
			r.add(symbol, "operation-id", id)
		}
		r.tags(symbol, op["tags"])
		r.requirements(symbol, op)
		r.serverLines(symbol, item, op)
		r.parameters(symbol, item["parameters"], op["parameters"])
		if body, ok := op["requestBody"]; ok {
			at := symbol + ".request"
			o := r.object(at, body, "required", "description", "content")
			r.add(at, requiredIf(r.flag(at, o["required"]), "body"), "")
			r.content(at, o["content"], true)
		}
		r.responses(symbol, op["responses"])
	}
}

// tags adds the tags of an operation.
func (r *openAPIReader) tags(operation string, node yaml.Node) {
	var names []string
	r.decode(operation, node, &names)
	if len(names) == 0 {
		r.add(operation, "no-tag", "")
	}
	for _, name := range names {
		if name == "" {
			r.fail("%s has an empty tag", operation)
		}
		r.add(operation, "tag", openAPIName(name))
	}
}

// serverLines adds the servers of an operation: its own ones, else those of its
// path, else those of the document. OpenAPI has the server "/" for a document
// without any.
func (r *openAPIReader) serverLines(operation string, item, op openAPIObject) {
	node := r.servers
	for _, o := range []openAPIObject{item, op} {
		if own, ok := o["servers"]; ok {
			node = own
		}
	}
	var list []yaml.Node
	r.decode(operation, node, &list)
	if len(list) == 0 {
		if !node.IsZero() {
			r.fail("%s has a servers key without a server", operation)
		}
		r.add(operation, "server", "0 /")
	}
	for i, node := range list {
		at := fmt.Sprintf("%s server %d", operation, i)
		url := r.text(at, r.object(at, node, "url", "description")["url"])
		if url == "" || strings.ContainsAny(url, "{} \n") {
			r.fail("%s has the URL %q", at, url)
		}
		r.add(operation, "server", fmt.Sprintf("%d %s", i, url))
	}
}

// requirements adds the security requirements of an operation. Each of them is
// enough on its own, and a client must meet all the schemes of the one it takes.
func (r *openAPIReader) requirements(operation string, op openAPIObject) {
	node, own := op["security"]
	if !own {
		node = r.security
	}
	list := []map[string][]string{}
	r.decode(operation, node, &list)
	if list == nil {
		r.fail("%s has a security key without a list", operation)
	}
	if len(list) == 0 {
		r.add(operation, "no-security", "")
	}
	for _, requirement := range list {
		names := slices.Sorted(maps.Keys(requirement))
		switch {
		case requirement == nil:
			r.fail("%s has an empty entry in its security list", operation)
		case len(names) == 0:
			r.add(operation, "no-security", "")
		default:
			r.add(operation, "security", strings.Join(names, "+"))
		}
		for _, name := range names {
			if len(requirement[name]) > 0 {
				r.fail("%s has scopes for the security scheme %q", operation, name)
			}
			r.securityScheme(name)
		}
	}
}

// securityScheme adds the line of a scheme that a requirement names.
func (r *openAPIReader) securityScheme(name string) {
	at := "components.securitySchemes." + openAPIName(name)
	var o openAPIObject
	r.decode(at, r.securitySchemes[name], &o)
	switch kind := r.text(at, o["type"]); kind {
	case "apiKey":
		r.check(at, o, "type", "description", "in", "name")
		in, key := r.text(at, o["in"]), r.text(at, o["name"])
		if !slices.Contains([]string{"cookie", "header", "query"}, in) || key == "" {
			r.fail("%s does not say where the key goes", at)
		}
		r.add(at, kind, in+" "+strconv.Quote(key))
	case "http":
		r.check(at, o, "type", "description", "scheme", "bearerFormat")
		scheme := r.text(at, o["scheme"])
		if scheme == "" {
			r.fail("%s has no scheme", at)
		}
		detail := strconv.Quote(scheme)
		if format := r.text(at, o["bearerFormat"]); format != "" {
			detail += " format=" + strconv.Quote(format)
		}
		r.add(at, kind, detail)
	default:
		r.fail("%s has the type %q", at, kind)
	}
}

// parameters adds the parameters that hold for an operation: those of its path
// and its own. The location and the name identify a parameter, and the one of
// the operation replaces that of the path.
func (r *openAPIReader) parameters(operation string, shared, own yaml.Node) {
	type parameter struct{ in, name string }
	effective := map[parameter]openAPIObject{}
	for _, list := range []*yaml.Node{&shared, &own} {
		var nodes []yaml.Node
		r.decode(operation, *list, &nodes)
		listed := map[parameter]bool{}
		for i := range nodes {
			o := r.object(operation, nodes[i], "name", "in", "required", "description", "schema", "example")
			id := parameter{r.text(operation, o["in"]), r.text(operation, o["name"])}
			if id.in == "header" {
				id.name = strings.ToLower(id.name) // HTTP does not tell them apart
			}
			if listed[id] {
				r.fail("%s lists the parameter %s:%s twice", operation, id.in, id.name)
			}
			listed[id] = true
			effective[id] = o
		}
	}
	for id, o := range effective {
		at := operation + "." + id.in + ":" + openAPIName(r.text(operation, o["name"]))
		r.walk(at, requiredIf(r.flag(at, o["required"]), "parameter"), o["schema"], true, nil)
	}
}

func (r *openAPIReader) responses(operation string, node yaml.Node) {
	var responses openAPIObject
	r.decode(operation, node, &responses)
	for code := range responses {
		at := operation + ".responses." + code
		o := r.object(at, responses[code], "description", "headers", "content")
		r.add(at, "response", "")
		var headers openAPIObject
		r.decode(at, o["headers"], &headers)
		for name := range headers {
			h := r.object(at, headers[name], "schema", "description", "required", "example")
			symbol := at + ".header:" + openAPIName(name)
			r.walk(symbol, "header", h["schema"], false, nil)
			if r.flag(symbol, h["required"]) {
				r.add(symbol, "present", "")
			}
		}
		r.content(at, o["content"], false)
	}
}

func (r *openAPIReader) content(at string, node yaml.Node, request bool) {
	var media openAPIObject
	r.decode(at, node, &media)
	for name := range media {
		symbol := at + "." + openAPIName(name)
		o := r.object(symbol, media[name], "schema", "example", "examples")
		r.add(symbol, "media", "")
		if schema, ok := o["schema"]; ok {
			r.walk(symbol+".schema", "schema", schema, request, nil)
		}
	}
}

// schema returns the keys of a schema.
func (r *openAPIReader) schema(at string, node yaml.Node) openAPIObject {
	return r.object(at, node, "$ref", "type", "format", "description", "properties", "required", "items",
		"additionalProperties", "enum", "default", "example", "maximum", "minimum")
}

// reference returns the component that a schema refers to.
func (r *openAPIReader) reference(at string, schema openAPIObject) (name string, target yaml.Node, ok bool) {
	ref, ok := schema["$ref"]
	if !ok {
		return "", target, false
	}
	name, found := strings.CutPrefix(ref.Value, schemaRef)
	target, known := r.schemas[name]
	if !found || !known || len(schema) != 1 {
		r.fail("%s refers to %q", at, ref.Value)
		return "", target, false
	}
	return name, target, true
}

// describe writes what limits the values of a schema. In a request it says only
// that an enum does: addValues has a line for each value.
func (r *openAPIReader) describe(at string, schema openAPIObject, request bool) string {
	kind := r.text(at, schema["type"])
	if kind == "" {
		kind = "any"
		if _, ok := schema["properties"]; ok {
			kind = "object"
		}
	}
	if format := r.text(at, schema["format"]); format != "" {
		kind += ":" + format
	}
	if node, ok := schema["enum"]; ok {
		kind += " enum"
		if !request {
			kind += "=[" + strings.Join(r.enum(at, node), ",") + "]"
		}
	}
	for _, limit := range []string{"maximum", "minimum"} {
		if node, ok := schema[limit]; ok {
			kind += " " + limit + "=" + node.Value
		}
	}
	return kind
}

// addValues adds a line for each value that the enum of a request accepts.
func (r *openAPIReader) addValues(at string, schema openAPIObject) {
	if node, ok := schema["enum"]; ok {
		for _, value := range r.enum(at, node) {
			r.add(at, "accepts", value)
		}
	}
}

// enum returns the values of an enum, sorted and in JSON, which tells a value
// with a separator in it from two values, and the text "1" from the number 1.
func (r *openAPIReader) enum(at string, node yaml.Node) []string {
	var values []any
	r.decode(at, node, &values)
	texts := make([]string, 0, len(values))
	for _, value := range values {
		texts = append(texts, r.json(at, "an enum", value))
	}
	slices.Sort(texts)
	return texts
}

// json writes a value of the document, which is part of what.
func (r *openAPIReader) json(at, what string, value any) string {
	text, err := json.Marshal(value)
	if err != nil {
		r.fail("%s has %s that is not JSON: %v", at, what, err)
	}
	return string(text)
}

// addDefault adds the line of the default of a schema. JSON tells the text
// "false" from the value false and keeps a text with a line break on one line.
func (r *openAPIReader) addDefault(at string, schema openAPIObject) {
	node, ok := schema["default"]
	if !ok {
		return
	}
	var value any
	r.decode(at, node, &value)
	r.add(at, "default", r.json(at, "a default", value))
}

// extraLimit writes what additionalProperties lets into an object. In a request
// a schema there refuses names and values that a client could send without it,
// so the line of the object says so. What refuses nothing is not written: it is
// equal to no additionalProperties.
func (r *openAPIReader) extraLimit(at string, extra yaml.Node, request bool) string {
	if extra.Kind == yaml.ScalarNode {
		if request && extra.Value == "true" {
			return ""
		}
		return " additionalProperties=" + extra.Value
	}
	if !request {
		return ""
	}
	for key := range r.schema(at+".{}", extra) {
		if !slices.Contains([]string{"default", settingDescription, "example"}, key) {
			return " additionalProperties=schema"
		}
	}
	return ""
}

// walk adds the line of the schema at symbol and those of what is in it. A
// referenced schema is written out at every place that uses it, after a line
// with its name.
func (r *openAPIReader) walk(symbol, kind string, node yaml.Node, request bool, seen []string) {
	schema := r.schema(symbol, node)
	if name, target, ok := r.reference(symbol, schema); ok {
		if slices.Contains(seen, name) {
			r.add(symbol, kind, "recursive "+name)
			return
		}
		r.add(symbol, "ref", name)
		r.walk(symbol, kind, target, request, append(slices.Clone(seen), name))
		return
	}
	detail := r.describe(symbol, schema, request)
	extra, hasExtra := schema["additionalProperties"]
	if hasExtra {
		detail += r.extraLimit(symbol, extra, request)
	}
	r.add(symbol, kind, detail)
	if request {
		r.addValues(symbol, schema)
	}
	r.addDefault(symbol, schema)
	if items, ok := schema["items"]; ok {
		r.walk(symbol+".[]", "items", items, request, seen)
	}
	if hasExtra && extra.Kind != yaml.ScalarNode {
		r.walk(symbol+".{}", "values", extra, request, seen)
	}
	var properties openAPIObject
	r.decode(symbol, schema["properties"], &properties)
	var required []string
	r.decode(symbol, schema["required"], &required)
	for _, name := range required {
		if _, ok := properties[name]; ok {
			continue
		}
		// A name that only the list has: additionalProperties describes its value.
		var value yaml.Node
		if hasExtra && extra.Kind != yaml.ScalarNode {
			value = extra
		}
		if properties == nil {
			properties = openAPIObject{}
		}
		properties[name] = value
	}
	for name := range properties {
		child := symbol + "." + openAPIName(name)
		isRequired := slices.Contains(required, name)
		r.walk(child, requiredIf(request && isRequired, "property"), properties[name], request, seen)
		if !request && isRequired {
			r.add(child, "present", "")
		}
	}
}

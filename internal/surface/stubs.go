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
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// An SDK that ships generated gRPC code offers what that code declares, which
// can fall behind the proto file of the server. These readers list the
// messages of the descriptor inside the generated code, and the RPCs of the
// generated client. A Python RPC also names the method that calls it. The Python
// code holds the server side too, so its classes and functions are listed with
// their parameters, and each RPC that a registration function serves. The
// methods of a Ruby client have the names of the RPCs, so there the constant
// that holds the client is listed. So is each constant of a Ruby message or
// enum, because the serialized descriptor does not hold it.

var (
	pythonDescriptor = regexp.MustCompile(`AddSerializedFile\(\s*b(['"])`)
	rubyDescriptor   = regexp.MustCompile(`descriptor_data\s*=\s*(")`)
	// pythonHolder matches what holds a call: a class, or a function outside
	// every class.
	pythonHolder = regexp.MustCompile(`(?m)^(?:class|def)\s+(\w+)`)
	// pythonServed matches what binds the handlers before it to a service.
	pythonServed = regexp.MustCompile(`grpc\.method_handlers_generic_handler\(\s*'([\w.]+)', rpc_method_handlers\)`)
	rubyService  = regexp.MustCompile(`self\.service_name\s*=\s*'([\w.]+)'`)
	rubyCall     = regexp.MustCompile(`(?m)^\s*rpc[\s(].*$`)
	rubyRPC      = regexp.MustCompile(`^\s*rpc :(\w+), ([\w:]+|stream\([\w:]+\)), ([\w:]+|stream\([\w:]+\))$`)
	rubyModule   = regexp.MustCompile(`^(\s*)(?:module|class) (\w+)`)
	rubyStub     = regexp.MustCompile(`^(\s*)(\w+) = (\w+)\.rpc_stub_class$`)
	rubyClass    = regexp.MustCompile(`^([A-Z][\w:]*) = ::Google::Protobuf::DescriptorPool\.generated_pool` +
		`\.lookup\("([\w.]+)"\)\.(msgclass|enummodule)$`)
	rubyModuleLine = regexp.MustCompile(`^module [A-Z]\w*$`)
	// rubyPreamble matches what loads the descriptor, before the first module.
	rubyPreamble = regexp.MustCompile(`^(require '[\w/]+'|descriptor_data = ".*"|` +
		`pool = ::Google::Protobuf::DescriptorPool\.generated_pool|pool\.add_serialized_file\(descriptor_data\))$`)
)

// pythonStubs lists the generated code of the Python SDK.
func pythonStubs(fsys fs.FS) []string {
	var lines []string
	for _, file := range stubFiles(fsys, "objstore/proto/*_pb2.py") {
		lines = append(lines, pythonStubModule(file)+" module")
		source := sdkRead(fsys, file)
		d := readDescriptor(file, source, pythonDescriptor)
		lines = append(lines, descriptorLines(d)...)
		lines = append(lines, pythonBound(file, source, d)...)
	}
	for _, file := range stubFiles(fsys, "objstore/proto/*_pb2_grpc.py") {
		source := sdkRead(fsys, file)
		for _, form := range pythonForms {
			lines = append(lines, form.lines(file, source)...)
		}
		lines = append(lines, pythonDeclared(file, source)...)
	}
	for _, file := range sdkFiles(fsys, "objstore", ".pyi") {
		if path.Dir(file) != "objstore/proto" || !strings.HasSuffix(file, "_pb2.pyi") {
			sdkFail(file, 0, "the reader knows only the type stubs of the generated messages")
		}
		lines = append(lines, pythonTypes(file, sdkRead(fsys, file))...)
	}
	return lines
}

// pythonBuild matches the statements of a generated module that make its
// names, in their order. The last one puts the messages, the enums and their
// values into the module: the descriptor alone gives a caller none of them.
var pythonBuild = []*regexp.Regexp{
	regexp.MustCompile(`^DESCRIPTOR ?= ?_descriptor_pool\.Default\(\)\.AddSerializedFile\(b ?(?s:'.*'|".*")\)$`),
	regexp.MustCompile(`^_globals ?= ?globals\(\)$`),
	regexp.MustCompile(`^_builder\.BuildMessageAndEnumDescriptors\(DESCRIPTOR, ?_globals\)$`),
	regexp.MustCompile(`^_builder\.BuildTopDescriptorsAndMessages\(DESCRIPTOR, ?'([\w.]+)', ?_globals\)$`),
}

var (
	// pythonBefore matches what stands before those statements.
	pythonBefore = regexp.MustCompile(`^(_runtime_version\.ValidateProtobufRuntimeVersion\(.*\)|_sym_db ?= ?_symbol_database\.Default\(\))$`)
	// pythonAfter matches what changes a descriptor and no name.
	pythonAfter = regexp.MustCompile(`^(if not _descriptor\._USE_C_DESCRIPTORS ?:|_globals\['\w+'\]\._\w+ ?= ?(None|\d+|b ?(?s:'.*'|".*")))$`)
	// pythonImported matches the name that a generated module gives to an import.
	pythonImported = regexp.MustCompile(`^(_\w+|\w+_pb2)$`)
)

// pythonBound lists the names that a generated module has when it is loaded,
// and the module that its classes say they come from. Any other statement could
// bind or remove a name, so it is refused.
func pythonBound(file, source string, d *descriptorpb.FileDescriptorProto) []string {
	var lines []string
	module := pythonStubModule(file)
	step := 0
	for _, l := range pythonLines(file, source) {
		if l.tokens[0].quoted && len(l.tokens) == 1 {
			continue
		}
		text, top := typeText(l.tokens), l.tokens[0].col == 0
		switch {
		case top && step < len(pythonBuild) && pythonBuild[step].MatchString(text):
			if step == len(pythonBuild)-1 {
				lines = append(lines, module+" classes-of "+pythonBuild[step].FindStringSubmatch(text)[1])
				lines = append(lines, boundLines(module+".", d)...)
			}
			step++
		case top && step == 0 && l.peek() == importFrom:
			_, names := pythonImport(l)
			for _, name := range names {
				if !pythonImported.MatchString(name.exported) {
					sdkFail(file, 0, "the reader does not know the import of the public name %s", name.exported)
				}
			}
		case top && step == 0 && pythonBefore.MatchString(text):
		case step >= len(pythonBuild)-1 && pythonAfter.MatchString(text):
		default:
			l.refuse("a statement of a generated module")
		}
	}
	return lines
}

// boundLines lists the names that the builder of the Python library binds for
// the top-level declarations of a descriptor.
func boundLines(prefix string, d *descriptorpb.FileDescriptorProto) []string {
	var lines []string
	for _, m := range d.GetMessageType() {
		lines = append(lines, prefix+m.GetName()+" bound message")
	}
	for _, e := range d.GetEnumType() {
		lines = append(lines, prefix+e.GetName()+" bound enum")
		for _, v := range e.GetValue() {
			lines = append(lines, prefix+v.GetName()+" bound value "+strconv.Itoa(int(v.GetNumber())))
		}
	}
	return lines
}

func pythonStubModule(file string) string { return strings.TrimSuffix(path.Base(file), path.Ext(file)) }

// pythonTypes lists what the type stub of the generated messages declares. A
// type checker reads only the stub, and nothing binds it to the descriptor that
// decides at run time. Each type names its module in full, whatever name the
// stub imports it under.
func pythonTypes(file, source string) []string {
	p := &pythonReader{file: file}
	aliases := map[string]string{}
	for _, l := range pythonLines(file, source) {
		if l.peek() == importFrom {
			line := l.tokens[0].line
			module, names := pythonImport(l)
			for _, name := range names {
				if !pythonPrivate(name.exported) {
					sdkFail(file, line, "the reader does not know the import of the public name %s", name.exported)
				}
				aliases[name.exported] = module + "." + name.imported
			}
			continue
		}
		for i, t := range l.tokens {
			if full := aliases[t.text]; full != "" && !t.quoted && (i == 0 || l.tokens[i-1].text != ".") {
				l.tokens[i].text = full
			}
		}
		p.lines = append(p.lines, l)
	}
	p.types(pythonStubModule(file)+".", 0)
	return p.out
}

// types lists the classes, attributes and constructors of a type stub. A new
// attribute asks nothing of a caller, so it is not required as the field of a
// model is.
func (p *pythonReader) types(prefix string, indent int) {
	for len(p.lines) > 0 {
		l := p.lines[0]
		switch col := l.tokens[0].col; {
		case col < indent:
			return
		case col > indent:
			l.fail("an indented line")
		}
		p.lines = p.lines[1:]
		switch l.peek() {
		case keywordClass:
			l.next()
			name := l.name("a class")
			p.add("%s%s class", prefix, name)
			for _, base := range l.split(l.group("a class"), ",") {
				p.add("%s%s extends %s", prefix, name, typeText(base.tokens))
			}
			l.expect(":", "a class")
			l.end("a class")
			if len(p.lines) == 0 || p.lines[0].tokens[0].col <= indent {
				sdkFail(p.file, 0, "the class %s has no body", name)
			}
			p.types(prefix+name+".", p.lines[0].tokens[0].col)
		case "def":
			p.typedConstructor(prefix, l)
		case "__slots__": // the names of the fields, for the methods of the class
			l.next()
			l.expect("=", "the slots")
			l.group("the slots")
			l.end("the slots")
		default:
			name := l.name("a statement")
			l.expect(":", "a statement")
			p.add("%s%s attribute %s", prefix, name, p.typeOf(l.until(false, "=")))
			l.end("a statement")
		}
	}
}

// typedConstructor lists the parameters of the constructor of a message. The
// message takes them only by their names, so their order says nothing.
func (p *pythonReader) typedConstructor(prefix string, l *sdkReader) {
	l.next()
	l.expect("__init__", "a method")
	symbol := prefix + "__init__"
	p.add("%s method", symbol)
	parameters := l.split(l.group("a constructor"), ",")
	for _, text := range []string{"->", "None", ":", ellipsis} {
		l.expect(text, "a constructor")
	}
	l.end("a constructor")
	if len(parameters) == 0 || typeText(parameters[0].tokens) != "self" {
		sdkFail(p.file, 0, "%s has no self", symbol)
	}
	for _, parameter := range parameters[1:] {
		name := parameter.name("a parameter")
		parameter.expect(":", "a parameter")
		annotation := p.typeOf(parameter.until(false, "="))
		required := !parameter.accept("=")
		if !required {
			parameter.expect(ellipsis, "a default")
		}
		parameter.end("a parameter")
		p.add("%s.%s: %s %s", symbol, name, requiredIf(required, "keyword-parameter"), annotation)
	}
}

// pythonDeclared lists the classes and functions of a generated file with
// their parameters. The statements before the first of them only check the
// version of grpc.
func pythonDeclared(file, source string) []string {
	p := &pythonReader{file: file, lines: pythonLines(file, source)}
	for len(p.lines) > 0 && !slices.Contains([]string{keywordClass, "def", "@"}, p.lines[0].peek()) {
		p.lines = p.lines[1:]
	}
	p.block(pythonStubModule(file)+".", 0, pythonModule)
	return p.out
}

// pythonForm is one way in which generated Python code binds a method to an
// RPC.
type pythonForm struct {
	// what names the code in an error, and kind is the kind of its line.
	what, kind string
	// start matches each place that needs the form, and call the whole of it.
	// The groups of call are method, mode, service, rpc, request and response.
	start, call *regexp.Regexp
}

var pythonForms = []pythonForm{
	{
		"a call of the channel", "rpc",
		regexp.MustCompile(`channel\.\w+\(`),
		regexp.MustCompile(`self\.(?P<method>\w+)\s*=\s*channel\.` + pythonMode + `\(\s*` + pythonPath + `,\s*` +
			`request_serializer=\w+\.(?P<request>\w+)\.SerializeToString,\s*` +
			`response_deserializer=\w+\.(?P<response>\w+)\.FromString`),
	},
	{
		"a call without a stub", "rpc",
		regexp.MustCompile(`grpc\.experimental\.\w+\(`),
		regexp.MustCompile(`def (?P<method>\w+)\([^:]*\):\s*return grpc\.experimental\.` + pythonMode + `\(\s*\w+,\s*\w+,\s*` + pythonPath + `,\s*` +
			`\w+\.(?P<request>\w+)\.SerializeToString,\s*\w+\.(?P<response>\w+)\.FromString`),
	},
	{
		"a handler of the server", "handler",
		regexp.MustCompile(`rpc_method_handler\(`),
		regexp.MustCompile(`'(?P<rpc>\w+)': grpc\.` + pythonMode + `_rpc_method_handler\(\s*servicer\.(?P<method>\w+),\s*` +
			`request_deserializer=\w+\.(?P<request>\w+)\.FromString,\s*` +
			`response_serializer=\w+\.(?P<response>\w+)\.SerializeToString`),
	},
}

const (
	pythonMode = `(?P<mode>unary_unary|unary_stream|stream_unary|stream_stream)`
	pythonPath = `'/(?P<service>[\w.]+)/(?P<rpc>\w+)'`
)

// lines lists the RPCs that source binds in this form. A caller uses the name
// of the method, which is not bound to the path of the RPC.
func (f pythonForm) lines(file, source string) []string {
	calls := f.call.FindAllStringSubmatchIndex(source, -1)
	if len(calls) != len(f.start.FindAllString(source, -1)) {
		sdkFail(file, 0, "%s has a form the reader does not know", f.what)
	}
	holders := pythonHolder.FindAllStringSubmatchIndex(source, -1)
	var lines []string
	for _, at := range calls {
		group := func(name string) string {
			n := f.call.SubexpIndex(name)
			if n < 0 {
				return ""
			}
			return source[at[2*n]:at[2*n+1]]
		}
		holder := ""
		for _, h := range holders {
			if h[0] < at[0] {
				holder = source[h[2]:h[3]]
			}
		}
		if holder == "" {
			sdkFail(file, 0, "%s is outside a class", f.what)
		}
		service := group("service")
		if service == "" { // the service follows all its handlers
			served := pythonServed.FindStringSubmatch(source[at[1]:])
			if served == nil {
				sdkFail(file, 0, "%s has no service", f.what)
			}
			service = served[1]
		}
		lines = append(lines, "proto."+service+"."+group("rpc")+" "+f.kind+" "+group("mode")+" "+group("request")+" "+group("response")+
			" as "+pythonStubModule(file)+"."+holder+"."+group("method"))
	}
	return lines
}

// rubyStubs lists the generated code of the Ruby SDK.
func rubyStubs(fsys fs.FS) []string {
	var lines []string
	for _, file := range stubFiles(fsys, "lib/objstore/proto/*_pb.rb") {
		source := sdkRead(fsys, file)
		if !strings.HasSuffix(path.Base(file), "_services_pb.rb") {
			declared := descriptorLines(readDescriptor(file, source, rubyDescriptor))
			lines = append(append(lines, declared...), rubyClasses(file, source, declared)...)
			continue
		}
		service := ""
		// services holds the service of each class by the full name of the class.
		services := map[string]string{}
		var scopes []rubyNamespace
		for _, line := range strings.Split(source, "\n") {
			if m := rubyModule.FindStringSubmatch(line); m != nil {
				scopes = append(enclosing(scopes, len(m[1])), rubyNamespace{len(m[1]), m[2]})
			}
			if m := rubyService.FindStringSubmatch(line); m != nil {
				service = m[1]
				services[qualified(scopes, "")] = service
			}
			if strings.Contains(line, "rpc_stub_class") {
				m := rubyStub.FindStringSubmatch(line)
				if m == nil {
					sdkFail(file, 0, "the reader does not know the stub %q", strings.TrimSpace(line))
				}
				scopes = enclosing(scopes, len(m[1]))
				of := services[qualified(scopes, m[3])]
				if of == "" {
					sdkFail(file, 0, "the stub %s is of the class %s, which has no service", m[2], m[3])
				}
				lines = append(lines, qualified(scopes, m[2])+" stub-class "+of)
			}
			if !rubyCall.MatchString(line) {
				continue
			}
			m := rubyRPC.FindStringSubmatch(line)
			if m == nil || service == "" {
				sdkFail(file, 0, "the reader does not know the RPC %q", strings.TrimSpace(line))
			}
			lines = append(lines, "proto."+service+"."+m[1]+" rpc "+m[2]+" "+m[3])
		}
	}
	return lines
}

// rubyClasses lists the constants that hold the message classes and the enum
// modules of a generated file, each with the type of the descriptor that it is
// looked up by. A client reaches a type only by its constant. declared holds
// the lines of the descriptor.
func rubyClasses(file, source string, declared []string) []string {
	var lines []string
	var scopes []rubyNamespace
	for _, line := range strings.Split(source, "\n") {
		text := strings.TrimSpace(line)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		m := rubyClass.FindStringSubmatch(text)
		switch {
		case m != nil:
			kind, constant := "message", "message-class"
			if m[3] == "enummodule" {
				kind, constant = "enum", "enum-module"
			}
			if !slices.Contains(declared, "proto."+m[2]+" "+kind) {
				sdkFail(file, 0, "the constant %s is of the %s %s, which the descriptor does not declare", m[1], kind, m[2])
			}
			name := strings.ReplaceAll(m[1], "::", ".")
			lines = append(lines, qualified(enclosing(scopes, indent), name)+" "+constant+" "+m[2])
		case text == "end" && len(scopes) > 0:
			scopes = enclosing(scopes, indent)
		case rubyModuleLine.MatchString(text):
			scopes = append(enclosing(scopes, indent), rubyNamespace{indent, strings.TrimPrefix(text, "module ")})
		case len(scopes) > 0 || !rubyPreamble.MatchString(text):
			sdkFail(file, 0, "the reader does not know the line %q", text)
		}
	}
	return lines
}

// rubyNamespace is a module or class of generated Ruby code and its
// indentation.
type rubyNamespace struct {
	indent int
	name   string
}

// enclosing returns the scopes that hold a line with this indentation. The
// generated code closes each scope at the indentation that opened it.
func enclosing(scopes []rubyNamespace, indent int) []rubyNamespace {
	for len(scopes) > 0 && scopes[len(scopes)-1].indent >= indent {
		scopes = scopes[:len(scopes)-1]
	}
	return scopes
}

// qualified returns the full name of a constant in the scopes, or of the
// innermost scope when name is empty.
func qualified(scopes []rubyNamespace, name string) string {
	var names []string
	for _, s := range scopes {
		names = append(names, s.name)
	}
	if name != "" {
		names = append(names, name)
	}
	return strings.Join(names, ".")
}

func stubFiles(fsys fs.FS, pattern string) []string {
	files, err := fs.Glob(fsys, pattern)
	if err != nil {
		sdkFail(pattern, 0, "%v", err)
	}
	return files
}

// descriptorLines lists the messages and enums of the serialized descriptor
// that the string literal after start holds.
func readDescriptor(file, source string, start *regexp.Regexp) *descriptorpb.FileDescriptorProto {
	at := start.FindStringSubmatchIndex(source)
	if at == nil {
		sdkFail(file, 0, "it has no serialized descriptor")
	}
	data, ok := unquoteBytes(source[at[1]:], source[at[2]])
	if !ok {
		sdkFail(file, 0, "the literal of the descriptor cannot be read")
	}
	var d descriptorpb.FileDescriptorProto
	if err := proto.Unmarshal(data, &d); err != nil {
		sdkFail(file, 0, "the descriptor cannot be read: %v", err)
	}
	// The syntax decides which fields have a presence and which values an enum
	// takes, so the lines are complete only for the one that the reader knows.
	if d.GetSyntax() != "proto3" {
		sdkFail(file, 0, "the reader does not know the syntax %q", d.GetSyntax())
	}
	return &d
}

func descriptorLines(d *descriptorpb.FileDescriptorProto) []string {
	prefix := "proto." + d.GetPackage()
	lines := enumLines(prefix, d.GetEnumType())
	return append(lines, messageLines(prefix, d.GetMessageType())...)
}

func messageLines(prefix string, messages []*descriptorpb.DescriptorProto) []string {
	var lines []string
	for _, m := range messages {
		name := prefix + "." + m.GetName()
		kind := " message"
		if m.GetOptions().GetMapEntry() {
			// A field of this type is a map, not a list of messages.
			kind = " map-entry"
		}
		lines = append(lines, name+kind)
		for _, f := range m.GetField() {
			detail := strconv.Itoa(int(f.GetNumber())) + " " + f.GetType().String() + " " + f.GetLabel().String()
			if f.GetTypeName() != "" {
				detail += " " + f.GetTypeName()
			}
			// The presence of a field changes its accessors.
			if f.OneofIndex != nil {
				detail += " oneof " + m.GetOneofDecl()[f.GetOneofIndex()].GetName()
			}
			named := jsonName(f.GetName())
			if f.JsonName != nil {
				named = f.GetJsonName()
			}
			symbol := name + "." + f.GetName()
			lines = append(lines, symbol+" field "+detail, symbol+" json-name "+strconv.Quote(named))
		}
		lines = append(lines, enumLines(name, m.GetEnumType())...)
		lines = append(lines, messageLines(name, m.GetNestedType())...)
	}
	return lines
}

var protoUnderscore = regexp.MustCompile(`_[a-z]?`)

// jsonName returns the name that a field has in JSON when its descriptor gives
// none, by the rule of protoc: a letter after an underscore is a capital.
func jsonName(field string) string {
	return protoUnderscore.ReplaceAllStringFunc(field, func(s string) string { return strings.ToUpper(s[1:]) })
}

func enumLines(prefix string, enums []*descriptorpb.EnumDescriptorProto) []string {
	var lines []string
	for _, e := range enums {
		name := prefix + "." + e.GetName()
		lines = append(lines, name+" enum")
		for _, v := range e.GetValue() {
			lines = append(lines, name+"."+v.GetName()+" value "+strconv.Itoa(int(v.GetNumber())))
		}
	}
	return lines
}

// unquoteBytes reads the rest of a Python or Ruby string literal up to its
// closing quote.
func unquoteBytes(s string, quote byte) ([]byte, bool) {
	simple := map[byte]byte{
		'n': '\n', 't': '\t', 'r': '\r', 'f': '\f', 'v': '\v', 'b': '\b', 'a': '\a', 'e': 0x1b,
		'\\': '\\', '\'': '\'', '"': '"', '#': '#',
	}
	var data []byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == quote:
			return data, true
		case c != '\\':
			data = append(data, c)
		case i+1 >= len(s):
			return nil, false
		case s[i+1] == 'x' && i+3 < len(s):
			n, err := strconv.ParseUint(s[i+2:i+4], 16, 8)
			if err != nil {
				return nil, false
			}
			data = append(data, byte(n))
			i += 3
		default:
			b, ok := simple[s[i+1]]
			if !ok {
				return nil, false
			}
			data = append(data, b)
			i++
		}
	}
	return nil, false
}

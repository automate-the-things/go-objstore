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
// generated client. A Python RPC also names the stub method that calls it. The
// methods of a Ruby client have the names of the RPCs, so there the constant
// that holds the client is listed. So is each constant of a Ruby message or
// enum, because the serialized descriptor does not hold it.

var (
	pythonDescriptor = regexp.MustCompile(`AddSerializedFile\(\s*b(['"])`)
	rubyDescriptor   = regexp.MustCompile(`descriptor_data\s*=\s*(")`)
	pythonCall       = regexp.MustCompile(`channel\.(\w+)\(`)
	pythonStubClass  = regexp.MustCompile(`(?m)^class\s+(\w+)`)
	pythonRPC        = regexp.MustCompile(`self\.(\w+)\s*=\s*channel\.(unary_unary|unary_stream|stream_unary|stream_stream)\(\s*` +
		`'/([\w.]+)/(\w+)',\s*request_serializer=\w+\.(\w+)\.SerializeToString,\s*` +
		`response_deserializer=\w+\.(\w+)\.FromString`)
	rubyService = regexp.MustCompile(`self\.service_name\s*=\s*'([\w.]+)'`)
	rubyCall    = regexp.MustCompile(`(?m)^\s*rpc[\s(].*$`)
	rubyRPC     = regexp.MustCompile(`^\s*rpc :(\w+), ([\w:]+|stream\([\w:]+\)), ([\w:]+|stream\([\w:]+\))$`)
	rubyModule  = regexp.MustCompile(`^(\s*)(?:module|class) (\w+)`)
	rubyStub    = regexp.MustCompile(`^(\s*)(\w+) = (\w+)\.rpc_stub_class$`)
	rubyClass   = regexp.MustCompile(`^([A-Z][\w:]*) = ::Google::Protobuf::DescriptorPool\.generated_pool` +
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
		lines = append(lines, descriptorLines(file, sdkRead(fsys, file), pythonDescriptor)...)
	}
	for _, file := range stubFiles(fsys, "objstore/proto/*_pb2_grpc.py") {
		source := sdkRead(fsys, file)
		module := strings.TrimSuffix(path.Base(file), ".py")
		classes := pythonStubClass.FindAllStringSubmatchIndex(source, -1)
		rpcs := pythonRPC.FindAllStringSubmatchIndex(source, -1)
		if len(rpcs) != len(pythonCall.FindAllString(source, -1)) {
			sdkFail(file, 0, "a call of the channel has a form the reader does not know")
		}
		for _, at := range rpcs {
			class := ""
			for _, c := range classes {
				if c[0] < at[0] {
					class = source[c[2]:c[3]]
				}
			}
			if class == "" {
				sdkFail(file, 0, "a call of the channel is outside a class")
			}
			group := func(n int) string { return source[at[2*n]:at[2*n+1]] }
			// A caller uses the attribute of the class, which is not bound to
			// the path of the RPC.
			lines = append(lines, "proto."+group(3)+"."+group(4)+" rpc "+group(2)+" "+group(5)+" "+group(6)+
				" as "+module+"."+class+"."+group(1))
		}
	}
	return lines
}

// rubyStubs lists the generated code of the Ruby SDK.
func rubyStubs(fsys fs.FS) []string {
	var lines []string
	for _, file := range stubFiles(fsys, "lib/objstore/proto/*_pb.rb") {
		source := sdkRead(fsys, file)
		if !strings.HasSuffix(path.Base(file), "_services_pb.rb") {
			declared := descriptorLines(file, source, rubyDescriptor)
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
func descriptorLines(file, source string, start *regexp.Regexp) []string {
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
			lines = append(lines, name+"."+f.GetName()+" field "+detail)
		}
		lines = append(lines, enumLines(name, m.GetEnumType())...)
		lines = append(lines, messageLines(name, m.GetNestedType())...)
	}
	return lines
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

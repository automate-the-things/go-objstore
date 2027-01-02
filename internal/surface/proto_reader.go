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
	"os"
	"path"
	"strconv"
	"strings"

	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

const protoField = "a field"

// readProto returns the descriptor of the .proto file in the form that
// ProtoSet gives, without protoc, which the images of the CI do not have. It
// knows the forms that the contract uses. Any other form is an error, so no
// change of the source goes unseen.
func readProto(root string) (file *descriptorpb.FileDescriptorProto, err error) {
	defer func() {
		if r := recover(); r != nil {
			failure, ok := r.(sdkFailure)
			if !ok {
				panic(r)
			}
			file, err = nil, failure.err
		}
	}()
	// The comments, words and strings of the contract are those of C#.
	r := newReader(os.DirFS(root), ProtoSourceFile, csharp)
	p := &protoReader{
		file:  &descriptorpb.FileDescriptorProto{Name: new(path.Base(ProtoSourceFile))},
		kinds: map[string]descriptorpb.FieldDescriptorProto_Type{},
	}
	for !r.done() {
		p.item(r)
	}
	for _, resolve := range p.names {
		resolve()
	}
	f, err := protodesc.NewFile(p.file, protoregistry.GlobalFiles)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ProtoSourceFile, err)
	}
	return protodesc.ToFileDescriptorProto(f), nil
}

type protoReader struct {
	file *descriptorpb.FileDescriptorProto
	// kinds has the full name of every message and enum.
	kinds map[string]descriptorpb.FieldDescriptorProto_Type
	// names look up the types by name, once all of them are known.
	names []func()
}

func (p *protoReader) item(r *sdkReader) {
	switch {
	case r.accept("syntax"):
		p.file.Syntax = new(protoString(r))
	case r.accept("package"):
		p.file.Package = new(typeText(r.until(false, ";")))
	case r.accept("import"):
		p.imported(r)
	case r.accept("option"):
		r.expect("go_package", "an option")
		p.file.Options = &descriptorpb.FileOptions{GoPackage: new(protoString(r))}
	case r.accept("message"):
		p.file.MessageType = append(p.file.MessageType, p.message(r, p.file.GetPackage()))
		return
	case r.accept("enum"):
		p.file.EnumType = append(p.file.EnumType, p.enum(r, p.file.GetPackage()))
		return
	case r.accept("service"):
		p.file.Service = append(p.file.Service, p.service(r))
		return
	default:
		r.fail("an item")
	}
	r.expect(";", "an item")
}

// imported reads an import, of which the generated code of the file is in the
// program.
func (p *protoReader) imported(r *sdkReader) {
	at := *r
	name := protoText(r)
	f, err := protoregistry.GlobalFiles.FindFileByPath(name)
	if err != nil {
		at.fail("an import")
	}
	p.file.Dependency = append(p.file.Dependency, name)
	for i := range f.Messages().Len() {
		p.kinds[string(f.Messages().Get(i).FullName())] = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	}
	for i := range f.Enums().Len() {
		p.kinds[string(f.Enums().Get(i).FullName())] = descriptorpb.FieldDescriptorProto_TYPE_ENUM
	}
}

func protoString(r *sdkReader) string {
	r.expect("=", "a string")
	return protoText(r)
}

func protoText(r *sdkReader) string {
	if r.done() || !r.tokens[0].quoted {
		r.fail("a string")
	}
	text, err := strconv.Unquote(r.peek())
	if err != nil {
		r.fail("a string")
	}
	r.next()
	return text
}

// number reads the number of a field or an enum value and the end of its line.
func (p *protoReader) number(r *sdkReader, what string) *int32 {
	r.expect("=", what)
	n, err := strconv.ParseInt(r.peek(), 0, 32)
	if err != nil {
		r.fail(what)
	}
	r.next()
	r.expect(";", what)
	return new(int32(n))
}

func (p *protoReader) message(r *sdkReader, scope string) *descriptorpb.DescriptorProto {
	m := &descriptorpb.DescriptorProto{Name: new(r.name("a message"))}
	scope += "." + m.GetName()
	p.kinds[scope] = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	in := r.inside(r.group("a message"))
	for !in.done() {
		switch {
		case in.accept("message"):
			m.NestedType = append(m.NestedType, p.message(in, scope))
		case in.accept("enum"):
			m.EnumType = append(m.EnumType, p.enum(in, scope))
		case in.accept("oneof"):
			index := new(int32(len(m.OneofDecl))) // #nosec G115 -- the count of a source file
			m.OneofDecl = append(m.OneofDecl, &descriptorpb.OneofDescriptorProto{Name: new(in.name("a oneof"))})
			for choices := in.inside(in.group("a oneof")); !choices.done(); {
				f := p.field(choices, scope)
				f.OneofIndex = index
				m.Field = append(m.Field, f)
			}
		case in.accept("map"):
			p.mapField(in, m, scope)
		case in.accept("repeated"):
			f := p.field(in, scope)
			f.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
			m.Field = append(m.Field, f)
		case in.accept("optional"):
			f := p.field(in, scope)
			if p.file.GetSyntax() == "proto3" { // proto2 has it for every single field
				f.Proto3Optional = new(true)
			}
			m.Field = append(m.Field, f)
		default:
			m.Field = append(m.Field, p.field(in, scope))
		}
	}
	addSyntheticOneofs(m)
	return m
}

// addSyntheticOneofs gives each proto3 field with the word optional a oneof of
// its own, as protoc does: after those of the source and in the order of the
// fields. The name is that of the field with an underscore before it, and with
// an X before that for as long as a field or a oneof has the name.
func addSyntheticOneofs(m *descriptorpb.DescriptorProto) {
	taken := map[string]bool{}
	for _, f := range m.GetField() {
		taken[f.GetName()] = true
	}
	index := int32(0)
	for _, o := range m.GetOneofDecl() {
		taken[o.GetName()] = true
		index++
	}
	for _, f := range m.GetField() {
		if !f.GetProto3Optional() {
			continue
		}
		name := f.GetName()
		if !strings.HasPrefix(name, "_") {
			name = "_" + name
		}
		for taken[name] {
			name = "X" + name
		}
		taken[name] = true
		f.OneofIndex = new(index)
		index++
		m.OneofDecl = append(m.OneofDecl, &descriptorpb.OneofDescriptorProto{Name: &name})
	}
}

func (p *protoReader) field(r *sdkReader, scope string) *descriptorpb.FieldDescriptorProto {
	f := p.typed(r, scope)
	p.named(f, r.name(protoField))
	f.Number = p.number(r, protoField)
	return f
}

func (p *protoReader) named(f *descriptorpb.FieldDescriptorProto, name string) {
	f.Name, f.JsonName = &name, new(protoCamel(name, false))
}

// protoCamel writes a name as protoc does for JSON, or for the message behind
// a map when upper is set.
func protoCamel(name string, upper bool) string {
	var b strings.Builder
	for _, c := range name {
		if c == '_' {
			upper = true
			continue
		}
		if upper && 'a' <= c && c <= 'z' {
			c += 'A' - 'a'
		}
		upper = false
		b.WriteRune(c)
	}
	return b.String()
}

// mapField reads a map, which is a list of messages with a key and a value.
func (p *protoReader) mapField(r *sdkReader, m *descriptorpb.DescriptorProto, scope string) {
	types := r.split(r.group("a map"), ",")
	if len(types) != 2 {
		r.fail("a map")
	}
	entry := &descriptorpb.DescriptorProto{Options: &descriptorpb.MessageOptions{MapEntry: new(true)}}
	for i, name := range []string{"key", "value"} {
		f := p.typed(types[i], scope)
		types[i].end("a map")
		p.named(f, name)
		f.Number = new(int32(i + 1)) // #nosec G115 -- 1 or 2
		entry.Field = append(entry.Field, f)
	}
	name := r.name("a map")
	entry.Name = new(protoCamel(name, true) + "Entry")
	f := &descriptorpb.FieldDescriptorProto{
		Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
		Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
		TypeName: new("." + scope + "." + entry.GetName()),
	}
	p.named(f, name)
	f.Number = p.number(r, protoField)
	m.NestedType = append(m.NestedType, entry)
	m.Field = append(m.Field, f)
}

// typed returns a field with the type at the start of r.
func (p *protoReader) typed(r *sdkReader, scope string) *descriptorpb.FieldDescriptorProto {
	f := &descriptorpb.FieldDescriptorProto{Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()}
	scalar, ok := descriptorpb.FieldDescriptorProto_Type_value["TYPE_"+strings.ToUpper(r.peek())]
	if ok && r.peek() == strings.ToLower(r.peek()) && r.peek() != "group" && r.peek() != "message" && r.peek() != "enum" {
		r.next()
		f.Type = descriptorpb.FieldDescriptorProto_Type(scalar).Enum()
		return f
	}
	p.lookup(r, scope, func(name string, kind descriptorpb.FieldDescriptorProto_Type) {
		f.TypeName, f.Type = &name, &kind
	})
	return f
}

// lookup reads the name of a message or enum and gives set its full name: the
// one declared in scope, or else in what is around it.
func (p *protoReader) lookup(r *sdkReader, scope string, set func(string, descriptorpb.FieldDescriptorProto_Type)) {
	at := *r
	name := r.name("a type")
	for r.accept(".") {
		name += "." + r.name("a type")
	}
	p.names = append(p.names, func() {
		for around := protoreflect.FullName(scope); ; around = around.Parent() {
			full := strings.TrimPrefix(string(around)+"."+name, ".")
			if kind, ok := p.kinds[full]; ok {
				set("."+full, kind)
				return
			}
			if around == "" {
				at.fail("a type")
			}
		}
	})
}

func (p *protoReader) enum(r *sdkReader, scope string) *descriptorpb.EnumDescriptorProto {
	e := &descriptorpb.EnumDescriptorProto{Name: new(r.name("an enum"))}
	p.kinds[scope+"."+e.GetName()] = descriptorpb.FieldDescriptorProto_TYPE_ENUM
	for in := r.inside(r.group("an enum")); !in.done(); {
		value := &descriptorpb.EnumValueDescriptorProto{Name: new(in.name("an enum value"))}
		value.Number = p.number(in, "an enum value")
		e.Value = append(e.Value, value)
	}
	return e
}

func (p *protoReader) service(r *sdkReader) *descriptorpb.ServiceDescriptorProto {
	const what = "an RPC"
	s := &descriptorpb.ServiceDescriptorProto{Name: new(r.name("a service"))}
	for in := r.inside(r.group("a service")); !in.done(); {
		in.expect("rpc", what)
		m := &descriptorpb.MethodDescriptorProto{Name: new(in.name(what))}
		side := func(stream **bool, message **string) {
			t := in.inside(in.group(what))
			if t.accept("stream") {
				*stream = new(true)
			}
			p.lookup(t, p.file.GetPackage(), func(name string, _ descriptorpb.FieldDescriptorProto_Type) { *message = &name })
			t.end(what)
		}
		side(&m.ClientStreaming, &m.InputType)
		in.expect("returns", what)
		side(&m.ServerStreaming, &m.OutputType)
		in.expect(";", what)
		s.Method = append(s.Method, m)
	}
	return s
}

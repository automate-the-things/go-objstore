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
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
)

// ProtoFile is the protobuf baseline's path from the repository root. It
// holds a FileDescriptorSet.
const ProtoFile = "api/surface/objstore.protoset"

var errNoSignature = errors.New("the generated server has no signature with the messages of the RPC")

// ProtoSet returns the contract that the generated code in api/proto was
// built from, each file after the files it imports.
func ProtoSet() (*descriptorpb.FileDescriptorSet, error) {
	set := &descriptorpb.FileDescriptorSet{}
	if err := addProtoFile(set, map[string]bool{}, objstorepb.File_objstore_proto); err != nil {
		return nil, err
	}
	return set, nil
}

func addProtoFile(set *descriptorpb.FileDescriptorSet, seen map[string]bool, f protoreflect.FileDescriptor) error {
	if seen[f.Path()] {
		return nil
	}
	seen[f.Path()] = true
	if f.IsPlaceholder() {
		return fmt.Errorf("%w of %s", errNoDescriptor, f.Path())
	}
	for i := range f.Imports().Len() {
		if err := addProtoFile(set, seen, f.Imports().Get(i).FileDescriptor); err != nil {
			return err
		}
	}
	set.File = append(set.File, protodesc.ToFileDescriptorProto(f))
	return nil
}

// marshalProto gives the same bytes for the same set.
func marshalProto(set *descriptorpb.FileDescriptorSet) ([]byte, error) {
	return proto.MarshalOptions{Deterministic: true}.Marshal(set)
}

// registrar keeps the services that generated code registers. A grpc.Server
// tells their names and streams, but not their message types.
type registrar []*grpc.ServiceDesc

// RegisterService implements grpc.ServiceRegistrar.
func (r *registrar) RegisterService(service *grpc.ServiceDesc, _ any) { *r = append(*r, service) }

// ProtoGuard compares the contract in the generated code with ProtoFile. The
// generated server must have every RPC of it, with the same messages.
func ProtoGuard() (Guard, error) {
	var server registrar
	objstorepb.RegisterObjectStoreServer(&server, objstorepb.UnimplementedObjectStoreServer{})
	if err := checkRegistered(server, objstorepb.File_objstore_proto.Services()); err != nil {
		return Guard{}, err
	}
	set, err := ProtoSet()
	if err != nil {
		return Guard{}, err
	}
	return protoGuard(set)
}

func protoGuard(current *descriptorpb.FileDescriptorSet) (Guard, error) {
	data, err := marshalProto(current)
	if err != nil {
		return Guard{}, err
	}
	return Guard{
		What: "gRPC contract", File: ProtoFile, Current: data,
		Compare: func(committed []byte) (Difference, error) {
			old := &descriptorpb.FileDescriptorSet{}
			if err := proto.Unmarshal(committed, old); err != nil {
				return nil, err
			}
			return CompareProto(old, current)
		},
	}, nil
}

// RecordProto records the contract in the generated code in ProtoFile, and the
// checksum of its source in ProtoSumFile. A refused contract changes neither.
func RecordProto(ctx context.Context, root string) error {
	guard, err := ProtoGuard()
	if err != nil {
		return err
	}
	return recordProto(guard, root, func(root string) error { return RecordProtoSource(ctx, root) })
}

func recordProto(guard Guard, root string, source func(root string) error) error {
	guard.before = source
	return guard.Run(root, true)
}

// checkRegistered compares the services of a .proto file with the ones that a
// server registered. The two come from two generated files, objstore.pb.go and
// objstore_grpc.pb.go, and an RPC in the first alone is one that clients can
// see and the server answers with Unimplemented. One with other messages is
// one that the server cannot answer as the contract says.
func checkRegistered(registered []*grpc.ServiceDesc, services protoreflect.ServiceDescriptors) error {
	var want, got []string
	for i := range services.Len() {
		service := services.Get(i)
		for j := range service.Methods().Len() {
			m := service.Methods().Get(j)
			want = append(want, rpcText(service.FullName(), m.Name(),
				rpcMessage(m.IsStreamingClient(), m.Input()), rpcMessage(m.IsStreamingServer(), m.Output())))
		}
	}
	for _, service := range registered {
		rpcs, err := registeredRPCs(service)
		if err != nil {
			return err
		}
		got = append(got, rpcs...)
	}
	missing := slices.DeleteFunc(slices.Clone(want), func(rpc string) bool { return slices.Contains(got, rpc) })
	extra := slices.DeleteFunc(slices.Clone(got), func(rpc string) bool { return slices.Contains(want, rpc) })
	if len(missing)+len(extra) == 0 {
		return nil
	}
	slices.Sort(missing)
	slices.Sort(extra)
	return fmt.Errorf("%w: only in the contract: %q, only on the server: %q; run %s",
		errNotRegistered, missing, extra, generateProto)
}

// registeredRPCs lists the RPCs of a service in objstore_grpc.pb.go. The
// messages come from the signatures of the interface that a server implements:
//
//	Put(context.Context, *PutRequest) (*PutResponse, error)
//	Get(*GetRequest, grpc.ServerStreamingServer[GetResponse]) error
//	PutStream(grpc.ClientStreamingServer[PutStreamRequest, PutResponse]) error
func registeredRPCs(service *grpc.ServiceDesc) ([]string, error) {
	handler := reflect.TypeOf(service.HandlerType).Elem()
	var rpcs []string
	add := func(name string, clientStream, serverStream bool) error {
		method, ok := handler.MethodByName(name)
		if !ok {
			return fmt.Errorf("%s.%s: %w", service.ServiceName, name, errNoSignature)
		}
		request, response := method.Type.In(method.Type.NumIn()-1), method.Type.Out(0)
		if clientStream || serverStream {
			stream := request
			request = method.Type.In(0)
			if clientStream {
				request = streamMessage(stream, "Recv")
			}
			response = streamMessage(stream, "Send", "SendAndClose")
		}
		in, out := messageOf(request), messageOf(response)
		if in == nil || out == nil {
			return fmt.Errorf("%s.%s: %w", service.ServiceName, name, errNoSignature)
		}
		rpcs = append(rpcs, rpcText(protoreflect.FullName(service.ServiceName), protoreflect.Name(name),
			rpcMessage(clientStream, in), rpcMessage(serverStream, out)))
		return nil
	}
	for _, m := range service.Methods {
		if err := add(m.MethodName, false, false); err != nil {
			return nil, err
		}
	}
	for _, m := range service.Streams {
		if err := add(m.StreamName, m.ClientStreams, m.ServerStreams); err != nil {
			return nil, err
		}
	}
	return rpcs, nil
}

// streamMessage returns the message type of the first of the methods that the
// stream has: the result of a method that receives, or the argument of one
// that sends.
func streamMessage(stream reflect.Type, methods ...string) reflect.Type {
	if stream.Kind() != reflect.Interface {
		return nil
	}
	for _, name := range methods {
		method, ok := stream.MethodByName(name)
		switch {
		case !ok:
		case method.Type.NumIn() > 0:
			return method.Type.In(0)
		default:
			return method.Type.Out(0)
		}
	}
	return nil
}

// messageOf returns the descriptor of a generated message type, or nil for any
// other type.
func messageOf(t reflect.Type) protoreflect.MessageDescriptor {
	if t == nil || t.Kind() != reflect.Pointer {
		return nil
	}
	message, ok := reflect.Zero(t).Interface().(proto.Message)
	if !ok {
		return nil
	}
	return message.ProtoReflect().Descriptor()
}

func rpcText(service protoreflect.FullName, method protoreflect.Name, request, response string) string {
	return fmt.Sprintf("%s.%s(%s) returns (%s)", service, method, request, response)
}

// ProtoDiff is the difference between two sets of .proto files. Each line
// names one element by its full protobuf name. An element that is gone or
// new has one line, and what is inside it has none.
type ProtoDiff struct {
	// Breaking holds the differences that can break a client or a server
	// built from the old set.
	Breaking []string
	// Added holds every other difference.
	Added []string
}

// Incompatible reports whether the difference can break a user of the
// contract.
func (d ProtoDiff) Incompatible() bool { return len(d.Breaking) > 0 }

// Empty reports whether the two sets have the same contract.
func (d ProtoDiff) Empty() bool { return len(d.Breaking)+len(d.Added) == 0 }

// String lists the lines of the difference, one per line.
func (d ProtoDiff) String() string {
	var b strings.Builder
	for _, line := range d.Breaking {
		b.WriteString("- incompatible:        " + line + "\n")
	}
	for _, line := range d.Added {
		b.WriteString("+ added (compatible):  " + line + "\n")
	}
	return b.String()
}

func (d *ProtoDiff) breaking(format string, args ...any) {
	d.Breaking = append(d.Breaking, fmt.Sprintf(format, args...))
}

func (d *ProtoDiff) added(format string, args ...any) {
	d.Added = append(d.Added, fmt.Sprintf(format, args...))
}

// changed records an incompatible change when the two values differ.
func (d *ProtoDiff) changed(element, what, old, current string) {
	if old != current {
		d.breaking("%s: %s changed from %s to %s", element, what, old, current)
	}
}

// nameOptions are the file options that set a name or an import path in the
// code that protoc generates. A new value breaks the code that uses the old
// one, and the messages on the wire stay the same.
var nameOptions = []protoreflect.Name{
	"go_package",
	"java_package", "java_outer_classname", "java_multiple_files",
	"csharp_namespace",
	"objc_class_prefix",
	"php_class_prefix", "php_namespace", "php_metadata_namespace",
	"ruby_package",
	"swift_prefix",
}

// filePair is a file of the old set and a file of the current set that has the
// same path or one of the same elements.
type filePair struct{ old, current protoreflect.FileDescriptor }

// addPairs adds the files of the elements that both sets have.
func addPairs[D protoreflect.Descriptor](pairs map[filePair]bool, old, current byName[D]) {
	for name, was := range old {
		if now, ok := current[name]; ok {
			pairs[filePair{was.ParentFile(), now.ParentFile()}] = true
		}
	}
}

func (d *ProtoDiff) compareNameOptions(files filePair) {
	label := "file " + files.old.Path()
	if files.current.Path() != files.old.Path() {
		label += ", now " + files.current.Path()
	}
	old, current := files.old.Options().ProtoReflect(), files.current.Options().ProtoReflect()
	for _, name := range nameOptions {
		d.changed(label, string(name), nameOption(old, name), nameOption(current, name))
	}
}

// nameOption returns the text of a file option. An empty string is a value of
// its own: without the option, protoc makes the name from the package.
func nameOption(options protoreflect.Message, name protoreflect.Name) string {
	option := options.Descriptor().Fields().ByName(name)
	switch {
	case option.Kind() != protoreflect.StringKind:
		return options.Get(option).String()
	case !options.Has(option):
		return "none"
	default:
		return strconv.Quote(options.Get(option).String())
	}
}

// fileImport is a path that both sets have, with the paths of the files whose
// elements an import of it gives in each set.
type fileImport struct {
	path         string
	old, current map[string]bool
}

// importedFiles returns the path of f and those of its public imports, which
// pass their elements on to a client that imports f.
func importedFiles(f protoreflect.FileDescriptor) map[string]bool {
	paths := map[string]bool{f.Path(): true}
	for i := range f.Imports().Len() {
		if next := f.Imports().Get(i); next.IsPublic {
			maps.Copy(paths, importedFiles(next.FileDescriptor))
		}
	}
	return paths
}

// compareImports reports each element that both sets have and that a client no
// longer gets with an import it already has.
func compareImports[D protoreflect.Descriptor](d *ProtoDiff, kind string, old, current byName[D], imports []fileImport) {
	for name, was := range old {
		now, ok := current[name]
		if !ok {
			continue
		}
		from, to := was.ParentFile().Path(), now.ParentFile().Path()
		for _, i := range imports {
			if i.old[from] && !i.current[to] {
				d.breaking("%s %s: now in %s, which an import of %s does not include", kind, name, to, i.path)
			}
		}
	}
}

// CompareProto compares two sets of .proto files, each with all its imports. The
// path of a file is part of the contract, because clients import it, and so is
// what a client gets with that import.
// Of the options it compares nameOptions, and it compares no extensions.
func CompareProto(old, current *descriptorpb.FileDescriptorSet) (ProtoDiff, error) {
	oldFiles, err := protodesc.NewFiles(old)
	if err != nil {
		return ProtoDiff{}, fmt.Errorf("the old set: %w", err)
	}
	currentFiles, err := protodesc.NewFiles(current)
	if err != nil {
		return ProtoDiff{}, fmt.Errorf("the current set: %w", err)
	}

	var d ProtoDiff
	// A new package renames everything in the file. That is one difference,
	// so the file's content is left out.
	renamed := map[string]bool{}
	pairs := map[filePair]bool{}
	var imports []fileImport
	oldFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		now, err := currentFiles.FindFileByPath(f.Path())
		if err != nil {
			// A client's import statement has the path.
			d.breaking("file %s removed", f.Path())
			return true
		}
		pairs[filePair{f, now}] = true
		imports = append(imports, fileImport{f.Path(), importedFiles(f), importedFiles(now)})
		if now.Package() != f.Package() {
			renamed[f.Path()] = true
			d.changed("file "+f.Path(), "package", string(f.Package()), string(now.Package()))
		}
		return true
	})
	currentFiles.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		if _, err := oldFiles.FindFileByPath(f.Path()); err != nil {
			d.added("file %s", f.Path())
		}
		return true
	})
	was, now := topLevel(oldFiles, renamed), topLevel(currentFiles, renamed)
	addPairs(pairs, was.messages, now.messages)
	addPairs(pairs, was.enums, now.enums)
	addPairs(pairs, was.services, now.services)
	for files := range pairs {
		d.compareNameOptions(files)
	}
	compareImports(&d, "message", was.messages, now.messages, imports)
	compareImports(&d, "enum", was.enums, now.enums, imports)
	compareImports(&d, "service", was.services, now.services, imports)
	compareNamed(&d, "message", was.messages, now.messages, d.compareMessage)
	compareNamed(&d, "enum", was.enums, now.enums, d.compareEnum)
	compareNamed(&d, "service", was.services, now.services, d.compareService)
	slices.Sort(d.Breaking)
	slices.Sort(d.Added)
	return d, nil
}

type byName[D protoreflect.Descriptor] map[protoreflect.FullName]D

// protoElements holds the top-level elements of a set. compareImports compares
// the files they are in.
type protoElements struct {
	messages byName[protoreflect.MessageDescriptor]
	enums    byName[protoreflect.EnumDescriptor]
	services byName[protoreflect.ServiceDescriptor]
}

func topLevel(files *protoregistry.Files, skip map[string]bool) protoElements {
	e := protoElements{
		messages: byName[protoreflect.MessageDescriptor]{},
		enums:    byName[protoreflect.EnumDescriptor]{},
		services: byName[protoreflect.ServiceDescriptor]{},
	}
	files.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		if !skip[f.Path()] {
			maps.Copy(e.messages, named(f.Messages()))
			maps.Copy(e.enums, named(f.Enums()))
			maps.Copy(e.services, named(f.Services()))
		}
		return true
	})
	return e
}

func named[D protoreflect.Descriptor](list interface {
	Len() int
	Get(i int) D
},
) byName[D] {
	m := make(byName[D], list.Len())
	for i := range list.Len() {
		m[list.Get(i).FullName()] = list.Get(i)
	}
	return m
}

// compareNamed compares elements that only their name identifies.
func compareNamed[D protoreflect.Descriptor](d *ProtoDiff, kind string, old, current byName[D], compare func(old, current D)) {
	for name, was := range old {
		if now, ok := current[name]; ok {
			compare(was, now)
		} else {
			d.breaking("%s %s removed", kind, name)
		}
	}
	for name := range current {
		if _, ok := old[name]; !ok {
			d.added("%s %s", kind, name)
		}
	}
}

// numbered describes the members of a message or an enum, which both a name
// and a number identify.
type numbered[D protoreflect.Descriptor] struct {
	old, current byName[D]
	label        func(D) string
	number       func(D) int64
	// reserved reports whether the old message or enum reserves the number.
	reserved func(number int64) bool
	names    protoreflect.Names
	// compare compares the rest of a member that both sets have.
	compare func(old, current D)
}

func compareNumbered[D protoreflect.Descriptor](d *ProtoDiff, m numbered[D]) {
	newNames := slices.DeleteFunc(slices.Sorted(maps.Keys(m.current)), func(name protoreflect.FullName) bool {
		_, ok := m.old[name]
		return ok
	})
	renamed := map[protoreflect.FullName]bool{}
	for name, was := range m.old {
		if now, ok := m.current[name]; ok {
			if m.number(was) != m.number(now) {
				d.breaking("%s renumbered from %d to %d", m.label(was), m.number(was), m.number(now))
			}
			m.compare(was, now)
			continue
		}
		i := slices.IndexFunc(newNames, func(n protoreflect.FullName) bool {
			return m.number(m.current[n]) == m.number(was)
		})
		if i < 0 {
			d.breaking("%s removed", m.label(was))
			continue
		}
		now := m.current[newNames[i]]
		renamed[newNames[i]] = true
		d.breaking("%s renamed to %s", m.label(was), now.Name())
		m.compare(was, now)
	}
	for _, name := range newNames {
		now := m.current[name]
		switch {
		case renamed[name]:
		case m.reserved(m.number(now)):
			d.breaking("%s added with the reserved number %d", m.label(now), m.number(now))
		case m.names.Has(now.Name()):
			d.breaking("%s added with a reserved name", m.label(now))
		default:
			d.added("%s = %d", m.label(now), m.number(now))
		}
	}
}

func (d *ProtoDiff) compareMessage(old, current protoreflect.MessageDescriptor) {
	compareNamed(d, "message", named(old.Messages()), named(current.Messages()), d.compareMessage)
	compareNamed(d, "enum", named(old.Enums()), named(current.Enums()), d.compareEnum)
	reserved := messageReserved(old)
	compareNumbered(d, numbered[protoreflect.FieldDescriptor]{
		old:      named(old.Fields()),
		current:  named(current.Fields()),
		label:    fieldLabel,
		number:   func(f protoreflect.FieldDescriptor) int64 { return int64(f.Number()) },
		reserved: func(n int64) bool { return covers(reserved, numberRange{n, n + 1}) },
		names:    old.ReservedNames(),
		compare:  d.compareField,
	})
	d.compareReserved("message "+string(old.FullName()), reserved, messageReserved(current),
		old.ReservedNames(), current.ReservedNames())
}

func (d *ProtoDiff) compareField(old, current protoreflect.FieldDescriptor) {
	label := fieldLabel(old)
	d.changed(label, "type", fieldType(old), fieldType(current))
	d.changed(label, "cardinality", cardinality(old), cardinality(current))
	d.changed(label, "oneof", oneofName(old), oneofName(current))
	// A renamed field has a line already, and its JSON name follows the name.
	if old.Name() == current.Name() {
		d.changed(label, "JSON name", old.JSONName(), current.JSONName())
	}
}

func (d *ProtoDiff) compareEnum(old, current protoreflect.EnumDescriptor) {
	reserved := enumReserved(old)
	compareNumbered(d, numbered[protoreflect.EnumValueDescriptor]{
		old:     named(old.Values()),
		current: named(current.Values()),
		// The full name of a value does not have the name of its enum.
		label: func(v protoreflect.EnumValueDescriptor) string {
			return fmt.Sprintf("enum value %s of %s", v.FullName(), v.Parent().FullName())
		},
		number:   func(v protoreflect.EnumValueDescriptor) int64 { return int64(v.Number()) },
		reserved: func(n int64) bool { return covers(reserved, numberRange{n, n + 1}) },
		names:    old.ReservedNames(),
		compare:  func(_, _ protoreflect.EnumValueDescriptor) {},
	})
	d.compareReserved("enum "+string(old.FullName()), reserved, enumReserved(current),
		old.ReservedNames(), current.ReservedNames())
}

func (d *ProtoDiff) compareService(old, current protoreflect.ServiceDescriptor) {
	compareNamed(d, "RPC", named(old.Methods()), named(current.Methods()),
		func(old, current protoreflect.MethodDescriptor) {
			label := "RPC " + string(old.FullName())
			d.changed(label, "request",
				rpcMessage(old.IsStreamingClient(), old.Input()), rpcMessage(current.IsStreamingClient(), current.Input()))
			d.changed(label, "response",
				rpcMessage(old.IsStreamingServer(), old.Output()), rpcMessage(current.IsStreamingServer(), current.Output()))
		})
}

// compareReserved compares what a message or an enum reserves. A reservation
// that is gone is incompatible: without it, a later change could reuse the
// number and this guard would not see it.
func (d *ProtoDiff) compareReserved(label string, old, current []numberRange, oldNames, currentNames protoreflect.Names) {
	for _, r := range old {
		if !covers(current, r) {
			d.breaking("%s: no longer reserves %s", label, r)
		}
	}
	for _, r := range current {
		if !covers(old, r) {
			d.added("%s: reserves %s", label, r)
		}
	}
	for i := range oldNames.Len() {
		if name := oldNames.Get(i); !currentNames.Has(name) {
			d.breaking("%s: no longer reserves the name %s", label, name)
		}
	}
	for i := range currentNames.Len() {
		if name := currentNames.Get(i); !oldNames.Has(name) {
			d.added("%s: reserves the name %s", label, name)
		}
	}
}

// numberRange is a range of numbers, without its end.
type numberRange struct{ start, end int64 }

func (r numberRange) String() string {
	if r.end-r.start == 1 {
		return fmt.Sprint(r.start)
	}
	return fmt.Sprintf("%d to %d", r.start, r.end-1)
}

// covers reports whether the ranges together hold every number of r.
func covers(ranges []numberRange, r numberRange) bool {
	for at := r.start; at < r.end; {
		i := slices.IndexFunc(ranges, func(c numberRange) bool { return c.start <= at && at < c.end })
		if i < 0 {
			return false
		}
		at = ranges[i].end
	}
	return true
}

func messageReserved(m protoreflect.MessageDescriptor) []numberRange {
	ranges := make([]numberRange, m.ReservedRanges().Len())
	for i := range ranges {
		r := m.ReservedRanges().Get(i)
		ranges[i] = numberRange{int64(r[0]), int64(r[1])}
	}
	return ranges
}

// enumReserved adds one to each end, because an enum's ranges include it.
func enumReserved(e protoreflect.EnumDescriptor) []numberRange {
	ranges := make([]numberRange, e.ReservedRanges().Len())
	for i := range ranges {
		r := e.ReservedRanges().Get(i)
		ranges[i] = numberRange{int64(r[0]), int64(r[1]) + 1}
	}
	return ranges
}

func fieldLabel(f protoreflect.FieldDescriptor) string { return "field " + string(f.FullName()) }

func fieldType(f protoreflect.FieldDescriptor) string {
	switch {
	case f.Message() != nil:
		return f.Kind().String() + " " + string(f.Message().FullName())
	case f.Enum() != nil:
		return f.Kind().String() + " " + string(f.Enum().FullName())
	default:
		return f.Kind().String()
	}
}

// cardinality tells a map from a repeated entry message with the same fields:
// the two have the same bytes on the wire, but not the same generated code.
func cardinality(f protoreflect.FieldDescriptor) string {
	switch {
	case f.IsMap():
		return "map"
	case f.Cardinality() == protoreflect.Optional && !f.HasOptionalKeyword():
		return "singular"
	default:
		return f.Cardinality().String()
	}
}

func oneofName(f protoreflect.FieldDescriptor) string {
	if o := f.ContainingOneof(); o != nil && !o.IsSynthetic() {
		return string(o.Name())
	}
	return "none"
}

func rpcMessage(stream bool, m protoreflect.MessageDescriptor) string {
	if stream {
		return "stream " + string(m.FullName())
	}
	return string(m.FullName())
}

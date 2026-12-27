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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// protoTree copies the .proto file and its baselines to a new tree.
func protoTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, file := range []string{ProtoSourceFile, ProtoSumFile, ProtoFile} {
		writeFile(t, filepath.Join(root, file), readFile(t, filepath.Join("../..", file)))
	}
	return root
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// editProto adds a message to the .proto file and generates nothing.
func editProto(t *testing.T, root string) {
	t.Helper()
	name := filepath.Join(root, ProtoSourceFile)
	writeFile(t, name, readFile(t, name)+"\nmessage NotGenerated {}\n")
}

func TestCheckProtoSource(t *testing.T) {
	root := protoTree(t)
	if err := CheckProtoSource(root); err != nil {
		t.Fatal(err)
	}
	editProto(t, root)
	err := CheckProtoSource(root)
	if !errors.Is(err, errProtoSource) {
		t.Fatalf("got %v, want %v", err, errProtoSource)
	}
	wantErr(t, err, generateProto)

	if err := os.Remove(filepath.Join(root, ProtoSumFile)); err != nil {
		t.Fatal(err)
	}
	wantErr(t, CheckProtoSource(root), ProtoSumFile)
	wantErr(t, CheckProtoSource(t.TempDir()), ProtoSourceFile)
}

func TestRecordProtoSource(t *testing.T) {
	set, err := ProtoSet()
	if err != nil {
		t.Fatal(err)
	}
	generated := set.GetFile()[len(set.GetFile())-1]
	larger, ok := proto.Clone(generated).(*descriptorpb.FileDescriptorProto)
	if !ok {
		t.Fatal("the clone has another type")
	}
	larger.MessageType = append(larger.MessageType, &descriptorpb.DescriptorProto{Name: new("NotGenerated")})
	oldContract, err := marshalProto(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{larger}})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		change func(t *testing.T, root string)
		// source is what protoc gives. With nil it must not run.
		source   *descriptorpb.FileDescriptorProto
		want     error
		recorded bool
	}{
		{"no change", func(*testing.T, string) {}, nil, nil, true},
		{"source changed, not generated", editProto, larger, errNotGenerated, false},
		{"source changed, same contract", editProto, generated, nil, true},
		{"no checksum yet", func(t *testing.T, root string) {
			t.Helper()
			if err := os.Remove(filepath.Join(root, ProtoSumFile)); err != nil {
				t.Fatal(err)
			}
		}, generated, nil, true},
		{"generated code changed, source did not", func(t *testing.T, root string) {
			t.Helper()
			writeFile(t, filepath.Join(root, ProtoFile), string(oldContract))
		}, larger, errNotGenerated, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := protoTree(t)
			tc.change(t, root)
			err := recordProtoSource(root, func() (*descriptorpb.FileDescriptorProto, error) {
				if tc.source == nil {
					t.Error("protoc runs without a change")
				}
				return tc.source, nil
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if err := CheckProtoSource(root); (err == nil) != tc.recorded {
				t.Errorf("after the update: %v, want the checksum recorded: %v", err, tc.recorded)
			}
		})
	}
}

// TestCompileProto compares the real .proto file with the generated code.
func TestCompileProto(t *testing.T) {
	if _, err := exec.LookPath("protoc"); err != nil {
		t.Skip("protoc is not installed")
	}
	set, err := ProtoSet()
	if err != nil {
		t.Fatal(err)
	}
	got, err := compileProto(t.Context(), "../..")
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(got, set.GetFile()[len(set.GetFile())-1]) {
		t.Errorf("%s and the generated code differ: run %s", ProtoSourceFile, generateProto)
	}

	root := protoTree(t)
	editProto(t, root)
	if err := RecordProtoSource(t.Context(), root); !errors.Is(err, errNotGenerated) {
		t.Errorf("got %v, want %v", err, errNotGenerated)
	}
	writeFile(t, filepath.Join(root, ProtoSourceFile), strings.Repeat("}", 3))
	if _, err := compileProto(t.Context(), root); err == nil {
		t.Error("a source with a syntax error: no error")
	}
}

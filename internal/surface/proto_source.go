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
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

const (
	// ProtoSourceFile is the contract's source, from the repository root.
	ProtoSourceFile = "api/proto/objstore.proto"
	// ProtoSumFile holds the checksum of ProtoSourceFile, in the format of
	// sha256sum, as it was when protoc last confirmed the generated code.
	ProtoSumFile = "api/surface/objstore.proto.sha256"

	generateProto = "scripts/generate-proto.sh"
)

// CheckProtoSource reports a .proto file that changed since its checksum was
// recorded, and one that does not have the contract of the generated code.
// ProtoGuard reads only the generated code, so it sees neither. The check needs
// no protoc: a checksum committed without new generated code does not pass.
func CheckProtoSource(root string) error {
	if err := checkProtoSum(root); err != nil {
		return err
	}
	generated, err := ProtoSet()
	if err != nil {
		return err
	}
	source, err := readProto(root)
	if err != nil {
		return err
	}
	return checkGenerated(source, generated)
}

// checkGenerated compares the contract of the .proto file with the generated
// code. The set has each file after the files it imports.
func checkGenerated(source *descriptorpb.FileDescriptorProto, generated *descriptorpb.FileDescriptorSet) error {
	if !proto.Equal(source, generated.GetFile()[len(generated.GetFile())-1]) {
		return fmt.Errorf("%s: %w: run `%s`", ProtoSourceFile, errNotGenerated, generateProto)
	}
	return nil
}

func checkProtoSum(root string) error {
	sum, err := protoSum(root)
	if err != nil {
		return err
	}
	recorded, err := os.ReadFile(filepath.Join(root, ProtoSumFile)) // #nosec G304 -- a fixed path
	if err != nil {
		return err
	}
	if string(recorded) != sum {
		return fmt.Errorf("%s %w: run `%s` and `make surface-update`", ProtoSourceFile, errProtoSource, generateProto)
	}
	return nil
}

// RecordProtoSource writes the checksum of the .proto file, once protoc
// confirms that the generated code has the same contract. Without a change in
// the source and in the generated code it needs no protoc. Call it before the
// update of ProtoFile, which tells whether the generated code changed.
func RecordProtoSource(ctx context.Context, root string) error {
	return recordProtoSource(root, func() (*descriptorpb.FileDescriptorProto, error) { return compileProto(ctx, root) })
}

func recordProtoSource(root string, compile func() (*descriptorpb.FileDescriptorProto, error)) error {
	generated, err := ProtoSet()
	if err != nil {
		return err
	}
	same, err := isRecorded(root, generated)
	if err != nil || same {
		return err
	}
	source, err := compile()
	if err != nil {
		return fmt.Errorf("%s: %w", ProtoSourceFile, err)
	}
	if err := checkGenerated(source, generated); err != nil {
		return err
	}
	sum, err := protoSum(root)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, ProtoSumFile), []byte(sum), 0o600)
}

// isRecorded reports whether the source and the generated code are both as
// they were at the last update.
func isRecorded(root string, generated *descriptorpb.FileDescriptorSet) (bool, error) {
	err := checkProtoSum(root)
	if errors.Is(err, errProtoSource) || errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(filepath.Join(root, ProtoFile)) // #nosec G304 -- a fixed path
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	committed := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(data, committed); err != nil {
		return false, fmt.Errorf("%s: %w", ProtoFile, err)
	}
	return proto.Equal(committed, generated), nil
}

func protoSum(root string) (string, error) {
	source, err := os.ReadFile(filepath.Join(root, ProtoSourceFile)) // #nosec G304 -- a fixed path
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x  %s\n", sha256.Sum256(source), ProtoSourceFile), nil
}

// compileProto returns the descriptor of the .proto file, in the form that
// ProtoSet gives.
func compileProto(ctx context.Context, root string) (*descriptorpb.FileDescriptorProto, error) {
	dir, err := os.MkdirTemp("", "objstore-proto-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	out := filepath.Join(dir, "set")
	// #nosec G204 -- a fixed command and paths from the caller's code
	cmd := exec.CommandContext(ctx, "protoc", "--proto_path="+filepath.Join(root, path.Dir(ProtoSourceFile)),
		"--descriptor_set_out="+out, path.Base(ProtoSourceFile))
	if text, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("protoc: %w: %s", err, text)
	}
	data, err := os.ReadFile(out) // #nosec G304 -- a file in the new directory
	if err != nil {
		return nil, err
	}
	set := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(data, set); err != nil {
		return nil, err
	}
	if len(set.GetFile()) != 1 {
		return nil, fmt.Errorf("%w: protoc gave %d files", errNoDescriptor, len(set.GetFile()))
	}
	f, err := protodesc.NewFile(set.GetFile()[0], protoregistry.GlobalFiles)
	if err != nil {
		return nil, err
	}
	return protodesc.ToFileDescriptorProto(f), nil
}

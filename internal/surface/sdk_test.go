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
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// TestSDKs compares the public API of every SDK that is not written in Go
// with its baseline, and proves that the list of surfaces names each one.
func TestSDKs(t *testing.T) {
	guarded := map[string]bool{}
	for _, s := range mustLoad(t).Surfaces {
		if s.Kind != kindSDK || s.Name == "sdk-go" {
			continue
		}
		name := strings.TrimPrefix(s.Name, sdkNamePrefix)
		guarded[name] = true
		t.Run(name, func(t *testing.T) {
			if s.Baseline != SDKFile(name) {
				t.Errorf("the baseline is %q, want %q", s.Baseline, SDKFile(name))
			}
			g, err := SDKGuard("../..", name)
			runGuard(t, g, err)
		})
	}
	for name := range sdkReaders {
		if !guarded[name] {
			t.Errorf("the list has no SDK %s", name)
		}
	}
	if t.Failed() {
		t.Log("to record an intended change of an SDK: go test -count=1 -run '^TestSDKs$' ./internal/surface -update")
	}
	_, err := SDKGuard("../..", "cobol")
	wantErr(t, err, "cobol")
}

// sdkWith returns the source of an SDK with one text of one file replaced.
func sdkWith(t *testing.T, name, file, old, text string) fstest.MapFS {
	t.Helper()
	source := os.DirFS(path.Join("../..", sdkDir, name))
	changed := fstest.MapFS{}
	for _, dir := range []string{"objstore", "lib", "src", "."} {
		if _, err := fs.Stat(source, dir); err != nil || dir == "." && name != "csharp" {
			continue
		}
		err := fs.WalkDir(source, dir, func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if !strings.Contains(".py .pyi .rb .rs .ts .csproj", path.Ext(name)) || path.Ext(name) == "" {
				return nil
			}
			data, err := fs.ReadFile(source, name)
			changed[name] = &fstest.MapFile{Data: data}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{typescriptManifest, typescriptShared, typescriptForRequire, typescriptForImport, rustManifest, rustBuildFile, pythonManifest, pythonSetup, rubyGemspec} {
		if data, err := fs.ReadFile(source, name); err == nil {
			changed[name] = &fstest.MapFile{Data: data}
		}
	}
	if changed[file] == nil || !strings.Contains(string(changed[file].Data), old) {
		t.Fatalf("%s does not hold %q", file, old)
	}
	changed[file].Data = []byte(strings.Replace(string(changed[file].Data), old, text, 1))
	return changed
}

// TestSDKChanges changes the real source of each SDK and compares it with the
// committed baseline, as the guard does.
func TestSDKChanges(t *testing.T) {
	for _, tc := range []struct {
		sdk, name, file, old, text string
		// incompatible holds the text of the refusal. Empty means the change is
		// an addition.
		incompatible string
	}{
		{
			"python", "renamed constructor keyword", "objstore/rest_client.py",
			"base_url: str", "url: str", "rest_client.RestClient.__init__.1 parameter base_url",
		},
		{"python", "renamed method", "objstore/mcp_client.py", "def exists(", "def has(", "mcp_client.McpClient.exists method"},
		{"python", "removed export", "objstore/__init__.py", "from objstore.unix_client import UnixClient\n", "", "UnixClient export"},
		{
			"python", "export of another class under the same name", "objstore/__init__.py",
			"    Metadata,\n    ObjectInfo,\n", "    ObjectInfo as Metadata,\n    ObjectInfo,\n", "Metadata export objstore.models.Metadata",
		},
		{
			"python", "export from another module", "objstore/__init__.py",
			"from objstore.unix_client import UnixClient\n", "from objstore.mcp_client import McpClient as UnixClient\n",
			"UnixClient export objstore.unix_client.UnixClient",
		},
		{
			"rust", "another type behind the name of an import", "src/types.rs",
			"use std::collections::HashMap;", "use std::collections::BTreeMap as HashMap;",
			"types.Metadata.custom required-field std::collections::HashMap<String, String>",
		},
		{
			"typescript", "another type behind the name of an import", "src/clients/rest-client.ts",
			"  ClientConfig,\n", "  QuicClientConfig as ClientConfig,\n", "RestClient.constructor.1 required-parameter config: package.ClientConfig",
		},
		{
			"python", "changed type of a required field", "objstore/models.py",
			"    key: str = Field(...", "    key: int = Field(...", "models.ObjectInfo.key required-field str",
		},
		{
			"python", "added constraint of a field", "objstore/models.py",
			"    key: str = Field(...", "    key: str = Field(..., min_length=10", "models.ObjectInfo.key.min_length required-constraint 10",
		},
		{
			"python", "changed type of an optional field", "objstore/models.py",
			"custom: Dict[str, str]", "custom: Dict[str, int]", "models.Metadata.custom field typing.Dict[str, str]",
		},
		{
			"python", "changed default of a field", "objstore/models.py",
			"enabled: bool = Field(True, description=\"Whether policy is active\")", "enabled: bool = Field(False, description=\"Whether policy is active\")",
			"models.ReplicationPolicy.enabled default True",
		},
		{
			"python", "changed default of a parameter", "objstore/client.py",
			"def get_policies(self, prefix: str = \"\")", "def get_policies(self, prefix: str = \"a\")",
			"client.ObjectStoreClient.get_policies.1 default \"\"",
		},
		{
			"python", "changed type of a parameter", "objstore/client.py",
			"def get(self, key: str)", "def get(self, key: bytes)", "client.ObjectStoreClient.get.1 type str",
		},
		{
			"python", "changed return type", "objstore/client.py",
			"def get(self, key: str) -> tuple[bytes, Metadata]", "def get(self, key: str) -> bytes",
			"client.ObjectStoreClient.get returns tuple[bytes, objstore.models.Metadata]",
		},
		{
			"python", "another type under the same name", "objstore/models.py", "from datetime import datetime", "from datetime import date as datetime",
			"models.Metadata.last_modified field typing.Optional[datetime.datetime]",
		},
		{"python", "added method", "objstore/rest_client.py", "    def close(self)", "    def ping(self) -> None:\n        pass\n\n    def close(self)", ""},
		{"python", "removed attribute", "objstore/exceptions.py", "        self.status_code = status_code\n", "", "exceptions.ObjectStoreError.status_code attribute"},
		{"python", "hidden attribute", "objstore/exceptions.py", "self.key = key", "self._key = key", "exceptions.ObjectNotFoundError.key attribute"},
		{"python", "removed from the export list", "objstore/__init__.py", "    \"UnixClient\",\n", "", "UnixClient listed"},
		{
			"python", "removed RPC", "objstore/proto/objstore_pb2_grpc.py",
			"self.Put = channel.unary_unary(\n                '/objstore.v1.ObjectStore/Put',\n                request_serializer=objstore__pb2.PutRequest.SerializeToString,\n                response_deserializer=objstore__pb2.PutResponse.FromString,\n                _registered_method=True)",
			"pass", "proto.objstore.v1.ObjectStore.Put rpc",
		},
		{
			"python", "removed message field", "objstore/proto/objstore_pb2.py",
			`PutRequest\x12\x0b\n\x03key`, `PutRequest\x12\x0b\n\x03kez`, "proto.objstore.v1.PutRequest.key field",
		},
		{
			"ruby", "removed RPC", "lib/objstore/proto/objstore_services_pb.rb",
			"rpc :Put, ::Objstore::V1::PutRequest, ::Objstore::V1::PutResponse\n", "", "proto.objstore.v1.ObjectStore.Put rpc",
		},
		{
			"ruby", "removed message field", "lib/objstore/proto/objstore_pb.rb",
			`PutRequest\x12\x0b\n\x03key`, `PutRequest\x12\x0b\n\x03kez`, "proto.objstore.v1.PutRequest.key field",
		},
		{"ruby", "renamed keyword", "lib/objstore/client.rb", "def list(prefix: nil", "def list(start: nil", "ObjectStore.Client.list.prefix: keyword-parameter"},
		{"ruby", "removed attribute", "lib/objstore/models.rb", ":content_encoding, ", "", "ObjectStore.Models.Metadata.content_encoding reader"},
		{"ruby", "file that the entry point no longer loads", "lib/objstore.rb", "require_relative \"objstore/client\"\n", "", "ObjectStore.Client class"},
		{
			"ruby", "generated code that the client no longer loads", "lib/objstore/clients/grpc_client.rb",
			"require_relative \"../proto/objstore_services_pb\"\n", "", "proto.objstore.v1.ObjectStore.Put rpc",
		},
		{
			"ruby", "removed protocol", "lib/objstore/client.rb", "%i[rest grpc quic mcp unix]", "%i[rest grpc quic mcp]",
			"ObjectStore.Client.VALID_PROTOCOLS entry :unix",
		},
		{"ruby", "added protocol", "lib/objstore/client.rb", "%i[rest grpc quic mcp unix]", "%i[rest grpc quic mcp unix a]", ""},
		{
			"ruby", "changed default", "lib/objstore/client.rb", "def initialize(protocol: :rest", "def initialize(protocol: :grpc",
			"ObjectStore.Client.initialize.protocol: default :rest",
		},
		{"ruby", "added method", "lib/objstore/client.rb", "    def close\n", "    def ping\n    end\n\n    def close\n", ""},
		{"rust", "renamed method", "src/unix_client.rs", "pub fn new(", "pub fn open(", "unix_client.UnixClient.new method"},
		{"rust", "removed conversion", "src/error.rs", "Io(#[from] std::io::Error)", "Io(std::io::Error)", "error.Error implements From<std::io::Error>"},
		{"rust", "hidden module", "src/lib.rs", "pub mod duration;", "mod duration;", "duration module"},
		{"rust", "futures that are no longer Send", "src/client.rs", "#[async_trait]\npub trait", "#[async_trait(?Send)]\npub trait", "client.ObjectStore trait #[async_trait] : Send + Sync"},
		{"rust", "trait without boxed futures", "src/client.rs", "#[async_trait]\npub trait", "pub trait", "client.ObjectStore trait #[async_trait] : Send + Sync"},
		{"rust", "added method", "src/unix_client.rs", "impl UnixClient {", "impl UnixClient {\n    pub fn ping(&self) {}\n", ""},
		{"typescript", "renamed field", "src/types.ts", "contentType?:", "mimeType?:", "Metadata.contentType field"},
		{"typescript", "added required field", "src/types.ts", "contentType?:", "added: string;\n  contentType?:", "Metadata.added required-field"},
		{"typescript", "method that becomes optional", "src/types.ts", "  get(", "  get?(", "IObjectStoreClient.get required-method Promise<package.GetResponse>"},
		{"typescript", "changed default", "src/errors.ts", "statusCode: number = 500", "statusCode: number = 503", "ServerError.constructor.2 default 500"},
		{"typescript", "added optional field", "src/types.ts", "contentType?:", "added?: string;\n  contentType?:", ""},
		{"rust", "variant only in tests", "src/types.rs", "    Serving,", "    #[cfg(test)]\n    Serving,", "types.HealthStatus.Serving required-variant"},
		{"rust", "field only in tests", "src/types.rs", "pub key: String,\n    pub metadata: Metadata,", "#[cfg(test)]\n    pub key: String,\n    pub metadata: Metadata,", "types.ObjectInfo.key required-field"},
		{"rust", "variants in another order", "src/types.rs", "    Serving,\n    NotServing,\n", "    NotServing,\n    Serving,\n", "types.HealthStatus.NotServing required-variant = 2"},
		{"rust", "renamed library", rustManifest, "name = \"go_objstore\"", "name = \"objstore\"", "crate name go_objstore"},
		{"rust", "renamed package", rustManifest, "name = \"go-objstore\"", "name = \"objstore\"", "crate package go-objstore"},
		{"rust", "added variant", "src/types.rs", "NotServing,", "NotServing,\n    Degraded,", "HealthStatus.Degraded required-variant"},
		{"rust", "added field", "src/types.rs", "pub key: String,\n    pub metadata: Metadata,", "pub key: String,\n    pub extra: u8,\n    pub metadata: Metadata,", "ObjectInfo.extra required-field"},
		{"rust", "added private field", "src/types.rs", "pub key: String,\n    pub metadata: Metadata,", "pub key: String,\n    extra: u8,\n    pub metadata: Metadata,", "types.ObjectInfo exhaustive"},
		{"typescript", "removed export", "src/index.ts", "export { McpClient } from './clients/mcp-client';", "", "McpClient class"},
		{"typescript", "class exported as a type", "src/index.ts", "export { McpClient } from", "export type { McpClient } from", "McpClient value-export import"},
		{
			"typescript", "class behind a type import", "src/index.ts", "export { McpClient } from './clients/mcp-client';",
			"import type { McpClient } from './clients/mcp-client';\nexport { McpClient };", "McpClient value-export types",
		},
		{"typescript", "added class", "src/errors.ts", "export class ObjectStoreError", "export class NewError extends Error {}\nexport class ObjectStoreError", ""},
		{
			"csharp", "renamed parameter", "Clients/McpClient.cs", "public McpClient(string baseUrl",
			"public McpClient(string url", "required-parameter baseUrl",
		},
		{
			"csharp", "changed default", "IObjectStoreClient.cs", "string? policyId = null", "string? policyId = \"a\"",
			"ObjStore.SDK.IObjectStoreClient.TriggerReplicationAsync(string?,bool,int,System:Threading:CancellationToken).1 default null",
		},
		{
			"csharp", "alias for another type", "IObjectStoreClient.cs", "using ObjStore.SDK.Models;",
			"using ObjStore.SDK.Models;\nusing ObjectMetadata = ObjStore.SDK.Models.ObjectInfo;",
			"ObjStore.SDK.IObjectStoreClient.GetMetadataAsync(string,System:Threading:CancellationToken) required-method System.Threading.Tasks.Task<ObjStore.SDK.Models.ObjectMetadata?>",
		},
		{"csharp", "hidden class", "Models/ObjectInfo.cs", "public class", "internal class", "ObjStore.SDK.Models.ObjectInfo class"},
		{
			"csharp", "hidden generated types", "ObjStore.SDK.csproj", `GrpcServices="Client"`, `GrpcServices="Client" Access="Internal"`,
			"assembly protobuf ../../proto/objstore.proto Access Public",
		},
		{"csharp", "narrowed setter", "Models/ObjectInfo.cs", "Key { get; set; }", "Key { get; protected set; }", "ObjectInfo.Key set"},
		{
			"csharp", "added constructor with an argument", "Models/ObjectInfo.cs", "public class ObjectInfo\n{",
			"public class ObjectInfo\n{\n    public ObjectInfo(string key) { }", "ObjStore.SDK.Models.ObjectInfo.new() constructor",
		},
		{"csharp", "added constructor without arguments", "Models/ObjectInfo.cs", "public class ObjectInfo\n{", "public class ObjectInfo\n{\n    public ObjectInfo() { }\n    public int Added { get; set; }", ""},
		{
			"csharp", "sealed override", "Models/ReplicationPolicy.cs", "public override ReplicationMode Read", "public sealed override ReplicationMode Read",
			"ObjStore.SDK.Models.ReplicationModeConverter.Read(ref_System:Text:Json:Utf8JsonReader,System:Type,System:Text:Json:JsonSerializerOptions) overridable",
		},
		{"csharp", "property that can be overridden", "Models/ObjectInfo.cs", "public string Key { get; set; }", "public virtual string Key { get; set; }", ""},
		{"csharp", "added property", "Models/ObjectInfo.cs", "public class ObjectInfo\n{", "public class ObjectInfo\n{\n    public int Added { get; set; }", ""},
	} {
		t.Run(tc.sdk+", "+tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, tc.sdk, tc.file, tc.old, tc.text), tc.sdk)
			if err != nil {
				t.Fatal(err)
			}
			err = LineGuard("API", SDKFile(tc.sdk), lines).Run("../..", false)
			if tc.incompatible == "" {
				wantErr(t, err, errUnrecorded.Error())
				return
			}
			wantErr(t, err, errIncompatible.Error())
			wantErr(t, err, tc.incompatible)
		})
	}
}

// sdkEntry holds the file that each reader starts at.
// TestPublishedNames changes the files that name the Python distribution and
// the Ruby gem. A caller installs the SDK under that name, so another one or
// none is refused.
func TestPublishedNames(t *testing.T) {
	const (
		poetry = "[tool.poetry]\nname = \"go-objstore-sdk\"\n"
		setup  = "    name=\"go-objstore-sdk\",\n"
		gem    = "  spec.name          = \"objstore\"\n"
		python = "distribution name go-objstore-sdk"
		ruby   = "gem name objstore"
	)
	for _, tc := range []struct {
		sdk, name string
		// changes holds the file, the old text and the new one of each change.
		// A file with an empty old text is removed.
		changes []string
		// refused holds the line that the change takes away, unreadable the text
		// of an error. Without both, the change leaves the API as it is.
		refused, unreadable string
	}{
		{"python", "renamed", []string{pythonManifest, "go-objstore-sdk", "objstore-sdk", pythonSetup, setup, "    name=\"objstore-sdk\",\n"}, python, ""},
		{"python", "renamed without setup.py", []string{pythonManifest, "go-objstore-sdk", "objstore-sdk", pythonSetup, "", ""}, python, ""},
		{"python", "no pyproject.toml", []string{pythonManifest, "", ""}, python, ""},
		{"python", "no setup.py", []string{pythonSetup, "", ""}, "", ""},
		{"python", "table of the standard", []string{pythonManifest, poetry, "[ project ] # x\n'name' = 'go-objstore-sdk' # y\n[tool.poetry]\n"}, "", ""},
		{"python", "name with its tables", []string{pythonManifest, poetry, "tool.poetry.name = \"go-objstore-sdk\"\n[tool.poetry]\n"}, "", ""},
		{"python", "name of another table", []string{pythonManifest, "[tool.black]\n", "[[tool.poetry.source]]\nname = \"a\"\n[tool.black]\n"}, "", ""},
		{"python", "renamed only in pyproject.toml", []string{pythonManifest, "go-objstore-sdk", "objstore-sdk"}, "", "the name go-objstore-sdk, but objstore-sdk in pyproject.toml"},
		{"python", "renamed only in setup.py", []string{pythonSetup, setup, "    name=\"objstore-sdk\",\n"}, "", "the name objstore-sdk, but go-objstore-sdk in pyproject.toml"},
		{"python", "two tables with two names", []string{pythonManifest, "[tool.poetry]\n", "[project]\nname = \"a\"\n[tool.poetry]\n"}, "", "pyproject.toml:4: " + errSDKSourceForm.Error() + ": the distribution has the names a and go-objstore-sdk"},
		{"python", "no name", []string{pythonManifest, poetry, "[tool.poetry]\n"}, "", "the distribution has no name"},
		{"python", "empty name", []string{pythonManifest, poetry, "[tool.poetry]\nname = \"\"\n"}, "", "pyproject.toml:2"},
		{"python", "name that PyPI refuses", []string{pythonManifest, "go-objstore-sdk", "go objstore"}, "", "pyproject.toml:2"},
		{"python", "name with an escape", []string{pythonManifest, "go-objstore-sdk", `go\u002dobjstore-sdk`}, "", "pyproject.toml:2"},
		{"python", "name as a table", []string{pythonManifest, poetry, "[tool.poetry]\nname.a = \"b\"\n"}, "", "tool.poetry.name.a"},
		{"python", "table as a value", []string{pythonManifest, "[tool.poetry]\n", "project = { name = \"a\" }\n[tool.poetry]\n"}, "", "pyproject.toml:1"},
		{"python", "no name in setup.py", []string{pythonSetup, setup, ""}, "", "gives 0 names"},
		{"python", "name in setup.py from a variable", []string{pythonSetup, setup, "    name=NAME,\n"}, "", "name = NAME"},
		{"python", "name in setup.py from two strings", []string{pythonSetup, setup, "    name=\"go-objstore-sdk\" + \"a\",\n"}, "", "the name of the distribution"},
		{"python", "two calls of setup", []string{pythonSetup, "setup(\n", "setup(name=\"a\")\nsetup(\n"}, "", "gives 2 names"},

		{"ruby", "renamed", []string{rubyGemspec, "\"objstore\"", "\"go-objstore\""}, ruby, ""},
		{"ruby", "no specification", []string{rubyGemspec, "", ""}, ruby, ""},
		{"ruby", "other quotes and a comment", []string{rubyGemspec, "\"objstore\"", "'objstore' # spec.name = 'a'"}, "", ""},
		{"ruby", "no name", []string{rubyGemspec, gem, ""}, "", "the gem has no name"},
		{"ruby", "empty name", []string{rubyGemspec, "\"objstore\"", "\"\""}, "", "objstore.gemspec:2"},
		{"ruby", "name from a constant", []string{rubyGemspec, "\"objstore\"", "NAME"}, "", "objstore.gemspec:2"},
		{"ruby", "name with a value", []string{rubyGemspec, "\"objstore\"", "\"objstore#{X}\""}, "", "objstore.gemspec:2"},
		{"ruby", "name with a condition", []string{rubyGemspec, "\"objstore\"", "\"objstore\" if X"}, "", "objstore.gemspec:2"},
		{"ruby", "name with a call on the next line", []string{rubyGemspec, "\"objstore\"", "\"objstore\"\n    .succ"}, "", "objstore.gemspec:2"},
		{"ruby", "second name", []string{rubyGemspec, gem, gem + "  spec.name = \"a\"\n"}, "", "objstore.gemspec:3"},
		{"ruby", "changed name", []string{rubyGemspec, gem, gem + "  spec.name << \"a\"\n"}, "", "objstore.gemspec:3"},
	} {
		t.Run(tc.sdk+", "+tc.name, func(t *testing.T) {
			t.Parallel()
			source := sdkWith(t, tc.sdk, tc.changes[0], "", "")
			for i := 0; i < len(tc.changes); i += 3 {
				file, old, text := tc.changes[i], tc.changes[i+1], tc.changes[i+2]
				if old == "" {
					delete(source, file)
					continue
				}
				if !strings.Contains(string(source[file].Data), old) {
					t.Fatalf("%s does not hold %q", file, old)
				}
				source[file].Data = []byte(strings.Replace(string(source[file].Data), old, text, 1))
			}
			lines, err := SDKAPI(source, tc.sdk)
			if tc.unreadable != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.unreadable)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			err = LineGuard("API", SDKFile(tc.sdk), lines).Run("../..", false)
			if tc.refused == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			wantErr(t, err, errIncompatible.Error())
			wantErr(t, err, tc.refused)
		})
	}
}

// TestPublishedNameAlone reads an SDK that has a name but no public code.
// TestPythonPackaging changes only the files that decide which modules the
// Python distribution holds.
func TestPythonPackaging(t *testing.T) {
	const (
		packages = "packages = [{include = \"objstore\"}]\n"
		backend  = "build-backend = \"poetry.core.masonry.api\"\n"
		found    = "packages=find_packages(exclude=[\"tests\", \"tests.*\"]),\n"
	)
	for _, tc := range []struct{ name, file, old, text, unreadable string }{
		{"excluded module", pythonManifest, packages, packages + "exclude = [\"objstore/models.py\"]\n", "tool.poetry.exclude"},
		{"excluded module on its own line", pythonManifest, packages, packages + "exclude = [\n  \"objstore/models.py\",\n]\n", "tool.poetry.exclude"},
		{"exclusion after a list of lists", pythonManifest, packages, packages + "classifiers = [\n  [\"a\"]\n]\nexclude = [\"objstore/models.py\"]\n", "tool.poetry.exclude"},
		{"exclusion after a long text", pythonManifest, packages, packages + "description = \"\"\"\n[a]\n\"\"\"\nexclude = [\"objstore/models.py\"]\n", "three quotes"},
		{"exclusion with the whole key", pythonManifest, "[tool.poetry]\n", "tool.poetry.exclude = [\"objstore/models.py\"]\n[tool.poetry]\n", "tool.poetry.exclude"},
		{"further files", pythonManifest, packages, packages + "include = [\"a.py\"]\n", "tool.poetry.include"},
		{"build script", pythonManifest, packages, packages + "build = \"build.py\"\n", "tool.poetry.build"},
		{"no package", pythonManifest, packages, packages + "package-mode = false\n", "tool.poetry.package-mode"},
		{"only one module", pythonManifest, packages, "packages = [{include = \"objstore/client.py\"}]\n", "tool.poetry.packages"},
		{"only in the source archive", pythonManifest, packages, "packages = [{include = \"objstore\", format = \"sdist\"}]\n", "tool.poetry.packages"},
		{"packages as tables", pythonManifest, "[build-system]\n", "[[tool.poetry.packages]]\ninclude = \"a\"\n[build-system]\n", "tool.poetry.packages.include"},
		{"no packages", pythonManifest, packages, "", "tool.poetry.packages"},
		{"another backend", pythonManifest, backend, "build-backend = \"setuptools.build_meta\"\n", "setuptools.build_meta"},
		{"no backend", pythonManifest, backend, "", "the build backend"},
		{"backend in the source", pythonManifest, backend, backend + "backend-path = [\".\"]\n", "build-system.backend-path"},
		{"list without an end", pythonManifest, packages, "packages = [\n", "no end"},
		{"text without an end", pythonManifest, packages, packages + "readme = \"a\n", "a text has no end"},
		{"other lines and quotes", pythonManifest, packages, "packages = [ # x\n  { include = 'objstore' }, # ]\n]\n", ""},
		{"setting that changes no module", pythonManifest, packages, packages + "keywords = [\"a#b\", \"c]\"]\n", ""},
		{"setup.py with another exclusion", pythonSetup, "\"tests.*\"]", "\"tests.*\", \"objstore.proto\"]", "the modules of the distribution"},
		{"setup.py with another directory", pythonSetup, found, found + "    package_dir={\"\": \"a\"},\n", "package_dir"},
		{"setup.py with arguments from elsewhere", pythonSetup, found, found + "    **MORE,\n", "MORE"},
		{"setup.py without packages", pythonSetup, found, "", "names no packages"},
		{"setup.py with other quotes", pythonSetup, found, "packages=find_packages(\n        exclude=['tests', 'tests.*'],\n    ),\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, "python", tc.file, tc.old, tc.text), "python")
			if tc.unreadable != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.unreadable)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := LineGuard("API", SDKFile("python"), lines).Run("../..", false); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("directory without its file", func(t *testing.T) {
		source := sdkWith(t, "python", pythonSetup, "", "")
		source["objstore/a/b.py"] = &fstest.MapFile{Data: []byte("x = 1\n")}
		_, err := SDKAPI(source, "python")
		wantErr(t, err, "objstore/a/__init__.py")
	})
}

// TestRubyPackaging changes only the specification of the gem, which decides
// which files a user installs and where Ruby looks for them.
func TestRubyPackaging(t *testing.T) {
	const (
		glob    = `Dir.glob("{lib,spec}/**/*")`
		files   = "  spec.files = " + glob + " + %w[README.md LICENSE Gemfile]\n"
		paths   = "  spec.require_paths = [\"lib\"]\n"
		unknown = "the guard cannot tell which files the gem holds"
	)
	for _, tc := range []struct{ name, old, text, unreadable string }{
		{"file left out", glob, `Dir.glob("lib/{objstore,objstore/{client,errors,version},objstore/{clients,proto}/*}.rb")`, "the gem lacks lib/objstore/models.rb"},
		{"files left out by a call", glob, glob + `.reject { |f| f.end_with?("models.rb") }`, unknown},
		{"files left out on the next line", files, files + "    .reject { |f| f }\n", unknown},
		{"files taken away", glob, glob + ` - ["lib/objstore/models.rb"]`, unknown},
		{"files taken away later", files, files + "  spec.files -= [\"lib/objstore/models.rb\"]\n", unknown},
		{"files taken away in a condition", files, files + "  if X\n    spec.files.pop\n  end\n", unknown},
		{"files taken away in another setting", files, files + "  spec.license = \"a\"; spec.files.pop\n", unknown},
		{"files set again", files, files + files, unknown},
		{"files in a condition", "Gemfile]\n", "Gemfile] if X\n", unknown},
		{"files from a command", glob, "`git ls-files`.split", unknown},
		{"glob with flags", glob, `Dir.glob("lib/**/*", File::FNM_EXTGLOB)`, unknown},
		{"glob without an end", glob, `Dir.glob("{lib/**/*")`, "cannot be read"},
		{"only one level", glob, `Dir.glob("lib/*")`, "the gem lacks lib/objstore/version.rb"},
		{"only one level below a name", glob, `Dir.glob("lib/**")`, "the gem lacks"},
		{"only the entry point", glob, "%w[lib/objstore.rb]", "the gem lacks lib/objstore/version.rb"},
		{"generated code left out", glob, `Dir.glob("lib/{*,objstore/*,objstore/clients/*}.rb")`, "the gem lacks lib/objstore/proto/objstore_services_pb.rb"},
		{"no files", files, "", "the gem lacks lib/objstore.rb"},
		{"another require path", paths, "  spec.require_paths = [\"src\"]\n", "where Ruby finds them"},
		{"second require path", paths, "  spec.require_paths = [\"ext\", \"lib\"]\n", "where Ruby finds them"},
		{"require path under its other name", paths, "  spec.require_path = \"src\"\n", "where Ruby finds them"},
		{"further require path", paths, paths + "  spec.require_paths << \"ext\"\n", "where Ruby finds them"},
		{"extension", paths, paths + "  spec.extensions = [\"ext/extconf.rb\"]\n", "where Ruby finds them"},

		{"other quotes and a comment", glob, `Dir.glob('lib/**/*.rb') + Dir.glob( "spec/**/*" )`, ""},
		{"list of every file on more lines", glob, "%w[\n    lib/objstore.rb\n  ] + Dir.glob(\"lib/objstore/**/*.rb\")", ""},
		{"comment after the files", "Gemfile]\n", "Gemfile] # all\n", ""},
		{"require path in words", paths, "  spec.require_paths = %w[lib] # x\n", ""},
		{"default require path", paths, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, "ruby", rubyGemspec, tc.old, tc.text), "ruby")
			if tc.unreadable != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.unreadable)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := LineGuard("API", SDKFile("ruby"), lines).Run("../..", false); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestTypeScriptDefaults changes the default of a parameter.
func TestTypeScriptDefaults(t *testing.T) {
	source := func(text string) fstest.MapFS {
		return typescriptSource(typescriptPublished, map[string]string{"src/index.ts": text})
	}
	const readable = "export function f(a: number = 1, b: O = { c: 'd e', g: [-1.5e3, null] }): void {}\n"
	for _, tc := range []struct{ name, old, changed, incompatible string }{
		{"number", "= 1", "= 2", "f.1 default 1"},
		{"part of an object", "'d e'", "'D'", "f.2 default {c: 'd e', g: [-1.5e3, null]}"},
		{"default that is taken away", "a: number = 1", "a?: number", "f.1 default 1"},
		{"private method", "export", "class C { private m(a = N): void {} }\nexport class D {}\nexport", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantChange(t, "typescript", source(readable), source(strings.Replace(readable, tc.old, tc.changed, 1)), tc.incompatible)
		})
	}
	for _, value := range []string{"N", "E.X", "g()", "{ a: N }", "{ N }", "[1, N]", "`${N}`", "'a' + N"} {
		t.Run(value, func(t *testing.T) {
			wantRead(t, source(strings.Replace(readable, "= 1", "= "+value, 1)), "typescript", "the value of the default", "")
		})
	}
}

// TestTypeScriptModules reads declarations of the build for import, which a
// compiler finds only when each path has its extension.
// TestTypeScriptInferred leaves out the type of a public member. The compiler
// infers it then, so it can change while the source of the member stays.
func TestTypeScriptInferred(t *testing.T) {
	const source = `import { X } from './b';
export class C {
  a: string = 'x';
  static readonly b: number = 1;
  constructor(public c: string, private d: number = 1) {}
  go(e: string, f: number = 1, ...g: X[]): string { return e; }
  get h(): string { return ''; }
  set h(i: string) {}
  protected async j(): Promise<void> {}
}
export interface I {
  k: string;
  l(m: string): void;
}
export async function n(o?: string): Promise<void> {}
export const p: number = 1;
function q(r: string): string { return r; }
export { q as s };
`
	const file = "src/index.ts"
	read := func(t *testing.T, source string) error {
		t.Helper()
		_, err := typescriptLines(source, map[string]string{"src/b.ts": "export interface X { a: string }\n"})
		return err
	}
	if err := read(t, source); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, text, want string }{
		{"field", "a: string =", "a =", file + ":3: %the field C.a has no type"},
		{"static field", "b: number", "b", file + ":4: %the field C.b has no type"},
		{"field from a constructor", "public c: string", "public c = 'x'", file + ":5: %the parameter c of C.constructor has no type"},
		{"parameter of a constructor", "d: number = 1", "d = 1", file + ":5: %the parameter d of C.constructor has no type"},
		{"method", "X[]): string {", "X[]) {", file + ":6: %C.go has no type for its result"},
		{"parameter", "go(e: string", "go(e", file + ":6: %the parameter e of C.go has no type"},
		{"parameter with a default", "f: number = 1", "f = 1", file + ":6: %the parameter f of C.go has no type"},
		{"rest of the parameters", "g: X[]", "g", file + ":6: %the parameter g of C.go has no type"},
		{"getter", "h(): string", "h()", file + ":7: %C.h has no type for its result"},
		{"setter", "i: string", "i", file + ":8: %the parameter i of C.h has no type"},
		{"protected method", "j(): Promise<void>", "j()", file + ":9: %C.j has no type for its result"},
		{"field of an interface", "k: string", "k", file + ":12: %the field I.k has no type"},
		{"method of an interface", "l(m: string): void", "l(m: string)", file + ":13: %I.l has no type for its result"},
		{"function", "n(o?: string): Promise<void>", "n(o?: string)", file + ":15: %n has no type for its result"},
		{"optional parameter", "o?: string", "o?", file + ":15: %the parameter o of n has no type"},
		{"constant", "p: number", "p", file + ":16: %the constant p has no type"},
		{"function in an export list", "q(r: string): string", "q(r: string)", file + ":17: %q has no type for its result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(source, tc.old) {
				t.Fatalf("the source has no %q", tc.old)
			}
			at, text, _ := strings.Cut(tc.want, "%")
			err := read(t, strings.Replace(source, tc.old, tc.text, 1))
			wantErr(t, err, at)
			wantErr(t, err, text)
		})
	}
	for _, tc := range []struct{ name, added string }{
		{"private method", "export class D { private a(b = 1) { return b; } }"},
		{"private field", "export class D { private a = 1; #b = 2; }"},
		{"function that is not exported", "function d(a = 1) { return a; }"},
		{"class that is not exported", "class D { a = 1; b(c = 1) { return c; } }"},
		{"constant that is not exported", "const d = 1;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := read(t, source+tc.added+"\n"); err != nil {
				t.Errorf("no caller sees this type: %v", err)
			}
		})
	}
}

func TestTypeScriptModules(t *testing.T) {
	source := func(dir, index string) fstest.MapFS {
		manifest := strings.Replace(typescriptPublished, `"types": "./dist/cjs/`, `"types": "./dist/`+dir+`/`, 1)
		return typescriptSource(manifest, map[string]string{
			"src/index.ts": index,
			"src/a.ts":     "export interface A { b: string }\n",
		})
	}
	const found = "import x from 'y';\nexport * from './a.js';\n"
	wantChange(t, "typescript", source("cjs", found), source("esm", found), "package types-format cjs")
	wantChange(t, "typescript", source("esm", found), source("cjs", found), "package types-format esm")
	for _, index := range []string{
		"export * from './a';\n",
		"import { A } from './a';\nexport { A };\n",
		"import * as a from './a';\nexport interface B { b: string }\n",
		"import './a';\nexport interface B { b: string }\n",
		"export type B = import('./a').A;\n",
	} {
		t.Run(index, func(t *testing.T) { wantRead(t, source("esm", index), "typescript", "without its extension", "") })
	}
}

func TestPublishedNameAlone(t *testing.T) {
	for sdk, source := range map[string]fstest.MapFS{
		"python": {sdkEntry["python"]: {Data: []byte("_x = 1\n")}, pythonManifest: {Data: []byte("[project]\nname = \"a\"\n")}},
		"ruby":   {rubyEntry: {Data: []byte("# x\n")}, rubyGemspec: {Data: []byte("spec.name = \"a\"\n")}},
	} {
		wantRead(t, source, sdk, "no public name", "")
	}
}

var sdkEntry = map[string]string{
	"python": "objstore/a.py", "ruby": rubyEntry, "rust": "src/lib.rs", "typescript": "src/index.ts", "csharp": "A.cs",
}

// typescriptPublished is a package.json with every entry point the guard reads.
const typescriptPublished = `{
  "name": "@a/b",
  "main": "dist/cjs/index.js", "module": "dist/esm/index.js", "types": "dist/cjs/index.d.ts",
  "exports": {".": {"types": "./dist/cjs/index.d.ts", "import": "./dist/esm/index.js", "require": "./dist/cjs/index.js"}},
  "files": ["dist"],
  "scripts": {"build": "tsc -p tsconfig.cjs.json && tsc -p tsconfig.esm.json && node scripts/fix-esm.cjs"}
}`

// The settings files of the TypeScript compiler: one for each build, and the
// one that both extend.
const (
	typescriptShared     = "tsconfig.json"
	typescriptForRequire = "tsconfig.cjs.json"
	typescriptForImport  = "tsconfig.esm.json"
)

// typescriptSource returns a package with the settings of both builds. files
// holds its other files by their path.
func typescriptSource(manifest string, files map[string]string) fstest.MapFS {
	const settings = `{"compilerOptions": {"module": "%s", "rootDir": "src", "outDir": "dist/%s", "declaration": true}, "include": ["src/**/*"]}`
	source := fstest.MapFS{
		typescriptManifest:   {Data: []byte(manifest)},
		typescriptForRequire: {Data: fmt.Appendf(nil, settings, "commonjs", "cjs")},
		typescriptForImport:  {Data: fmt.Appendf(nil, settings, "es2020", "esm")},
	}
	for name, text := range files {
		source[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return source
}

// typescriptLines reads a package whose src/index.ts holds index. files holds
// its other files by their path.
func typescriptLines(index string, files map[string]string) ([]string, error) {
	source := typescriptSource(typescriptPublished, files)
	source[sdkEntry["typescript"]] = &fstest.MapFile{Data: []byte(index)}
	return SDKAPI(source, "typescript")
}

// TestSDKForms gives each reader one small source.
func TestSDKForms(t *testing.T) {
	for _, tc := range []struct{ sdk, source, want string }{
		{"python", `
class A(Base):
    """Text with def x() and "quotes"."""
    size: int
    name: str = Field(
        ..., description="a (b")
    note: str = Field(description="no default")
    tag: str = Field(None)
    tags: Dict[ str,int ] = Field(default_factory=dict)
    parts: Optional[
        List[str],
    ] = None
    joined: \
        int = 1
    either: str|None = None
    _hidden = 1

    @staticmethod
    async def make(a, *, b, c=1): return a

    def _private(self): self.no = 1
    def __init__(this, n) -> dict[str, int]:
        this.n = n
        this.typed: dict = {}
        this._no = 1
        this.other: int
        if this.compared == n:
            other.no = this.last = {"a": this.read}
        this.n.deep = 1
    def call(self, *args, **kw):
        def inner(): pass

try:
    import grpc
    OK = True
except ImportError:
    OK = False
`, `a.A class; a.A extends Base; a.A.__init__ method; a.A.__init__.1 required-parameter n; a.A.last attribute; a.A.n attribute; a.A.typed attribute; a.A.call method; a.A.call.* arguments; a.A.call.** keywords; a.A.either default None; a.A.either field str | None; a.A.joined default 1; a.A.joined field int; a.A.make async-static-method; a.A.make.1 required-parameter a; a.A.make.b: required-keyword-parameter; a.A.make.c: default 1; a.A.make.c: keyword-parameter; a.A.name required-field str; a.A.note required-field str; a.A.parts default None; a.A.parts field Optional[List[str]]; a.A.size required-field int; a.A.tag default None; a.A.tag field str; a.A.tags default-factory dict; a.A.tags field Dict[str, int]; a.OK constant`},
		{"ruby", `
# comment
module M
  LIMIT = 3
  class E < StandardError; end
  class A
    attr_reader :x,
                :y
    def initialize(a, b = {}, c:, d: 1, *r, **o, &blk)
      if a
        def_not_a_method
      end
    rescue E
      nil
    end
    private
    def hidden; end
  end
end
`, `M module; M.A class; M.A.initialize method; M.A.initialize.& block; M.A.initialize.* arguments; M.A.initialize.** keywords; M.A.initialize.1 required-parameter a; M.A.initialize.2 default {}; M.A.initialize.2 parameter b; M.A.initialize.c: required-keyword-parameter; M.A.initialize.d: default 1; M.A.initialize.d: keyword-parameter; M.A.x reader; M.A.y reader; M.E class; M.E extends StandardError; M.LIMIT constant; M.LIMIT value 3`},
		{"rust", `
//! docs /* nested /* comment */ */
#[derive(Clone, Debug)]
pub struct A<'a, T: Copy> { pub x: &'a str, y: char, pub(crate) z: Vec<T>, }
pub struct Pair(pub u8, u8);
struct Hidden { x: u8 }
pub enum E { One, #[error("a")] Two(#[from] Hidden), Three { a: u8 }, Four { #[from] source: io::Error } }
pub struct F { #[from] pub(crate) a: G<u8> }
pub trait T { fn must(&self, n: u8) -> u8; fn may(&self) {} }
impl<'a, T: Copy> A<'a, T> {
    pub const MAX: usize = 3;
    pub async fn go(&mut self, key: impl Into<String>,) -> Result<(), E> { let c = '{'; let s = r#"}""#; }
    fn no(&self) {}
}
impl Hidden { pub fn not_listed(&self) {} }
impl<'a, T: Copy> Drop for A<'a, T> { fn drop(&mut self) {} }
#[cfg(test)]
mod tests { pub fn t() {} }
`, `A derives Clone; A derives Debug; A implements Drop; A struct <'a, T: Copy>; A.MAX const usize; A.go method async (&mut self) -> Result<(), crate::E>; A.go.1 required-parameter key: impl Into<String>; A.x field &'a str; E enum; E exhaustive; E implements From<crate::Hidden>; E implements From<io::Error>; F struct; F implements From<G<u8>>; E.Four required-variant {source: io::Error}; E.One required-variant; E.Three required-variant {a: u8}; E.Two required-variant (crate::Hidden); Pair struct; Pair.0 field u8; T trait; T.may method (&self); T.must required-method (&self) -> u8; T.must.1 required-parameter n: u8`},
		{"typescript", `
import x from 'y';
export abstract class A extends Error {
  private readonly p: string = 'a}';
  protected q: RegExp = /[/}]/g;
  static made?: number;
  constructor(public readonly host: string, private port: number = 1) { super(); }
  async go<T>(o: { a: string }, ...rest: T[]): Promise<{ b: T }> { return ` + "`${o.a + '}'}`" + `; }
  private no(): void {}
  get v(): string { return ''; }
}
export interface I { a: string; b?: number; m(x?: string): void }
export enum E { X = 'x', Y = 'y' }
export type U = 'a' | 'b';
export { hidden as shown };
function hidden(a: string): void {}
function unlisted(): void {}
`, `A abstract-class extends Error; A.constructor method; A.constructor.1 required-parameter host: string; A.constructor.2 default 1; A.constructor.2 parameter port: number; A.go method <T> Promise<{b: T}>; A.go.1 required-parameter o: {a: string}; A.go.2 parameter ...rest: T[]; A.host readonly-field string; A.made static-field optional number; A.q protected-field RegExp; A.v getter string; A value-export import; A value-export require; A value-export types; E enum; E value-export import; E value-export require; E value-export types; E.X value = 'x'; E.Y value = 'y'; I interface; I.a required-field string; I.b field optional number; I.m required-method void; I.m.1 parameter x: string; package name @a/b; package runtime node any; package types-format cjs; U type = 'a' | 'b'; shown function void; shown.1 required-parameter a: string; shown value-export import; shown value-export require; shown value-export types`},
		{"csharp", `
using System;
namespace N;
#region r
[Obsolete("x]")]
public sealed class A<T> : IDisposable where T : class
{
    private int _x = 1;
    public const string S = @"a""}";
    public A(string a = "{") : this(1) { }
    public T Get<U>(ref U u, int n = 0) => throw new E($"{n:x} {(n > 0 ? "}" : "")}");
    public T Get() { return default; }
    public (int A, int B) P { get; private set; } = (1, 2);
    void IDisposable.Dispose() { }
    protected virtual void D(params string[] a) { }
}
#endregion
public interface I { int P { get; } void M(string a); }
public enum E { X, Y = 5 }
class Hidden { public int Z; }
`, `N.A<T> constraint where T: class; N.A<T> extends System.IDisposable; N.A<T> sealed-class; N.A<T>.D(params_string[]) protected-method void; N.A<T>.D(params_string[]).1 required-parameter a; N.A<T>.Get() method T; N.A<T>.Get<U>(ref_U,int) method T; N.A<T>.Get<U>(ref_U,int).1 required-parameter u; N.A<T>.Get<U>(ref_U,int).2 default 0; N.A<T>.Get<U>(ref_U,int).2 parameter n; N.A<T>.P default (1, 2); N.A<T>.P get; N.A<T>.P property (int A, int B); N.A<T>.S const-field string; N.A<T>.S value @"a""}"; N.A<T>.new(string) constructor; N.A<T>.new(string).1 default "{"; N.A<T>.new(string).1 parameter a; N.E enum; N.E.X value 0; N.E.Y value 5; N.I interface; N.I.M(string) overridable; N.I.M(string) required-method void; N.I.M(string).1 required-parameter a; N.I.P get; N.I.P overridable; N.I.P required-property int`},
	} {
		t.Run(tc.sdk, func(t *testing.T) {
			lines, err := SDKAPI(typescriptSource(typescriptPublished, map[string]string{sdkEntry[tc.sdk]: tc.source}), tc.sdk)
			if err != nil {
				t.Fatal(err)
			}
			diff := CompareLines(strings.Split(tc.want, "; "), lines)
			if len(diff.Removed)+len(diff.Changed)+len(diff.Required)+len(diff.Added) > 0 {
				t.Errorf("the lines differ: %+v", diff)
			}
		})
	}
}

// TestPythonTypes changes the annotations of a function and compares the lines
// of both.
func TestPythonTypes(t *testing.T) {
	read := func(t *testing.T, source string) []string {
		t.Helper()
		lines, err := SDKAPI(fstest.MapFS{sdkEntry["python"]: {Data: []byte(source)}}, "python")
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	const (
		same     = "same"
		addition = "addition"
		refused  = "refused"
	)
	for _, tc := range []struct{ name, old, current, want string }{
		{"spaces", "def f(a: Dict[str, int]) -> int | None: pass", "def f(a:Dict[ str,int ])->int|None: pass", same},
		{"line breaks", "def f(a: Dict[str, int]) -> List[int]: pass", "def f(\n    a: Dict[\n        str,\n        int,\n    ],\n) -> List[\n    int\n]: pass", same},
		{"joined lines", "def f(a: int) -> int: pass", "def f(a: \\\n  int) \\\n  -> int: pass", same},
		{"quotes of a forward reference", "def f(a: A) -> List[A]: pass", "def f(a: 'A') -> \"List['A']\": pass", same},
		{"quotes of a value", "def f(a: Literal['x']): pass", "def f(a: Literal[\"x\"]): pass", same},
		{"quotes in an annotated type", "def f(a: Annotated[A, 'x']): pass", "def f(a: Annotated['A', \"x\"]): pass", same},
		{"a string value is no name", "def f(a: Literal['x']): pass", "def f(a: Literal[x]): pass", refused},
		{"changed value", "def f(a: Literal['x']): pass", "def f(a: Literal['y']): pass", refused},
		{"changed keyword", "def f(*, a: int = 1): pass", "def f(*, a: str = 1): pass", refused},
		{"changed arguments", "def f(*a: int): pass", "def f(*a: str): pass", refused},
		{"changed keywords", "def f(**a: int): pass", "def f(**a: str): pass", refused},
		{"changed parameter", "def f(a: int): pass", "def f(a: str): pass", refused},
		{"changed result", "async def f() -> int: pass", "async def f() -> str: pass", refused},
		{"changed property", "class A:\n    @property\n    def a(self) -> int: pass", "class A:\n    @property\n    def a(self) -> str: pass", refused},
		{
			"result of a property with a setter",
			"class A:\n    @property\n    def a(self) -> int: pass\n    @a.setter\n    def a(self, v): pass",
			"class A:\n    @property\n    def a(self) -> int: pass\n    @a.setter\n    def a(self, v) -> None: pass", same,
		},
		{"result of a constructor", "class A:\n    def __init__(self): pass", "class A:\n    def __init__(self) -> None: pass", same},
		{"changed default of a parameter", "def f(a=1): pass", "def f(a=2): pass", refused},
		{"changed default of a keyword", "def f(*, a=1): pass", "def f(*, a=2): pass", refused},
		{"changed default of a method", "class A:\n    def f(self, a=None): pass", "class A:\n    def f(self, a=0): pass", refused},
		{"added default", "def f(a): pass", "def f(a=1): pass", addition},
		{"quotes and spaces of a default", "def f(a='x', b=[1,2]): pass", "def f(a=\"x\", b=[1, 2]): pass", same},
		{"changed default of a field", "class A:\n    a: bool = Field(True)", "class A:\n    a: bool = Field(False)", refused},
		{"changed named default of a field", "class A:\n    a: int = Field(ge=0, default=1)", "class A:\n    a: int = Field(ge=0, default=2)", refused},
		{"changed member as the default", "class A:\n    a: B = Field(B.X)", "class A:\n    a: B = Field(B.Y)", refused},
		{"changed plain default of a field", "class A:\n    a: int = 1", "class A:\n    a: int = 2", refused},
		{"changed factory", "class A:\n    a: B = Field(default_factory=dict)", "class A:\n    a: B = Field(default_factory=list)", refused},
		{"factory for a default", "class A:\n    a: B = Field(None)", "class A:\n    a: B = Field(default_factory=dict)", refused},
		{"other ways to write a default", "class A:\n    a: int = 1", "class A:\n    a: int = Field(default=1, description='x')", same},
		{"required field with a default", "class A:\n    a: int = Field(...)", "class A:\n    a: int = Field(b'x')", addition},
		{"added constraint", "class A:\n    a: str = Field(...)", "class A:\n    a: str = Field(..., min_length=10)", refused},
		{"added constraint after a default", "class A:\n    a: int = Field(1)", "class A:\n    a: int = Field(1, ge=0)", refused},
		{"added constraint to a plain field", "class A:\n    a: str", "class A:\n    a: str = Field(pattern='x')", refused},
		{"changed constraint", "class A:\n    a: int = Field(ge=0)", "class A:\n    a: int = Field(ge=1)", refused},
		{"other ways to write a constraint", "class A:\n    a: str = Field(..., pattern='x', max_length=3)", "class A:\n    a: str = Field(max_length = 3, pattern=\"x\")", same},
		{"arguments that refuse nothing", "class A:\n    a: str = Field(...)", "class A:\n    a: str = Field(..., title='x', description='y', examples=['z'])", same},
		{"added field with a constraint", "class A:\n    b: int", "class A:\n    b: int\n    a: int = Field(1, ge=0)", addition},
		{"constraint of a private field", "class A:\n    b: int\n    _a: int = Field(1)", "class A:\n    b: int\n    _a: int = Field(1, ge=0)", same},
		{"added configuration", "class A:\n    a: int", "class A:\n    model_config = ConfigDict(extra='forbid')\n    a: int", refused},
		{"changed configuration", "class A:\n    model_config = ConfigDict(title='x')", "class A:\n    model_config = ConfigDict(title='x', strict=True)", refused},
		{"changed configuration with a type", "class A:\n    model_config: ClassVar[ConfigDict] = {'extra': 'ignore'}", "class A:\n    model_config: ClassVar[ConfigDict] = {'extra': 'forbid'}", refused},
		{"added validator", "class A:\n    a: int", "class A:\n    a: int\n    @field_validator('a')\n    @classmethod\n    def _check(cls, v): pass", refused},
		{"second validator", "class A:\n    a: int\n    @model_validator(mode='after')\n    def _b(self): pass", "class A:\n    a: int\n    @model_validator(mode='after')\n    def _b(self): pass\n    @model_validator(mode='after')\n    def _c(self): pass", refused},
		{"validator of another field", "class A:\n    @field_validator('a')\n    def f(cls, v): pass", "class A:\n    @field_validator('b')\n    def f(cls, v): pass", refused},
		{"added model with a validator", "class A:\n    a: int", "class A:\n    a: int\nclass B:\n    model_config = ConfigDict(strict=True)\n    @model_validator(mode='after')\n    def _b(self): pass", addition},
		{"default of a private field", "class A:\n    b: int\n    _a: int = 1", "class A:\n    b: int\n    _a: int = 2", same},
		{"added annotations", "def f(a, *b, c=1, **d): pass", "def f(a: int, *b: int, c: int=1, **d: int) -> int: pass", addition},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diff := CompareLines(read(t, tc.old+"\n"), read(t, tc.current+"\n"))
			got := addition
			if diff.Empty() {
				got = same
			} else if diff.Incompatible() {
				got = refused
			}
			if got != tc.want {
				t.Errorf("the change is %s, want %s:\n%s", got, tc.want, diff)
			}
		})
	}
}

// TestPythonImports changes what an imported name of a module stands for, and
// compares the lines of both.
func TestPythonImports(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, source string) ([]string, error) {
		t.Helper()
		return SDKAPI(fstest.MapFS{
			"objstore/__init__.py": {Data: nil},
			"objstore/_b.py":       {Data: []byte("from io import BytesIO as C\nclass D: pass\nclass E: pass\n")},
			"objstore/_c.py":       {Data: []byte("import objstore._b as b\nclass D: pass\n")},
			sdkEntry["python"]:     {Data: []byte(source)},
		}, "python")
	}
	const field = "class A:\n    x: Optional[date]\n"
	for _, tc := range []struct{ name, old, current, want string }{
		{"type of a field", "from datetime import datetime as date\n" + field, "from datetime import date\n" + field, "a.A.x required-field Optional[datetime.datetime]"},
		{"type of a parameter", "from m import X\ndef f(a: X): pass", "from n import X\ndef f(a: X): pass", "a.f.1 type m.X"},
		{"type of a result", "from m import X\ndef f() -> 'List[X]': pass", "from n import X\ndef f() -> 'List[X]': pass", "a.f returns List[m.X]"},
		{"base class", "from m import X\nclass A(X): pass", "from n import X\nclass A(X): pass", "a.A extends m.X"},
		{"module", "import m as x\ndef f(a: x.X): pass", "import n as x\ndef f(a: x.X): pass", "a.f.1 type m.X"},
		{"default", "from m import X\ndef f(a=X.Y): pass", "from n import X\ndef f(a=X.Y): pass", "a.f.1 default m.X.Y"},
		{"factory", "from m import X\nclass A:\n    x: int = Field(default_factory=X)", "from n import X\nclass A:\n    x: int = Field(default_factory=X)", "a.A.x default-factory m.X"},
		{"import instead of a declaration", "class X: pass\ndef f(a: X): pass", "from m import X\ndef f(a: X): pass", "a.f.1 type X"},
		{"one branch", "try:\n    from m import X\nexcept E:\n    X = None\ndef f(a: X): pass", "try:\n    from n import X\nexcept E:\n    X = None\ndef f(a: X): pass", "a.f.1 type m.X or objstore.a.X"},
		{"import of another module", "from objstore._b import C\ndef f(a: C): pass", "from objstore._b import E as C\ndef f(a: C): pass", "a.f.1 type io.BytesIO"},
		{"other ways to import", "from objstore._b import C, D\ndef f(a: C, b: D): pass", "import objstore._b\nfrom . import _c as c\ndef f(a: objstore._b.C, b: c.b.D): pass", ""},
		{"import under another name", "from m import X\ndef f(a: X): pass", "from m import X as Y\ndef f(a: Y): pass", ""},
		{"enum under another name", "from enum import Enum\nclass A(Enum):\n    X = 1", "from enum import Enum as E\nclass A(E):\n    X = 1", ""},
		{"member and keyword with the name", "from m import X\ndef f(a: y.X = z(X=1)): pass", "from n import X\ndef f(a: y.X = z(X=1)): pass", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old, err := read(t, tc.old+"\n")
			if err != nil {
				t.Fatal(err)
			}
			current, err := read(t, tc.current+"\n")
			if err != nil {
				t.Fatal(err)
			}
			diff := CompareLines(old, current)
			if tc.want == "" && !diff.Empty() || tc.want != "" && !slices.Contains(diff.Removed, tc.want) {
				t.Errorf("the change must refuse %q:\n%s", tc.want, diff)
			}
		})
	}
	for _, tc := range []struct{ source, want string }{
		{"from m import *", "an import"},
		{"class A:\n    from m import X", "an import in a class"},
		{"from objstore._b import F\ndef f(a: F): pass", "does not declare F"},
		{"from objstore._d import F\ndef f(a: F): pass", "objstore/_d/__init__.py: file does not exist"},
	} {
		_, err := read(t, tc.source+"\ndef g(a: int): pass\n")
		wantErr(t, err, tc.want)
	}
}

// TestPythonFieldDefaults records a model field as required unless its Field
// call holds a default.
func TestPythonFieldDefaults(t *testing.T) {
	const optional, required = "a.A.x field int", "a.A.x required-field int"
	for _, tc := range []struct{ arguments, want string }{
		{"default=..., description='y'", required},
		{"description='y', default=...", required},
		{"default=Ellipsis", required},
		{"Ellipsis", required},
		{"...", required},
		{"default=1", optional},
		{"default=None", optional},
		{"default_factory=int", optional},
		{"1", optional},
	} {
		t.Run(tc.arguments, func(t *testing.T) {
			source := "class A:\n    x: int = Field(" + tc.arguments + ")\n"
			lines, err := SDKAPI(fstest.MapFS{sdkEntry["python"]: {Data: []byte(source)}}, "python")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(lines, tc.want) {
				t.Errorf("the lines are %q, want %q", lines, tc.want)
			}
		})
	}
}

// TestRubyLoaded lists only the classes in the files that the gem loads.
func TestRubyLoaded(t *testing.T) {
	const class = "\nclass %s\nend\n"
	source := fstest.MapFS{}
	for file, text := range map[string]string{
		"lib/objstore.rb":     "require \"json\"\nrequire \"objstore/path\"\nmodule M\n  require_relative \"objstore/one\"\nend\n",
		"lib/objstore/one.rb": "require_relative 'deep/two.rb'\nclass One\n  def call\n    require_relative \"late\"\n  end\nend\n",
		// The files load each other.
		"lib/objstore/deep/two.rb":   "require_relative \"../one\"" + fmt.Sprintf(class, "Two"),
		"lib/objstore/path.rb":       fmt.Sprintf(class, "Path"),
		"lib/objstore/late.rb":       fmt.Sprintf(class, "Late"),
		"lib/objstore/never.rb":      fmt.Sprintf(class, "Never"),
		"lib/objstore/proto/a_pb.rb": "no file loads it",
	} {
		source[file] = &fstest.MapFile{Data: []byte(text)}
	}
	lines, err := SDKAPI(source, "ruby")
	if err != nil {
		t.Fatal(err)
	}
	const want = "M module; One class; One.call method; Path class; Two class"
	if got := strings.Join(lines, "; "); got != want {
		t.Errorf("the lines are %q, want %q", got, want)
	}
}

// TestRubyValues reads the contents of constants and the defaults of parameters.
func TestRubyValues(t *testing.T) {
	for _, tc := range []struct{ name, source, want, unreadable string }{
		{"symbols", "A = %i[b c-d].freeze # x", "A constant; A entry :b; A entry :c-d", ""},
		{"words on two lines", "A = %w[\n  b\n  c\n]", `A constant; A entry "b"; A entry "c"`, ""},
		{"list", "A = [:b, 'c', \"d\", -1, nil].freeze", `A constant; A entry "c"; A entry "d"; A entry -1; A entry :b; A entry nil`, ""},
		{"table", "A = { b: 1, 'c' => :d }", `A constant; A entry "c" => :d; A entry b: 1`, ""},
		{"empty list", "A = []", "A constant", ""},
		{"number", "A = 1.5", "A constant; A value 1.5", ""},
		{"text", "A = 'b'.freeze", `A constant; A value "b"`, ""},
		{"name of a constant", "A = B::C", "A constant; A value B::C", ""},
		{"version", "module ObjectStore\n  VERSION = '1'\nend", "ObjectStore module; ObjectStore.VERSION constant", ""},
		{"list with a condition", "A = [1] if b", "", "a constant"},
		{"list and another", "A = %i[b] + C", "", "a constant"},
		{"call", "A = b(1)", "", "a constant"},
		{"method of a list", "A = [1].map(&:to_s)", "", "a constant"},
		{"text with a value", "A = [\"b#{c}\"]", "", "a constant"},
		{"words with a comment", "A = %w[\n  b # c\n]", "", "a constant"},
		{"defaults", "def a(b = {}, c: \"d\", e: C::D)\nend", `a method; a.1 default {}; a.1 parameter b; a.c: default "d"; a.c: keyword-parameter; a.e: default C::D; a.e: keyword-parameter`, ""},
		{"default from a method", "def a(b: c)\nend", "", "a default"},
		{"default from another parameter", "def a(b, c = b)\nend", "", "a default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, err := SDKAPI(fstest.MapFS{rubyEntry: {Data: []byte(tc.source + "\n")}}, "ruby")
			if tc.unreadable != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.unreadable)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(lines, "; "); got != tc.want {
				t.Errorf("the lines are %q, want %q", got, tc.want)
			}
		})
	}
}

// TestPythonExportTargets follows an export of the package to its declaration.
func TestPythonExportTargets(t *testing.T) {
	for _, tc := range []struct {
		name, export string
		// modules holds the other sources of the package by their path.
		modules map[string]string
		// want holds the line of the export, or the text of the error.
		want string
	}{
		{"class", "from objstore.a import A", map[string]string{"a.py": "class A:\n    A = 1\n"}, "A export objstore.a.A"},
		{"function", "from objstore.a import f", map[string]string{"a.py": "async def f(): pass\n"}, "f export objstore.a.f"},
		{"constant", "from objstore.a import X", map[string]string{"a.py": "X: int = 1\n"}, "X export objstore.a.X"},
		{"renamed", "from objstore.a import A as B", map[string]string{"a.py": "class A: pass\nclass B: pass\n"}, "B export objstore.a.A"},
		{
			"through another module", "from objstore.a import B",
			map[string]string{"a.py": "\"\"\"Text.\"\"\"\nfrom objstore.b import (\n    A as B,\n    C,\n)\n", "b.py": "class A: pass\n"}, "B export objstore.b.A",
		},
		{
			"through a directory with relative imports", "from .a import A",
			map[string]string{"a/__init__.py": "from .b import A\n", "a/b.py": "from ..c import A\n", "c.py": "class A: pass\n"}, "A export objstore.c.A",
		},
		{
			"two branches", "from objstore.a import A",
			map[string]string{"a.py": "try:\n    from fast import A\nexcept ImportError:\n    A = None\n"}, "A export fast.A or objstore.a.A",
		},
		{"module", "from . import a", map[string]string{"a.py": "X = 1\n"}, "a export objstore.a"},
		{"another package", "from typing import Any", nil, "Any export typing.Any"},
		{"local name of a function", "from objstore.a import A", map[string]string{"a.py": "def f():\n    A = 1\n"}, "does not declare A"},
		{"missing module", "from objstore.a import A", nil, "file does not exist"},
		{
			"circle", "from objstore.a import A",
			map[string]string{"a.py": "from objstore.b import A\n", "b.py": "from objstore.a import A\n"}, "leads back to itself",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := fstest.MapFS{"objstore/__init__.py": {Data: []byte(tc.export + "\n")}}
			for file, text := range tc.modules {
				source["objstore/"+file] = &fstest.MapFile{Data: []byte(text)}
			}
			lines, err := SDKAPI(source, "python")
			if !strings.Contains(tc.want, " export ") {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.want)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(lines, tc.want) {
				t.Errorf("the lines are %q, want %q", lines, tc.want)
			}
		})
	}
}

// TestCSharpConstructors reads the constructor that C# supplies when a type
// declares none.
func TestCSharpConstructors(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		// want holds the lines of the constructors.
		want string
	}{
		{"class", "public class A { }", "A.new() constructor"},
		{"sealed class", "public sealed class A { public int X; }", "A.new() constructor"},
		{"generic class", "public class A<T> { }", "A<T>.new() constructor"},
		{"nested class", "public class A { private A() { } public class B { } }", "A.B.new() constructor"},
		{"abstract class", "public abstract class A { }", "A.new() protected-constructor"},
		{"static class", "public static class A { }", ""},
		{"interface", "public interface A { }", ""},
		{"enum", "public enum A { X }", ""},
		{"declared without parameters", "public class A { public A() { } }", "A.new() constructor"},
		{"declared with a parameter", "public class A { public A(int x) { } }", "A.new(int) constructor; A.new(int).1 required-parameter x"},
		{"declared private", "public class A { private A() { } }", ""},
		{"declared internal", "public class A { internal A(int x) { } }", ""},
		{"static constructor", "public class A { static A() { } }", "A.new() constructor"},
		{"struct", "public struct A { }", "A.new() constructor"},
		{"struct with a constructor", "public struct A { public A(int x) { } }", "A.new() constructor; A.new(int) constructor; A.new(int).1 required-parameter x"},
		{"struct with its own constructor", "public struct A { public A() { } }", "A.new() constructor"},
		{"parts", "public partial class A { }\npublic partial class A { public A(int x) { } }", "A.new(int) constructor; A.new(int).1 required-parameter x"},
		{"parts of an abstract class", "public abstract partial class A { }\npublic partial class A { }", "A.new() protected-constructor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, err := SDKAPI(fstest.MapFS{sdkEntry["csharp"]: {Data: []byte(tc.source)}}, "csharp")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, line := range lines {
				if strings.Contains(line, ".new(") {
					got = append(got, line)
				}
			}
			if text := strings.Join(got, "; "); text != tc.want {
				t.Errorf("the constructors are %q, want %q", text, tc.want)
			}
		})
	}
}

// TestCSharpOverridable reads whether a derived type can override a member.
func TestCSharpOverridable(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"plain", "public class A { public int M() => 1; public int P { get; } public int F; }", ""},
		{"virtual method", "public class A { public virtual int M(int x) => 1; }", "A.M(int) overridable"},
		{"virtual property", "public class A { protected virtual int P { get; set; } }", "A.P overridable"},
		{"virtual property with a body", "public class A { public virtual int P => 1; }", "A.P overridable"},
		{"override", "public class A : B { public override int M() => 1; }", "A.M() overridable"},
		{"sealed override", "public class A : B { public sealed override int M() => 1; }", ""},
		{"sealed override, another order", "public class A : B { public override sealed int M() => 1; }", ""},
		{"abstract", "public abstract class A { public abstract int M(); }", "A.M() overridable"},
		{"not public", "public class A { internal virtual int M() => 1; private protected virtual int N() => 1; }", ""},
		{"sealed class", "public sealed class A : B { public override int M() => 1; }", ""},
		{"class sealed by another part", "public partial class A : B { public override int M() => 1; }\npublic sealed partial class A { }", ""},
		{"nested in a sealed class", "public sealed class A { public class B { public virtual int M() => 1; } }", "A.B.M() overridable"},
		{"struct", "public struct A { public override string ToString() => null; }", ""},
		{
			"interface", "public interface A { int M(); int N() => 1; int P { get; } sealed int O() => 1; static int S() => 1; static abstract int T(); }",
			"A.M() overridable; A.N() overridable; A.P overridable; A.T() overridable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, err := SDKAPI(fstest.MapFS{sdkEntry["csharp"]: {Data: []byte(tc.source)}}, "csharp")
			if err != nil {
				t.Fatal(err)
			}
			got := slices.DeleteFunc(lines, func(line string) bool { return kindOf(line) != "overridable" })
			if text := strings.Join(got, "; "); text != tc.want {
				t.Errorf("the members are %q, want %q", text, tc.want)
			}
		})
	}
}

// TestRustAsyncTrait reads whether the futures of a trait are Send.
func TestRustAsyncTrait(t *testing.T) {
	for _, tc := range []struct{ name, attribute, want string }{
		{"none", "", "A trait : Sync"},
		{"Send", "#[async_trait]", "A trait #[async_trait] : Sync"},
		{"not Send", "#[async_trait(?Send)]", "A trait #[async_trait(?Send)] : Sync"},
		{"spaces", "#[async_trait( ? Send )]", "A trait #[async_trait(?Send)] : Sync"},
		{"path", "#[async_trait::async_trait(?Send)]", "A trait #[async_trait(?Send)] : Sync"},
		{"path from the root", "#[::async_trait::async_trait]", "A trait #[async_trait] : Sync"},
		{"after another attribute", "#[doc = \"text\"]\n#[async_trait]", "A trait #[async_trait] : Sync"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := tc.attribute + "\npub trait A: Sync { async fn f(&self); }\n"
			lines, err := SDKAPI(fstest.MapFS{sdkEntry["rust"]: {Data: []byte(source)}}, "rust")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(lines, tc.want) {
				t.Errorf("the lines are %q, want %q", lines, tc.want)
			}
		})
	}
}

// TestRustConditionalAttributes reads an item with conditional attributes that
// leave its API as it is.
// TestRustTestOnlyMembers compares a source that has members only in a test
// build with the same source without them, which is what a release build has.
func TestRustTestOnlyMembers(t *testing.T) {
	for _, tc := range []struct{ name, source, released string }{
		{"variant", "pub enum A { B, #[cfg(test)] C, D }", "pub enum A { B, D }"},
		{"variant with another attribute", "pub enum A { B, #[doc = \"x\"] #[cfg(test)] C(#[from] u8) }", "pub enum A { B }"},
		{"value of a variant", "pub enum A { B(#[cfg(test)] #[from] u8, u16), C { #[cfg(test)] d: u8, e: u8 } }", "pub enum A { B(u16), C { e: u8 } }"},
		{"field", "pub struct A { pub b: u8, #[cfg(test)] pub c: u8 }", "pub struct A { pub b: u8 }"},
		{"private field", "pub struct A { pub b: u8, #[cfg(test)] c: u8 }", "pub struct A { pub b: u8 }"},
		{"field with a conversion", "pub struct A { b: u8, #[cfg(test)] #[from] c: u8 }", "pub struct A { b: u8 }"},
		{"field before another in a tuple", "pub struct A(#[cfg(test)] pub u8, pub u16);", "pub struct A(pub u16);"},
		{"trait method", "pub trait A { fn b(&self); #[cfg(test)] fn c(&self, d: u8); }", "pub trait A { fn b(&self); }"},
		{"trait method with a body", "pub trait A { fn b(&self); #[cfg(test)] fn c(&self) {} }", "pub trait A { fn b(&self); }"},
		{"method in the file of a module", "pub struct A;\n#[cfg(test)]\nmod b;", "pub struct A;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(source string) string {
				lines, err := SDKAPI(fstest.MapFS{
					sdkEntry["rust"]: {Data: []byte(source + "\n")},
					"src/b.rs":       {Data: []byte("impl A { pub fn helper(&self) {} }\n")},
				}, "rust")
				if err != nil {
					t.Fatal(err)
				}
				return strings.Join(lines, "; ")
			}
			if got, want := read(tc.source), read(tc.released); got != want {
				t.Errorf("the lines are %q, want %q", got, want)
			}
		})
	}
}

func TestRustConditionalAttributes(t *testing.T) {
	const source = "#![cfg_attr(docsrs, feature(doc_cfg))]\n" +
		"#[cfg_attr(all(unix, docsrs), doc = \"a, b\", doc(cfg(unix)), allow(dead_code),)]\npub struct A;\n"
	lines, err := SDKAPI(fstest.MapFS{sdkEntry["rust"]: {Data: []byte(source)}}, "rust")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lines, "A struct") {
		t.Errorf("the lines are %q", lines)
	}
}

// TestTypeScriptLocalExports refuses a changed declaration that a module
// exports by a list of names.
func TestTypeScriptLocalExports(t *testing.T) {
	for _, tc := range []struct{ name, old, current string }{
		{"function", "function a(x?: string): void {}\nexport { a as b };", "function a(x: string): void {}\nexport { a as b };"},
		{"class", "class A { go(): void {} }\nexport { A };", "class A { }\nexport { A };"},
		{"interface", "interface I { a?: string }\nexport { I };", "interface I { a: string }\nexport { I };"},
		{"other declaration", "function a(): void {}\nfunction b(x: string): void {}\nexport { a as c };", "function a(): void {}\nfunction b(x: string): void {}\nexport { b as c };"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(source string) []string {
				lines, err := typescriptLines(source+"\n", nil)
				if err != nil {
					t.Fatal(err)
				}
				return lines
			}
			if diff := CompareLines(read(tc.old), read(tc.current)); !diff.Incompatible() {
				t.Errorf("the change is not refused:\n%s", diff)
			}
		})
	}
}

// TestTypeScriptImportedExports follows a name that a module imports and
// exports to its declaration.
func TestTypeScriptImportedExports(t *testing.T) {
	const (
		typeOnly = "c function void; c.1 required-parameter x: string; package name @a/b; package runtime node any; package types-format cjs"
		value    = "c function void; c value-export import; c value-export require; c value-export types; c.1 required-parameter x: string; package name @a/b; package runtime node any; package types-format cjs"
	)
	for _, tc := range []struct{ name, source, want string }{
		{"name", "import { c } from './b';\nexport { c };\n", value},
		{"renamed import", "import { c as d } from './b';\nexport { d as c };\n", value},
		{"export before the import", "export { c };\nimport { c } from './b';\n", value},
		{"export from", "export { c } from './b';\n", value},
		{"export of everything", "export * from './b';\n", value},
		{"type import", "import type { c } from './b';\nexport { c };\n", typeOnly},
		{"type in the import list", "import { type c } from './b';\nexport { c };\n", typeOnly},
		{"type in the export list", "import { c } from './b';\nexport { type c };\n", typeOnly},
		{"type export", "import { c } from './b';\nexport type { c };\n", typeOnly},
		{"type export of a declaration", "function c(x: string): void {}\nexport type { c };\n", typeOnly},
		{"type export from", "export type { c } from './b';\n", typeOnly},
		{"type in the list of an export from", "export { type c as c } from './b';\n", typeOnly},
		{"type export of everything", "export type * from './b';\n", typeOnly},
		{"type export in another module", "export { c } from './d';\n", typeOnly},
		{"type export before an export of everything", "export type { c } from './b';\nexport * from './b';\n", typeOnly},
		{"declared function", "export declare function c(x: string): void;\n", typeOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, err := typescriptLines(tc.source, map[string]string{
				"src/b.ts": "export function c(x: string): void {}\n",
				"src/d.ts": "export type { c } from './b';\n",
			})
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if got := strings.Join(lines, "; "); got != want {
				t.Errorf("the lines are %q, want %q", got, want)
			}
		})
	}
}

// TestTypeScriptImports changes what a name in a public type stands for, while
// the name itself stays.
func TestTypeScriptImports(t *testing.T) {
	t.Parallel()
	const (
		config = "import { C } from './b';\n"
		other  = "import { D as C } from './b';\n"
		class  = "export class A { constructor(c: C) {} }\n"
		same   = "" // the change is none for a caller
	)
	read := func(t *testing.T, source string) ([]string, error) {
		t.Helper()
		return typescriptLines("export { C } from './b';\nexport * from './a';\n", map[string]string{
			"src/a.ts": source,
			"src/b.ts": "export interface C { a: string }\nexport interface D { a: string; b: string }\nexport type { C as E } from './c';\nexport * from './d';\n",
			"src/c.ts": "import { C } from './b';\nexport { C };\n",
			"src/d.ts": "export * from './b';\nexport interface F { a: string }\n",
		})
	}
	for _, tc := range []struct{ name, old, current, want string }{
		{"parameter of a constructor", config + class, other + class, "A.constructor.1 required-parameter c: package.C"},
		{"declaration instead of an import", config + class, "interface C { a: string; b: string }\n" + class, "A.constructor.1 required-parameter c: package.C"},
		{"import instead of a declaration", "interface C { a: string }\n" + class, config + class, "A.constructor.1 required-parameter c: ./src/a.C"},
		{"import instead of a built-in type", "export let x: C;", "import { C } from 'm';\nexport let x: C;", "x constant C"},
		{"another package", "import { X } from 'm';\nexport let x: X[];", "import { X } from 'n';\nexport let x: X[];", "x constant m.X[]"},
		{"whole package", "import * as m from 'm';\nexport let x: m.X;", "import * as m from 'n';\nexport let x: m.X;", "x constant m.X"},
		{"default of a package", "import X, { Y } from 'm';\nexport let x: X | Y;", "import X, { Y } from 'n';\nexport let x: X | Y;", "x constant m.default | m.Y"},
		{"result", config + "export function f(): Promise<C> {}", other + "export function f(): Promise<C> {}", "f function Promise<package.C>"},
		{"field of an interface", config + "export interface I { c?: C }", other + "export interface I { c?: C }", "I.c field optional package.C"},
		{"index", config + "export interface I { [k: string]: C; }", other + "export interface I { [k: string]: C; }", "I.[] index [k: string]: package.C"},
		{"type", config + "export type T = { C: C; D(C: C): void };", other + "export type T = { C: C; D(C: C): void };", "T type = {C: package.C; D(C: package.C): void}"},
		{"conditional type", config + "export type T<X> = X extends string ? C : X;", other + "export type T<X> = X extends string ? C : X;", "T type <X> = X extends string? package.C: X"},
		{"bound of a parameter", config + "export function f<X extends C>(x: X): void {}", other + "export function f<X extends C>(x: X): void {}", "f function <X extends package.C> void"},
		{"module as a whole", config + "export let x: C;", "import * as b from './b';\nexport let x: b.C;", same},
		{"another name for the import", config + "export let x: C;", "import { C as X } from './b';\nexport let x: X;", same},
		{"import through another module", config + "export let x: C;", "import { E as C } from './b';\nexport let x: C;", same},
		{"another file for the declaration", "import { F } from './b';\nexport let x: F;\nexport { F };", "interface F { a: string }\nexport let x: F;\nexport { F };", same},
		{"type of a private field", config + "export class A { private c: C; #d: C; }", other + "export class A { private c: C; #d: C; }", same},
		{"module that only runs", config + "export let x: C;", "import './b';\n" + config + "export let x: C;", same},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old, err := read(t, tc.old+"\n")
			if err != nil {
				t.Fatal(err)
			}
			current, err := read(t, tc.current+"\n")
			if err != nil {
				t.Fatal(err)
			}
			diff := CompareLines(old, current)
			if tc.want == same && !diff.Empty() || tc.want != same && !slices.Contains(slices.Concat(diff.Removed, diff.Changed), tc.want) {
				t.Errorf("the change must refuse %q:\n%s\n%s", tc.want, diff, strings.Join(old, "\n"))
			}
		})
	}
	for _, tc := range []struct{ source, want string }{
		{"import { X } from './b';\nexport let x: X;", `"X" is imported from src/b.ts, which does not export it`},
		{"import * as b from './b';\nexport let x: b.X;", `src/b.ts does not export "X"`},
		{"import { X } from './e';\nexport let x: X;", "src/e.ts: file does not exist"},
		{"import x = require('m');", "an import"},
	} {
		_, err := read(t, tc.source+"\n")
		wantErr(t, err, tc.want)
	}
}

// TestTypeScriptEntryPoints changes only the package.json of the SDK.
func TestTypeScriptEntryPoints(t *testing.T) {
	const (
		name    = `"name": "@go-objstore/client"`
		types   = `"types": "./dist/cjs/index.d.ts"`
		imports = `"import": "./dist/esm/index.js"`
		require = `"require": "./dist/cjs/index.js"`
	)
	manifest := string(sdkWith(t, "typescript", typescriptManifest, "", "")[typescriptManifest].Data)
	for _, tc := range []struct {
		name string
		// changes holds each old text and the new one.
		changes []string
		// refused holds a line that the change takes away, unreadable the text
		// of an error. Without both, the change leaves the API as it is.
		refused, unreadable string
	}{
		{"import and module", []string{imports, `"import": "./dist/esm/types.js"`, `"dist/esm/index.js"`, `"dist/esm/types.js"`}, "RestClient value-export import", ""},
		{"require and main", []string{require, `"require": "./dist/cjs/types.js"`, `"dist/cjs/index.js"`, `"dist/cjs/types.js"`}, "RestClient value-export require", ""},
		{"types", []string{types, `"types": "./dist/cjs/errors.d.ts"`, `"dist/cjs/index.d.ts"`, `"dist/cjs/errors.d.ts"`}, "RestClient class", ""},
		{"types of the other build", []string{types, `"types": "./dist/esm/index.d.ts"`}, "", "without its extension"},
		{"types of the other build for old compilers", []string{`"dist/cjs/index.d.ts"`, `"dist/esm/index.d.ts"`}, "", ""},
		{"only import", []string{imports, `"import": "./dist/esm/types.js"`}, "", "the field module leads to src/index.ts"},
		{"only require", []string{require, `"require": "./dist/cjs/types.js"`}, "", "the field main leads to src/index.ts"},
		{"only types", []string{types, `"types": "./dist/cjs/types.d.ts"`}, "", "the field types leads to src/index.ts"},
		{"only main", []string{`"dist/cjs/index.js"`, `"dist/cjs/types.js"`}, "", "the field main leads to src/types.ts"},
		{"only module", []string{`"dist/esm/index.js"`, `"dist/esm/types.js"`}, "", "the field module leads to src/types.ts"},
		{"no import", []string{imports + ",", ""}, "", "the entry point import"},
		{"no module of the package", []string{imports, `"import": "./dist/esm/a.js"`, `"dist/esm/index.js"`, `"dist/esm/a.js"`}, "", "src/a.ts"},
		{"build of the other kind", []string{require, `"require": "./dist/esm/index.js"`}, "", "the entry point require"},
		{"source", []string{types, `"types": "./src/index.ts"`}, "", "the entry point types"},
		{"another condition", []string{imports, `"node": "./dist/esm/types.js", ` + imports}, "", "the field exports"},
		{"another path", []string{`".": {`, `"./a": {}, ".": {`}, "", "the field exports"},
		{"other types for old compilers", []string{`"main":`, `"typesVersions": {"*": {"*": ["a"]}}, "main":`}, "", "typesVersions"},
		{"build that is not published", []string{"\"files\": [\n    \"dist\"", "\"files\": [\n    \"dist/cjs\""}, "", "the field files leaves out"},
		{"no JSON", []string{`"main":`, `main:`}, "", "package.json"},
		{"renamed package", []string{name, `"name": "@go-objstore/sdk"`}, "package name @go-objstore/client", ""},
		{"package in another scope", []string{name, `"name": "client"`}, "package name @go-objstore/client", ""},
		{"no name", []string{name + ",", ""}, "", `the name ""`},
		{"name that npm refuses", []string{name, `"name": "@go-objstore/Client"`}, "", `the name "@go-objstore/Client"`},
		{"package that is not published", []string{name, name + `, "private": true`}, "", "the field private"},
		{"package that says that it is published", []string{name, name + `, "private": false`}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			changed := manifest
			for i := 0; i < len(tc.changes); i += 2 {
				if !strings.Contains(changed, tc.changes[i]) {
					t.Fatalf("package.json does not hold %q", tc.changes[i])
				}
				changed = strings.Replace(changed, tc.changes[i], tc.changes[i+1], 1)
			}
			lines, err := SDKAPI(sdkWith(t, "typescript", typescriptManifest, manifest, changed), "typescript")
			if tc.unreadable != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.unreadable)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			err = LineGuard("API", SDKFile("typescript"), lines).Run("../..", false)
			if tc.refused == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			wantErr(t, err, errIncompatible.Error())
			wantErr(t, err, tc.refused)
		})
	}
}

// TestTypeScriptBuild changes how the SDK is built. The guard must refuse each
// build that leaves out a file that the package.json names, and each one that
// it cannot read.
func TestTypeScriptBuild(t *testing.T) {
	const (
		declared  = `"declaration": true`
		mapped    = `"declarationMap": true`
		extends   = `"extends": "./tsconfig.json",`
		options   = `"compilerOptions": {`
		include   = `"include": ["src/**/*"]`
		exclude   = `"exclude": ["node_modules", "dist", "tests"]`
		build     = "tsc -p tsconfig.cjs.json"
		noTypes   = `the entry point types is "./dist/cjs/index.d.ts", which no compiler settings`
		noRequire = `the entry point require is "./dist/cjs/index.js", which no compiler settings`
		noImport  = `the entry point import is "./dist/esm/index.js", which no compiler settings`
	)
	for _, tc := range []struct {
		name, file, old, text string
		// unreadable holds a text of the error. Without it, the change leaves
		// the API as it is.
		unreadable string
	}{
		{"no declarations for require", typescriptForRequire, declared, `"declaration": false, "declarationMap": false`, noTypes},
		{"declaration without a value", typescriptForRequire, declared, `"declaration": null`, noTypes},
		{"declarations from the shared settings", typescriptForRequire, declared, `"sourceMap": true`, ""},
		{"no output", typescriptForRequire, declared, `"noEmit": true`, noTypes},
		{"no output in the shared settings", typescriptShared, mapped, `"noEmit": true`, noTypes},
		{"declarations in another directory", typescriptForRequire, declared, `"declaration": true, "declarationDir": "./dist/types"`, noTypes},
		{"declarations in the same directory", typescriptForRequire, declared, `"declaration": true, "declarationDir": "dist/cjs"`, ""},
		{"only declarations for require", typescriptForRequire, declared, `"declaration": true, "emitDeclarationOnly": true`, noRequire},
		{"only declarations for import", typescriptForImport, declared, `"declaration": true, "emitDeclarationOnly": true`, noImport},
		{"another directory", typescriptForRequire, `"./dist/cjs"`, `"./dist/node"`, noTypes},
		{"no directory", typescriptForRequire, `"./dist/cjs"`, `null`, noTypes},
		{"another root", typescriptShared, `"./src"`, `"."`, noTypes},
		{"root outside", typescriptShared, `"./src"`, `"../src"`, noTypes},
		{"no root", typescriptShared, `"rootDir": "./src",`, "", "rootDir is missing"},
		{"excluded module", typescriptForRequire, exclude, `"exclude": ["src/index.ts"]`, noTypes},
		{"excluded directory", typescriptForRequire, exclude, `"exclude": ["./src/"]`, noTypes},
		{"excluded name", typescriptForRequire, exclude, `"exclude": ["**/*.ts"]`, noTypes},
		{"excluded pattern", typescriptForRequire, exclude, `"exclude": ["src/i*"]`, `exclude "src/i*"`},
		{"exclusions of the shared settings", typescriptForRequire, include + ",\n  " + exclude, include, ""},
		{"other modules", typescriptForRequire, include, `"include": ["src/clients/**/*"]`, "src/clients/**/*"},
		{"no shared settings", typescriptForRequire, extends, "", "rootDir is missing"},
		{"settings of a package", typescriptForRequire, extends, `"extends": "@tsconfig/node18",`, `the path "@tsconfig/node18"`},
		{"two shared settings", typescriptForRequire, extends, `"extends": ["./tsconfig.json"],`, "extends: json"},
		{"settings that extend themselves", typescriptForRequire, extends, `"extends": "./tsconfig.cjs.json",`, "extend themselves"},
		{"settings that are missing", typescriptForRequire, extends, `"extends": "./base.json",`, "base.json"},
		{"another option", typescriptForRequire, options, options + `"stripInternal": true, `, "the compiler option stripInternal"},
		{"option in other letters", typescriptForRequire, declared, `"Declaration": true`, "the compiler option Declaration"},
		{"option of another type", typescriptForRequire, declared, `"declaration": "true"`, "declaration: json"},
		{"another setting", typescriptForRequire, extends, extends + ` "files": ["src/types.ts"],`, "the compiler setting files"},
		{"no JSON", typescriptForRequire, options, "// text\n" + options, "the compiler settings: invalid character"},
		{"no build for require", typescriptManifest, build + " && ", "", noTypes},
		{"no build", typescriptManifest, `"build":`, `"compile":`, `the command ""`},
		{"build with an argument", typescriptManifest, build, build + " --declaration false", "--declaration false"},
		{"build with other settings", typescriptManifest, build, "tsc -p ../tsconfig.json", `the path "../tsconfig.json"`},
		{"files that are removed", typescriptManifest, "node scripts/fix-esm.cjs", "npm run clean:dist", `the command "npm run clean:dist"`},
		{"step after the build", typescriptManifest, `"build":`, `"postbuild": "rm dist/cjs/index.d.ts", "build":`, "the script postbuild"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, "typescript", tc.file, tc.old, tc.text), "typescript")
			if tc.unreadable != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.unreadable)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := LineGuard("API", SDKFile("typescript"), lines).Run("../..", false); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("no declarations for import", func(t *testing.T) {
		t.Parallel()
		source := typescriptSource(strings.ReplaceAll(typescriptPublished, "dist/cjs/index.d.ts", "dist/esm/index.d.ts"),
			map[string]string{sdkEntry["typescript"]: "export interface A { b: string }\n"})
		if _, err := SDKAPI(source, "typescript"); err != nil {
			t.Fatal(err)
		}
		settings := source[typescriptForImport]
		settings.Data = []byte(strings.Replace(string(settings.Data), declared, `"declaration": false`, 1))
		_, err := SDKAPI(source, "typescript")
		wantErr(t, err, `the entry point types is "./dist/esm/index.d.ts", which no compiler settings`)
	})
}

// TestTypeScriptModuleFormat changes the module format of a build. A file that
// package.json names for require must be CommonJS, and one that it names for
// import must be an ES module.
func TestTypeScriptModuleFormat(t *testing.T) {
	const (
		common     = `"module": "commonjs"`
		modern     = `"module": "ES2020"`
		main       = `"main":`
		esm        = "tsc -p tsconfig.esm.json"
		fix        = " && node scripts/fix-esm.cjs"
		noRequire  = `the entry point require is "./dist/cjs/index.js", which tsconfig.cjs.json writes in the format module`
		noImport   = `the entry point import is "./dist/esm/index.js", which tsconfig.esm.json writes in the format commonjs`
		loadImport = `the entry point import is "./dist/esm/index.js", which Node.js loads in the format commonjs`
	)
	for _, tc := range []struct {
		name, file, old, text string
		// unreadable holds a text of the error. Without it, the change leaves
		// the API as it is.
		unreadable string
	}{
		{"ES modules for require", typescriptForRequire, common, `"module": "ES2020"`, noRequire},
		{"newest ES modules for require", typescriptForRequire, common, `"module": "ESNext"`, noRequire},
		{"CommonJS for import", typescriptForImport, modern, `"module": "CommonJS"`, noImport},
		{"shared CommonJS for import", typescriptForImport, modern, `"sourceMap": true`, noImport},
		{"shared CommonJS for require", typescriptForRequire, common, `"sourceMap": true`, ""},
		{"other ES modules for import", typescriptForImport, modern, `"module": "es2022"`, ""},
		{"format of the package for import", typescriptForImport, modern, `"module": "node16"`, noImport},
		{"format of the package for require", typescriptForRequire, common, `"module": "NodeNext"`, ""},
		{"no format", typescriptForRequire, common, `"module": null`, "the compiler option module is missing"},
		{"another format", typescriptForRequire, common, `"module": "umd"`, `the value "umd" of the compiler option module`},
		{"package of ES modules", typescriptManifest, main, `"type": "module", "main":`, ""},
		{"package of CommonJS", typescriptManifest, main, `"type": "commonjs", "main":`, ""},
		{"package of another type", typescriptManifest, main, `"type": "esm", "main":`, `the type "esm" of the package`},
		{"builds without their format", typescriptManifest, fix, "", loadImport},
		{"compiler after the format", typescriptManifest, esm + fix, "node scripts/fix-esm.cjs && " + esm, `the command "tsc -p tsconfig.esm.json"`},
		{"both builds in one directory", typescriptForImport, "./dist/esm", "./dist/cjs", `the entry point import is`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := SDKAPI(sdkWith(t, "typescript", tc.file, tc.old, tc.text), "typescript")
			if tc.unreadable != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.unreadable)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := LineGuard("API", SDKFile("typescript"), lines).Run("../..", false); err != nil {
				t.Error(err)
			}
		})
	}
	typed := strings.Replace(typescriptPublished, main, `"type": "module", "main":`, 1)
	for _, tc := range []struct{ name, manifest, file, old, text, unreadable string }{
		{"package of ES modules decides for require", typed, typescriptForRequire, "commonjs", "node16", noRequire},
		{"package of ES modules decides for import", typed, typescriptForImport, "es2020", "node16", ""},
		{
			"package of ES modules without the format of require", strings.Replace(typed, fix, "", 1), typescriptForImport, "", "",
			`the entry point require is "./dist/cjs/index.js", which Node.js loads in the format module`,
		},
		{
			"build that replaces another", strings.Replace(typescriptPublished, fix, " && tsc -p last.json"+fix, 1),
			"last.json", "", `{"extends": "./tsconfig.cjs.json", "compilerOptions": {"module": "es2020"}}`,
			`the entry point require is "./dist/cjs/index.js", which last.json writes in the format module`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := typescriptSource(tc.manifest, map[string]string{sdkEntry["typescript"]: "export interface A { b: string }\n"})
			if source[tc.file] == nil {
				source[tc.file] = &fstest.MapFile{}
			}
			source[tc.file].Data = []byte(strings.Replace(string(source[tc.file].Data), tc.old, tc.text, 1))
			_, err := SDKAPI(source, "typescript")
			if tc.unreadable == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			wantErr(t, err, errSDKSourceForm.Error())
			wantErr(t, err, tc.unreadable)
		})
	}
}

// TestTypeScriptParameterProperties changes the parameter of a constructor that
// is a field as well.
// TestTypeScriptOptionalMethods changes whether a method can be missing. A
// caller can no longer call a method that becomes optional without a check, and
// an implementer has to supply one that is no longer optional.
func TestTypeScriptOptionalMethods(t *testing.T) {
	for _, tc := range []struct{ name, old, current, refused string }{
		{"method of an interface", "interface A { m(): void }", "interface A { m?(): void }", "A.m required-method void"},
		{"method with a type parameter", "interface A { m<T>(): T }", "interface A { m?<T>(): T }", "A.m required-method <T> T"},
		{"method of a class", "class A { m(): void {} }", "class A { m?(): void; }", "A.m method void"},
		{"no longer optional", "interface A { m?(): void }", "interface A { m(): void }", "A.m method optional void"},
		{"added", "interface A { }", "interface A { m?(): void }", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(declaration string) []string {
				lines, err := typescriptLines("export "+declaration+"\n", nil)
				if err != nil {
					t.Fatal(err)
				}
				return lines
			}
			diff := CompareLines(read(tc.old), read(tc.current))
			if tc.refused == "" && diff.Incompatible() || tc.refused != "" && !slices.Contains(diff.Removed, tc.refused) {
				t.Errorf("the change must refuse %q:\n%s", tc.refused, diff)
			}
		})
	}
}

// TestTypeScriptAbstractMembers adds a member to an exported class and updates
// the baseline of a frozen version. A subclass that a user has must implement
// an abstract member, so the update refuses one on a class that the baseline
// has, and only there.
func TestTypeScriptAbstractMembers(t *testing.T) {
	t.Parallel()
	const old = "abstract class A { run(): void {} abstract stop(): void; }"
	member := func(source string) string { return strings.Replace(old, "run()", source+" run()", 1) }
	for _, tc := range []struct{ name, current, refused string }{
		{"method", member("abstract m(x: string): void;"), "A.m required-abstract-method void"},
		{"optional method", member("abstract m?(): void;"), "A.m required-abstract-method optional void"},
		{"protected method", member("protected abstract m(): void;"), "A.m required-protected-abstract-method void"},
		{"property", member("abstract p: string;"), "A.p required-abstract-field string"},
		{"optional property", member("abstract p?: string;"), "A.p required-abstract-field optional string"},
		{"read-only property", member("abstract readonly p: string;"), "A.p required-abstract-readonly-field string"},
		{"getter", member("abstract get v(): string;"), "A.v required-abstract-getter string"},
		{"setter", member("abstract set v(x: string);"), "A.v required-abstract-setter"},
		{"no change", old, ""},
		{"method with a body", member("m(): void {}"), ""},
		{"property with a value", member("p: string = 'x';"), ""},
		{"abstract member of a new class", old + "\nexport abstract class B { abstract m(): void; abstract p: string; abstract get v(): string; }", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := func(declaration string) []string {
				lines, err := typescriptLines("export "+declaration+"\n", nil)
				if err != nil {
					t.Fatal(err)
				}
				return lines
			}
			committed := []byte(strings.Join(read(old), "\n") + "\n")
			guard := LineGuard("TypeScript SDK", SDKFile("typescript"), read(tc.current))
			err := guard.Run(guardTree(t, "1.0.0", guard.File, committed), true)
			if tc.refused == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, errIncompatible) {
				t.Fatalf("got %v, want %v", err, errIncompatible)
			}
			wantErr(t, err, "+ added and required:      "+tc.refused+"\n")
		})
	}
}

// TestTypeScriptEnumNumbers changes the number of an enum member that the
// source does not write out.
func TestTypeScriptEnumNumbers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, old, current, refused string }{
		{"member before the others", "X, Y", "W, X, Y", "E.X value = 0"},
		{"another order", "X, Y", "Y, X", "E.X value = 0"},
		{"first number", "X = 1, Y", "X = 2, Y", "E.Y value = 2"},
		{"member after the others", "X, Y", "X, Y, Z", ""},
		{"number written out", "X, Y = 0x5, Z", "X = 0, Y = 5, Z = 6,", ""},
		{"number after a text", "X = 'x', Y = -1, Z", "Z = 0, Y = -1, X = 'x'", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := func(members string) []string {
				lines, err := typescriptLines("export enum E { "+members+" }\n", nil)
				if err != nil {
					t.Fatal(err)
				}
				return lines
			}
			diff := CompareLines(read(tc.old), read(tc.current))
			if tc.refused == "" && diff.Incompatible() || tc.refused != "" && !slices.Contains(diff.Removed, tc.refused) {
				t.Errorf("the change must refuse %q:\n%s", tc.refused, diff)
			}
		})
	}
	for _, members := range []string{"X = 'x', Y", "X = 1 << 2", "X = 'a'.length", "X = 'a' + 'b'", "X = Z", "X = `a`", "X ="} {
		if lines, err := typescriptLines("export enum E { "+members+" }\n", nil); err == nil {
			t.Errorf("%q must be refused, got %q", members, lines)
		}
	}
}

func TestTypeScriptParameterProperties(t *testing.T) {
	for _, tc := range []struct{ name, old, current, refused string }{
		{"readonly", "public a: string", "public readonly a: string", "A.a field string"},
		{"readonly protected", "protected a: string", "protected readonly a: string", "A.a protected-field string"},
		{"protected", "public a: string", "protected a: string", "A.a field string"},
		{"private after protected", "protected a: string", "private a: string", "A.a protected-field string"},
		{"no field", "readonly a: string", "a: string", "A.a readonly-field string"},
		{"field without a value", "public a: string", "public a?: string", "A.a field string"},
		{"field with a default", "public a: string", "public a: string = 'x'", ""},
		{"public by default", "readonly a: string", "public override readonly a: string", ""},
		{"readonly private", "private a: string", "private readonly a: string", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(parameter string) []string {
				lines, err := typescriptLines("export class A { constructor("+parameter+") {} }\n", nil)
				if err != nil {
					t.Fatal(err)
				}
				return lines
			}
			diff := CompareLines(read(tc.old), read(tc.current))
			if tc.refused == "" && diff.Incompatible() || tc.refused != "" && !slices.Contains(diff.Removed, tc.refused) {
				t.Errorf("the change must refuse %q:\n%s", tc.refused, diff)
			}
		})
	}
}

// TestTypeScriptRuntimeClasses gives the entry point import a module of its
// own. The types and the entry point require stay with src/index.ts.
func TestTypeScriptRuntimeClasses(t *testing.T) {
	const (
		class = "export class A { go(x?: string): void {} }\n"
		based = "export class B { go(): void {} }\nexport class A extends B {}\n"
	)
	for _, tc := range []struct{ name, types, module, want string }{
		{"same class", class, class, ""},
		{"more members", class, "export class A { go(x?: string, y?: string): void {} stop(): void {} }\n", ""},
		{"other interface", class + "export interface I { a: string }\n", class + "export interface I { b: string }\n", ""},
		{"removed method", class, "export class A {}\n", "A.go method"},
		{"private method", class, "export class A { private go(x?: string): void {} }\n", "A.go method"},
		{"method with another parameter", class, "export class A { go(x?: number): void {} }\n", "A.go.1 parameter x: string"},
		{"method with one more required parameter", class, "export class A { go(x?: string, y: string): void {} }\n", "A.go.2 required-parameter y"},
		{"removed method behind an export list", class, "class C {}\nexport { C as A };\n", "A.go method"},
		{"function for a class", class, "export function A(): void {}\n", "A class"},
		{"removed value of an enum", "export enum E { X = 'x', Y = 'y' }\n", "export enum E { X = 'x' }\n", "E.Y value"},
		{"function with another parameter", "export function f(x: string): void {}\n", "export function f(x: number): void {}\n", "f.1 required-parameter x: string"},
		{"removed method of the base", based, "export class B {}\nexport class A extends B {}\n", "B.go method"},
		{"base that is not exported", based, "class B {}\nexport class A extends B {}\n", "A class extends package.B"},
		{"base that only the types have", based, "export { A } from './index';\n", "A class extends package.B"},
		{"base exported as a type", based, "class B {}\nexport class A extends B {}\nexport type { B };\n", "B.go method"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := strings.ReplaceAll(typescriptPublished, "dist/esm/index.js", "dist/esm/module.js")
			_, err := SDKAPI(typescriptSource(manifest, map[string]string{
				sdkEntry["typescript"]: tc.types,
				"src/module.ts":        tc.module,
			}), "typescript")
			if tc.want == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			wantErr(t, err, errSDKSourceForm.Error())
			wantErr(t, err, "src/module.ts")
			wantErr(t, err, tc.want)
		})
	}
}

// TestSDKUnreadable gives each reader forms that it must refuse, because a
// public name could be in them.
func TestSDKUnreadable(t *testing.T) {
	for _, tc := range []struct{ sdk, source, want string }{
		{"python", "@dataclass\nclass A:\n    x: int\n", "a decorated class"},
		{"python", "class A:\n    @wrapped\n    def f(self): pass\n", "unknown decorator"},
		{"python", "class A(_Base):\n    pass\n", "private base _Base"},
		{"python", "A = namedtuple('A', 'x y')\n", "a type"},
		{"python", "if X:\n    def f(): pass\n", "unknown form"},
		{"python", "for x in y: pass\n", "unknown form"},
		{"python", "class A:\n    x: int = Field(1, alias='y')\n", "a field"},
		{"python", "class A:\n    x: int = Field(1, **LIMITS)\n", "a field"},
		{"python", "class A:\n    x: int = Field(**{'ge': 1})\n", "a field"},
		{"python", "class A:\n    x: int = Field(1, 2)\n", "a field"},
		{"python", "class A:\n    x: int = Field(1) + y\n", "a field"},
		{"python", "class A:\n    x: int = Field(1, ge=LIMIT)\n", "a constraint"},
		{"python", "class A:\n    x: str = pydantic.Field(..., min_length=1)\n", "a type with constraints"},
		{"python", "from pydantic import BaseModel, Field as F\nclass A:\n    x: str = F(...)\n", "an import of Field"},
		{"python", "Key = Annotated[str, Field(min_length=1)]\n", "a type with constraints"},
		{"python", "_Key = pydantic.constr(min_length=1)\nclass A:\n    x: _Key\n", "a type with constraints"},
		{"python", "class A:\n    model_config = CONFIG\n", "a model configuration"},
		{"python", "class A:\n    class Config:\n        extra = 'forbid'\n", "a model configuration"},
		{"python", "class A(BaseModel, extra='forbid'):\n    x: int\n", "a class"},
		{"python", "class A:\n    @field_validator(*NAMES)\n    def _f(cls, v): pass\n", "a validator"},
		{"python", "class A:\n    def __init__(self, a):\n        self.a, self.b = a\n", "a field"},
		{"python", "class A:\n    def __init__(self, a):\n        setattr(self, 'a', a)\n", "a field set by its name"},
		{"python", "def f(a=LIMIT): pass\n", "a default"},
		{"python", "class A:\n    x: int = Field(2 * LIMIT)\n", "a default"},
		{"python", "def f(a,\n", "has no end"},
		{"python", "x = '''a\n", "a string has no end"},
		{"python", "_x = 1\n", "declares no public name"},
		{"ruby", "class A\n  define_method(:x) { 1 }\nend\n", "unknown form"},
		{"ruby", "class A\n    def x\n    end\nend\n", "unknown form"},
		{"ruby", "class A\n  def x\n  end\n", "has no end"},
		{"ruby", "A = Struct.new(:x)\n", "unknown form"},
		{"ruby", "require_relative \"a\"\n", "lib/a.rb"},
		{"ruby", "autoload :A, \"objstore/a\"\n", "unknown form"},
		{"ruby", "class A\n  attr_reader(*NAMES)\nend\n", "unknown form"},
		{"rust", "make_client!(A);\n", "unknown form"},
		{"rust", "#[cfg(feature = \"x\")]\npub fn a() {}\n", "a condition"},
		{"rust", "#[cfg_attr(x, async_trait(?Send))]\npub trait A {}\n", "a condition"},
		{"rust", "#[cfg_attr(windows, non_exhaustive)]\npub enum A { B }\n", "a condition"},
		{"rust", "#[cfg_attr(windows, doc = \"x\", derive(Clone))]\npub struct A;\n", "a condition"},
		{"rust", "#[cfg_attr(all(unix, windows), cfg(test))]\npub struct A;\n", "a condition"},
		{"rust", "#[cfg_attr(unix, cfg_attr(windows, non_exhaustive))]\npub struct A;\n", "a condition"},
		{"rust", "pub enum A { #[cfg_attr(windows, non_exhaustive)] B { c: u8 } }\n", "a condition"},
		{"rust", "#![cfg(test)]\npub struct A;\npub struct B;\n", "a condition"},
		{"rust", "mod a { pub struct B; }\npub use a::B;\n", "not public"},
		{"rust", "pub mod a;\n", "src/a.rs"},
		{"rust", "pub fn a() {\n", "has no end"},
		{"typescript", "export default class A {}\n", "unknown form"},
		{"typescript", "export * from 'package';\n", "from the package"},
		{"typescript", "export { A } from './a';\n", "src/a.ts"},
		{"typescript", "export { B };\n", "no module of the package declares it"},
		{"typescript", "import { B } from 'b';\nexport { B };\n", "no module of the package declares it"},
		{"typescript", "import * as B from './b';\nexport { B };\n", "no module of the package declares it"},
		{"typescript", "import { B } from './b';\nexport { B };\n", "src/b.ts"},
		{"typescript", "class B {}\nexport class A extends B {}\n", "base B, which is not exported"},
		{"typescript", "export const a = { go() {} };\n", "the constant a has no type"},
		{"typescript", "export const a = 1\nexport const b = 2;\n", "without a semicolon"},
		{"csharp", "#if NET\npublic class A { }\n#endif\n", "unknown directive"},
		{"csharp", "public record A(int X);\n", "unknown form"},
		{"csharp", "public class A(int x) { }\n", "unknown form"},
		{"csharp", "public class A { public event X Y; }\n", "unknown form"},
		{"csharp", "public partial class A { }\npartial class A { public A(int x) { } }\n", "a part of a type"},
		{"csharp", "public class A { public int this[int i] { get; } }\n", "unknown form"},
	} {
		lines, err := SDKAPI(typescriptSource(typescriptPublished, map[string]string{sdkEntry[tc.sdk]: tc.source}), tc.sdk)
		if err == nil {
			t.Errorf("%s: %q is read as %q", tc.sdk, tc.source, lines)
			continue
		}
		wantErr(t, err, errSDKSourceForm.Error())
		wantErr(t, err, tc.want)
	}
}

// TestSDKStubsUnreadable gives the readers generated code they cannot read,
// which must not pass as code that offers nothing.
func TestSDKStubsUnreadable(t *testing.T) {
	for _, tc := range []struct{ sdk, file, source, want string }{
		{"python", "objstore/proto/a_pb2.py", "x = 1\n", "no serialized descriptor"},
		{"python", "objstore/proto/a_pb2.py", "p.AddSerializedFile(b'\\n", "cannot be read"},
		{"python", "objstore/proto/a_pb2.py", "p.AddSerializedFile(b'\\q')\n", "cannot be read"},
		{"python", "objstore/proto/a_pb2.py", "p.AddSerializedFile(b'\\xff')\n", "cannot be read"},
		{"python", "objstore/proto/a_pb2_grpc.py", "self.Put = channel.unary_unary(path)\n", "a form the reader does not know"},
		{"ruby", "lib/objstore/proto/a_pb.rb", "x = 1\n", "no serialized descriptor"},
		{"ruby", "lib/objstore/proto/a_services_pb.rb", "rpc :Put, A, B\n", "does not know the RPC"},
		{"ruby", "lib/objstore/proto/a_services_pb.rb", "self.service_name = 'a.S'\nrpc(:Put, A, B)\n", "does not know the RPC"},
	} {
		source := fstest.MapFS{
			sdkEntry[tc.sdk]: {Data: []byte(map[string]string{"python": "def a():\n    pass\n", "ruby": "require_relative \"objstore/proto/" + path.Base(tc.file) + "\"\nclass A\nend\n"}[tc.sdk])},
			tc.file:          {Data: []byte(tc.source)},
		}
		lines, err := SDKAPI(source, tc.sdk)
		if err == nil {
			t.Errorf("%s: %q is read as %q", tc.file, tc.source, lines)
			continue
		}
		wantErr(t, err, errSDKSourceForm.Error())
		wantErr(t, err, tc.want)
	}
}

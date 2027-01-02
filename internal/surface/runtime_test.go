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
	"path/filepath"
	"testing"
	"testing/fstest"
)

// TestRangeForms reads the ranges of each tool. An empty want is a text that
// the guard refuses.
func TestRangeForms(t *testing.T) {
	for name, tc := range map[string]struct {
		form   rangeForm
		ranges map[string]string
	}{
		"gem": {gemRange, map[string]string{
			">= 2.7.0": ">=2.7", ">=2.7": ">=2.7", "> 2.7": ">2.7", "< 4": "<4", "<= 3.3.1": "<=3.3.1",
			"~> 2.7": ">=2.7 <3", "~> 2.7.1": ">=2.7.1 <2.8", "~> 3": ">=3 <4", "= 3.1": ">=3.1 <=3.1", "3.1": ">=3.1 <=3.1",
			">= 0": "any", ">= 2.7, < 4": ">=2.7 <4",
			"!= 3.0": "", ">= 3.0.a": "", "": "", ">= 3, < 2": "", "^3": "", ">= 2 < 3": "", "3.*": "",
		}},
		"python": {pythonRange, map[string]string{
			">=3.9": ">=3.9", ">=3.9,<4": ">=3.9 <4", " >= 3.9.0 , < 4.0 ": ">=3.9 <4", "~=3.9": ">=3.9 <4", "~=3.9.1": ">=3.9.1 <3.10",
			"==3.9.*": ">=3.9 <3.10", "==3.9": ">=3.9 <=3.9",
			"!=3.10": "", "===3.9": "", "3.9": "", "^3.9": "", "~=3": "", ">=3.9rc1": "", "==3.x": "", ">=3.9,": "", ">=3.*": "", "": "",
		}},
		"poetry": {poetryRange, map[string]string{
			"^3.9": ">=3.9 <4", "^0.3": ">=0.3 <0.4", "^0.0": "<0.1", "~3.9": ">=3.9 <3.10", "~3": ">=3 <4", "*": "any", "3.*": ">=3 <4",
			">=3.9 <4": ">=3.9 <4", ">=3.9,<4": ">=3.9 <4", "3.9.1": ">=3.9.1 <=3.9.1", "~=3.9": ">=3.9 <4",
			"~3.9 || ~3.11": ">=3.9 <3.10 || >=3.11 <3.12", "~3.9|~3.10": ">=3.9 <3.11", "~3.10 || ~3.9": ">=3.9 <3.11",
			"3.9": "", "!=3.9": "", "^3.9-dev": "", "^3.*": "", "~3.9 || later": "",
		}},
		"node": {nodeRange, map[string]string{
			">=18.0.0": ">=18", ">=18": ">=18", ">= 18.x": ">=18", "18": ">=18 <19", "18.x": ">=18 <19", "=18.2": ">=18.2 <18.3", "18.2.1": ">=18.2.1 <=18.2.1",
			"^18.17": ">=18.17 <19", "~18.17.1": ">=18.17.1 <18.18", "~18": ">=18 <19", ">18": ">=19", ">18.2.1": ">18.2.1", "<=20": "<21", "<=20.1.0": "<=20.1", "<21": "<21",
			"*": "any", "": "any", ">=18 <21": ">=18 <21", "^18 || >=20": ">=18 <19 || >=20", "^20 || ^18 || ^19": ">=18 <21",
			"18 - 20": "", ">=18.0.0-rc.1": "", "v18": "", "lts/*": "", ">=18, <21": "", "18.1.2.3": "", "18.1.x.x": "", "!=19": "",
		}},
		"minimum": {minimumRange, map[string]string{
			"1.70": ">=1.70", "1.70.0": ">=1.70", "2021": ">=2021",
			">=1.70": "", "1.70-nightly": "", "1.x": "", "1.70 1.80": "", "1.99999999999": "", "": "",
		}},
		"recorded": {recordedRange, map[string]string{
			"any": "any", ">=1 <2 || >3 <=4": ">=1 <2 || >3 <=4", "1": "", "~1": "",
		}},
	} {
		for text, want := range tc.ranges {
			t.Run(name+" "+text, func(t *testing.T) {
				r, ok := tc.form.read(text)
				if got := r.String(); ok != (want != "") || ok && got != want {
					t.Fatalf("read as %q, %v, want %q", got, ok, want)
				}
				if again, ok2 := recordedRange.read(want); want != "" && (!ok2 || again.String() != want) {
					t.Errorf("the recorded text is read as %q, %v", again, ok2)
				}
			})
		}
	}
}

// TestRuntimeLines compares two lines of a baseline.
func TestRuntimeLines(t *testing.T) {
	for _, tc := range []struct {
		name, old, current string
		refused            bool
	}{
		{"same", "gem runtime ruby >=2.7", "gem runtime ruby >=2.7", false},
		{"lower minimum", "gem runtime ruby >=2.7", "gem runtime ruby >=2.6", false},
		{"higher minimum", "gem runtime ruby >=2.7", "gem runtime ruby >=2.10", true},
		{"no upper limit", "gem runtime ruby >=2.7 <4", "gem runtime ruby >=2.7", false},
		{"new upper limit", "gem runtime ruby >=2.7", "gem runtime ruby >=2.7 <4", true},
		{"lower minimum with a new upper limit", "gem runtime ruby >=2.7", "gem runtime ruby >=2.6 <4", true},
		{"version left out", "package runtime node >=18", "package runtime node >=18 <19 || >=20", true},
		{"version added", "package runtime node >=18 <19 || >=20", "package runtime node >=18", false},
		{"limit without the version itself", "package runtime node >=18", "package runtime node >18", true},
		{"limit with the version itself", "package runtime node >18 <20", "package runtime node >=18 <=20", false},
		{"no limit", "gem runtime ruby >=2.7", "gem runtime ruby any", false},
		{"first limit", "gem runtime ruby any", "gem runtime ruby >=0.1", true},
		{"other runtime", "package runtime node >=18", "package runtime bun any", true},
		{"other owner", "gem runtime ruby >=2.7", "crate runtime ruby any", true},
		{"range in a line of another kind", "gem runtime ruby >=2.7", "gem name ruby any", true},
		{"unreadable baseline", "gem runtime ruby soon", "gem runtime ruby any", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := CompareLines([]string{tc.old}, []string{tc.current})
			if d.Incompatible() != tc.refused {
				t.Errorf("Incompatible() = %v, want %v: %+v", d.Incompatible(), tc.refused, d)
			}
			if d.Empty() != (tc.old == tc.current) {
				t.Errorf("Empty() = %v: %+v", d.Empty(), d)
			}
		})
	}
}

// TestSDKRuntimes changes the supported versions in the files of the SDKs and
// compares the result with the committed baseline. An empty old line is a wider
// range, and a line that names a file is a form that the guard refuses.
func TestSDKRuntimes(t *testing.T) {
	const (
		gem    = "spec.required_ruby_version = \">= 2.7.0\""
		python = "python = \"^3.9\""
		setup  = "python_requires=\">=3.9\","
		cargo  = "rust-version = \"1.85\""
		node   = "\"node\": \">=18.0.0\""

		gemLine    = "gem runtime ruby >=2.7"
		pythonLine = "distribution runtime python >=3.9 <4"
		rustLine   = "crate runtime rust >=1.85"
		nodeLine   = "package runtime node >=18"
	)
	for _, tc := range []struct{ sdk, name, file, old, text, incompatible string }{
		{"ruby", "narrower", rubyGemspec, gem, "spec.required_ruby_version = \">= 3.0\"", gemLine},
		{"ruby", "second limit", rubyGemspec, gem, "spec.required_ruby_version = [\">= 2.7\", \"< 4\"]", gemLine},
		{"ruby", "wider", rubyGemspec, gem, "spec.required_ruby_version = \">= 2.6\"", ""},
		{"ruby", "no limit", rubyGemspec, gem, "", ""},
		{"python", "narrower", pythonManifest, python, "python = \">=3.10,<4\"", pythonLine},
		{"python", "narrower setup.py", pythonSetup, setup, "python_requires=\">=3.10\",", pythonLine},
		{"rust", "narrower", rustManifest, cargo, "rust-version = \"1.90\"", rustLine},
		{"rust", "wider", rustManifest, cargo, "rust-version = \"1.80\"", ""},
		{"typescript", "narrower", typescriptManifest, node, "\"node\": \">=20\"", nodeLine},
		{"typescript", "wider", typescriptManifest, node, "\"node\": \"^16 || >=18\"", ""},
		{"csharp", "other framework", "ObjStore.SDK.csproj", "net9.0", "net10.0", "assembly framework net9.0"},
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

// TestRuntimeSources reads the supported versions from the files of each SDK.
// A refused form is named with its file and line.
func TestRuntimeSources(t *testing.T) {
	const poetry = "[tool.poetry]\nname = \"a\"\n[tool.poetry.dependencies]\n"
	readers := map[string]struct {
		file, prefix string
		read         func(fstest.MapFS) string
	}{
		"ruby":       {rubyGemspec, "gem runtime ruby ", func(f fstest.MapFS) string { return rubyRuntime(f) }},
		"python":     {pythonManifest, "distribution runtime python ", func(f fstest.MapFS) string { return pythonRuntime(f) }},
		"rust":       {rustManifest, "crate runtime rust ", func(f fstest.MapFS) string { return rustRuntime(f) }},
		"typescript": {typescriptManifest, "package runtime node ", func(f fstest.MapFS) string { return typescriptRuntime(f) }},
	}
	for _, tc := range []struct{ sdk, name, text, setup, want, refused string }{
		{"ruby", "no limit", "spec.name = 'a'\n", "", "any", ""},
		{"ruby", "one", "spec.required_ruby_version = '>= 3.1'\nspec.x = 1\n", "", ">=3.1", ""},
		{"ruby", "two", "spec.required_ruby_version = '>= 3.1', '< 4'\n", "", ">=3.1 <4", ""},
		{"ruby", "list", "spec.required_ruby_version = [\n  '>= 3.1',\n  '< 4'\n]\n", "", ">=3.1 <4", ""},
		{"ruby", "excluded version", "\nspec.required_ruby_version = ['>= 3.1', '!= 3.2']\n", "", "", rubyGemspec + ":2"},
		{"ruby", "expression", "\n\nspec.required_ruby_version = Gem::Requirement.new('>= 3.1')\n", "", "", rubyGemspec + ":3"},
		{"ruby", "method of the text", "spec.required_ruby_version = '>= 3.1'.succ\n", "", "", rubyGemspec + ":1"},
		{"ruby", "twice", "spec.required_ruby_version = '>= 3.1'\nspec.required_ruby_version = '>= 3.2'\n", "", "", rubyGemspec + ":2"},
		{"ruby", "no version left", "spec.required_ruby_version = '>= 3.1', '< 3'\n", "", "", rubyGemspec + ":1"},
		{"ruby", "read", "x = spec.required_ruby_version\n", "", "", rubyGemspec + ":1"},

		{"python", "no limit", "[project]\nname = \"a\"\n", "", "any", ""},
		{"python", "project", "[project]\nrequires-python = \">=3.10\"\n", "", ">=3.10", ""},
		{"python", "poetry", poetry + "python = \"^3.10\"\n", "", ">=3.10 <4", ""},
		{"python", "every file", "[project]\nrequires-python = \">=3.9\"\n", "from setuptools import setup\nsetup(\n    python_requires=\"<3.13\",\n)\n", ">=3.9 <3.13", ""},
		{"python", "excluded version", "[project]\nrequires-python = \">=3.9,!=3.10.*\"\n", "", "", pythonManifest + ":2"},
		{"python", "unknown constraint", poetry + "python = \"3.10\"\n", "", "", pythonManifest + ":4"},
		{"python", "table for Python", poetry + "python = {version = \"^3.10\"}\n", "", "", pythonManifest + ":4"},
		{"python", "excluded version in setup.py", "[project]\nname = \"a\"\n", "from setuptools import setup\nsetup(\n    python_requires=\"!=3.10\",\n)\n", "", pythonSetup + ":3"},
		{"python", "expression in setup.py", "[project]\nname = \"a\"\n", "from setuptools import setup\nsetup(\n    python_requires=\">=\" + LOWEST,\n)\n", "", pythonSetup + ":3"},
		{"python", "no version left", "[project]\nrequires-python = \">=3.9\"\n", "from setuptools import setup\nsetup(python_requires=\"<3.9\")\n", "", pythonSetup + ":2"},

		{"rust", "no version", "[package]\nname = \"a\"\nedition = \"2021\"\n", "", "", rustManifest + ":0"},
		{"rust", "version of another table", "[package]\nedition = \"2021\"\n[package.metadata.x]\nrust-version = \"1.70\"\n", "", "", rustManifest + ":0"},
		{"rust", "no edition", "[package]\nname = \"a\"\nrust-version = \"1.20\"\n", "", ">=1.20", ""},
		{"rust", "later than the edition", "[package]\nedition = \"2021\"\nrust-version = \"1.70\"\n", "", ">=1.70", ""},
		{"rust", "earlier than the edition", "[package]\nrust-version = \"1.40\"\nedition = \"2021\"\n", "", ">=1.56", ""},
		{"rust", "unknown edition", "[package]\nedition = \"2030\"\n", "", "", rustManifest + ":2"},
		{"rust", "unknown version", "[package]\nname = \"a\"\nrust-version = \"stable\"\n", "", "", rustManifest + ":3"},
		{"rust", "version of the workspace", "[package]\nrust-version.workspace = true\n", "", "", rustManifest + ":2"},

		{"typescript", "no engines", "{\n  \"name\": \"a\"\n}\n", "", "any", ""},
		{"typescript", "engines of another field", "{\n  \"x\": {\"engines\": {\"node\": \"5\"}},\n  \"engines\": {\"node\": \">=20\"}\n}\n", "", ">=20", ""},
		{"typescript", "other engine", "{\n  \"engines\": {\n    \"node\": \">=20\",\n    \"npm\": \">=9\"\n  }\n}\n", "", "", typescriptManifest + ":4"},
		{"typescript", "unknown range", "{\n  \"engines\": {\n    \"node\": \"18 - 20\"\n  }\n}\n", "", "", typescriptManifest + ":3"},
		{"typescript", "range that is no text", "{\n  \"engines\": {\"node\": 18}\n}\n", "", "", typescriptManifest + ":2"},
		{"typescript", "list of engines", "{\n  \"engines\": [\"node\"]\n}\n", "", "", typescriptManifest + ":2"},
	} {
		t.Run(tc.sdk+", "+tc.name, func(t *testing.T) {
			reader := readers[tc.sdk]
			files := fstest.MapFS{reader.file: {Data: []byte(tc.text)}}
			if tc.setup != "" {
				files[pythonSetup] = &fstest.MapFile{Data: []byte(tc.setup)}
			}
			got, err := readRuntime(reader.read, files)
			if tc.refused != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.refused+":")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != reader.prefix+tc.want {
				t.Errorf("the line is %q, want %q", got, reader.prefix+tc.want)
			}
		})
	}
}

// readRuntime returns the refusal of the reader as an error, as SDKAPI does.
func readRuntime(read func(fstest.MapFS) string, files fstest.MapFS) (line string, err error) {
	defer func() {
		if r := recover(); r != nil {
			failure, ok := r.(sdkFailure)
			if !ok {
				panic(r)
			}
			err = failure.err
		}
	}()
	return read(files), nil
}

// TestGoRuntime reads the Go version of the SDK for Go.
func TestGoRuntime(t *testing.T) {
	const recorded = "example.org/sdk runtime go >=1.25"
	for _, tc := range []struct {
		name, text, want, refused string
		incompatible              bool
	}{
		{"same", "module example.org/sdk\n\ngo 1.25.0 // lowest\n\ntoolchain go1.27.5\n", recorded, "", false},
		{"higher", "module example.org/sdk\n\ngo 1.26\n", "example.org/sdk runtime go >=1.26", "", true},
		{"lower", "module example.org/sdk\n\ngo 1.24.3\n", "example.org/sdk runtime go >=1.24.3", "", false},
		{"unknown version", "module example.org/sdk\n\ngo 1.26rc1\n", "", goSDK + "/go.mod:3:", false},
		{"no version", "module example.org/sdk\n", "", goSDK + "/go.mod:0:", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, goSDK, "go.mod"), tc.text)
			got, err := goRuntime(root)
			if tc.refused != "" {
				wantErr(t, err, errSDKSourceForm.Error())
				wantErr(t, err, tc.refused)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("the line is %q, want %q", got, tc.want)
			}
			if d := compareTargets([]string{recorded}, []string{got}); d.Incompatible() != tc.incompatible {
				t.Errorf("Incompatible() = %v, want %v: %+v", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
	_, err := goRuntime(t.TempDir())
	wantErr(t, err, "go.mod")
}

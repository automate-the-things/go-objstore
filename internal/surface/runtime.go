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
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// kindRuntime is the kind of the line that holds the versions of a language or
// of its runtime that an SDK supports, such as `gem runtime ruby >=2.7`. A
// range that holds every version of the old one is no incompatible change: see
// widerRuntime.
const kindRuntime = "runtime"

// goSDK is the directory of the Go SDK, a module of its own.
const goSDK = sdkDir + "/go"

// pythonLanguage names Python in the files that build the distribution.
const pythonLanguage = "python"

// anyText stands for a range without a limit.
const anyText = "any"

// versionBound is a place between versions: just before parts, or with past
// just after it. A version without its last zeros is the same version.
type versionBound struct {
	parts []int
	past  bool
}

func justBefore(parts []int) versionBound {
	for len(parts) > 0 && parts[len(parts)-1] == 0 {
		parts = parts[:len(parts)-1]
	}
	return versionBound{parts: slices.Clone(parts)}
}

func justAfter(parts []int) versionBound {
	b := justBefore(parts)
	b.past = true
	return b
}

// nextVersion is the bound before the first version that differs from parts in one of
// its first n numbers and is higher.
func nextVersion(parts []int, n int) versionBound {
	parts = slices.Clone(parts[:n])
	parts[n-1]++
	return justBefore(parts)
}

func (b versionBound) compare(other versionBound) int {
	order := slices.Compare(b.parts, other.parts)
	switch {
	case order != 0 || b.past == other.past:
		return order
	case b.past:
		return 1
	default:
		return -1
	}
}

func (b versionBound) String() string {
	if len(b.parts) == 0 {
		return "0"
	}
	text := make([]string, len(b.parts))
	for i, part := range b.parts {
		text[i] = strconv.Itoa(part)
	}
	return strings.Join(text, ".")
}

var (
	firstVersion = versionBound{}
	lastVersion  = versionBound{parts: []int{math.MaxInt}}
)

// versionSpan holds the versions between two bounds.
type versionSpan struct{ from, to versionBound }

func (s versionSpan) String() string {
	var limits []string
	if s.from.compare(firstVersion) != 0 {
		operator := ">="
		if s.from.past {
			operator = ">"
		}
		limits = append(limits, operator+s.from.String())
	}
	if s.to.compare(lastVersion) != 0 {
		operator := "<"
		if s.to.past {
			operator = "<="
		}
		limits = append(limits, operator+s.to.String())
	}
	return cmp.Or(strings.Join(limits, " "), anyText)
}

// versionRange holds the versions in one of its spans. The spans are sorted and
// have other versions between them, so two equal ranges have the same text.
type versionRange []versionSpan

var anyVersion = versionRange{{firstVersion, lastVersion}}

func newRange(spans []versionSpan) versionRange {
	slices.SortFunc(spans, func(a, b versionSpan) int { return a.from.compare(b.from) })
	var r versionRange
	for _, s := range spans {
		switch last := len(r) - 1; {
		case s.from.compare(s.to) >= 0: // no version
		case last >= 0 && s.from.compare(r[last].to) <= 0:
			if s.to.compare(r[last].to) > 0 {
				r[last].to = s.to
			}
		default:
			r = append(r, s)
		}
	}
	return r
}

// and returns the versions that both ranges hold.
func (r versionRange) and(other versionRange) versionRange {
	var spans []versionSpan
	for _, a := range r {
		for _, b := range other {
			s := a
			if b.from.compare(s.from) > 0 {
				s.from = b.from
			}
			if b.to.compare(s.to) < 0 {
				s.to = b.to
			}
			spans = append(spans, s)
		}
	}
	return newRange(spans)
}

// holds reports whether every version of other is in r.
func (r versionRange) holds(other versionRange) bool {
	return !slices.ContainsFunc(other, func(o versionSpan) bool {
		return !slices.ContainsFunc(r, func(s versionSpan) bool {
			return s.from.compare(o.from) <= 0 && o.to.compare(s.to) <= 0
		})
	})
}

func (r versionRange) String() string {
	spans := make([]string, len(r))
	for i, s := range r {
		spans[i] = s.String()
	}
	return strings.Join(spans, " || ")
}

// rangeForm is how one tool writes a range of versions.
type rangeForm struct {
	// or splits a range into others of which one is enough. Nil means that the
	// tool has no such form.
	or *regexp.Regexp
	// and is what stands between two limits that both apply. Nil means that a
	// range has one limit.
	and *regexp.Regexp
	// all holds the texts for every version.
	all []string
	// limit returns the versions that an operator allows. The rest is what
	// stands for the last numbers of the version, such as ".*". An operator that
	// the tool does not have is not ok.
	limit func(operator string, parts []int, rest string) (span versionSpan, ok bool)
}

var (
	rangeLimit = regexp.MustCompile(`^([<>=~^!]*)[ \t]*(\d{1,9}(?:\.\d{1,9})*)((?:\.[*xX])*)`)
	rangeOr    = regexp.MustCompile(`\|\|`)
	rangeComma = regexp.MustCompile(`^[ \t]*,[ \t]*`)
	rangeSpace = regexp.MustCompile(`^[ \t]+`)

	// recordedRange is the form of the baselines, which String writes.
	recordedRange = rangeForm{or: rangeOr, and: rangeSpace, all: []string{anyText}, limit: plainLimit}
	// gemRange is one text of a requirement of RubyGems.
	gemRange = rangeForm{and: rangeComma, limit: gemLimit}
	// pythonRange is a version specifier of a Python distribution.
	pythonRange = rangeForm{and: rangeComma, limit: pythonLimit}
	// poetryRange is a version constraint of Poetry.
	poetryRange = rangeForm{
		or: regexp.MustCompile(`\|\|?`), and: regexp.MustCompile(`^(?:[ \t]*,[ \t]*|[ \t]+)`), all: []string{"*"}, limit: poetryLimit,
	}
	// nodeRange is a range of npm.
	nodeRange = rangeForm{or: rangeOr, and: rangeSpace, all: []string{"*", ""}, limit: nodeLimit}
	// minimumRange is the lowest version alone, as Cargo and Go write it.
	minimumRange = rangeForm{limit: minimumLimit}
)

// read returns the versions in text. A text that the form does not know, or
// one that no version matches, is not ok.
func (f rangeForm) read(text string) (r versionRange, ok bool) {
	choices := []string{text}
	if f.or != nil {
		choices = f.or.Split(text, -1)
	}
	var spans []versionSpan
	for _, choice := range choices {
		choice = strings.TrimSpace(choice)
		if slices.Contains(f.all, choice) {
			spans = append(spans, anyVersion...)
			continue
		}
		versions, ok := f.limits(choice)
		if !ok {
			return nil, false
		}
		spans = append(spans, versions...)
	}
	return newRange(spans), true
}

func (f rangeForm) limits(text string) (r versionRange, ok bool) {
	for r = anyVersion; ; {
		m := rangeLimit.FindStringSubmatch(text)
		if m == nil {
			return nil, false
		}
		var parts []int
		for number := range strings.SplitSeq(m[2], ".") {
			part, err := strconv.Atoi(number)
			if err != nil {
				return nil, false
			}
			parts = append(parts, part)
		}
		span, ok := f.limit(m[1], parts, m[3])
		if !ok {
			return nil, false
		}
		if r = r.and(versionRange{span}); len(r) == 0 {
			return nil, false
		}
		if text = text[len(m[0]):]; text == "" {
			return r, true
		}
		if f.and == nil {
			return nil, false
		}
		between := f.and.FindString(text)
		if between == "" {
			return nil, false
		}
		text = text[len(between):]
	}
}

// plainLimit reads the operators that mean the same in every form.
func plainLimit(operator string, parts []int, rest string) (span versionSpan, ok bool) {
	span = versionSpan{firstVersion, lastVersion}
	switch operator {
	case ">=":
		span.from = justBefore(parts)
	case ">":
		span.from = justAfter(parts)
	case "<":
		span.to = justBefore(parts)
	case "<=":
		span.to = justAfter(parts)
	default:
		return span, false
	}
	return span, rest == ""
}

func gemLimit(operator string, parts []int, rest string) (span versionSpan, ok bool) {
	switch operator {
	case "", "=":
		return versionSpan{justBefore(parts), justAfter(parts)}, rest == ""
	case "~>":
		return versionSpan{justBefore(parts), nextVersion(parts, max(len(parts)-1, 1))}, rest == ""
	}
	return plainLimit(operator, parts, rest)
}

func pythonLimit(operator string, parts []int, rest string) (span versionSpan, ok bool) {
	switch {
	case operator == "==" && rest == ".*":
		return versionSpan{justBefore(parts), nextVersion(parts, len(parts))}, true
	case operator == "==":
		return versionSpan{justBefore(parts), justAfter(parts)}, rest == ""
	case operator == "~=" && len(parts) > 1:
		return versionSpan{justBefore(parts), nextVersion(parts, len(parts)-1)}, rest == ""
	}
	return plainLimit(operator, parts, rest)
}

func poetryLimit(operator string, parts []int, rest string) (span versionSpan, ok bool) {
	switch operator {
	case "^", "~":
		return cautious(operator, parts), rest == ""
	case "", "=", "==":
		// Poetry publishes 3.9 as every 3.9 version, and 3.9.0 as that one.
		return versionSpanOf(parts, rest == ".*"), rest == ".*" || rest == "" && len(parts) > 2
	}
	return pythonLimit(operator, parts, rest)
}

// nodeLimit reads a limit of npm, where 18 and 18.x stand for every version
// that starts with 18.
func nodeLimit(operator string, parts []int, rest string) (span versionSpan, ok bool) {
	known := len(parts) <= 3 && (rest == "" || len(parts)+strings.Count(rest, ".") <= 3)
	short := len(parts) < 3
	switch {
	case operator == "^", operator == "~":
		return cautious(operator, parts), known
	case operator == "", operator == "=":
		return versionSpanOf(parts, short), known
	case operator == ">" && short:
		return versionSpan{nextVersion(parts, len(parts)), lastVersion}, known
	case operator == "<=" && short:
		return versionSpan{firstVersion, nextVersion(parts, len(parts))}, known
	}
	span, ok = plainLimit(operator, parts, "")
	return span, ok && known
}

func minimumLimit(operator string, parts []int, rest string) (span versionSpan, ok bool) {
	return versionSpan{justBefore(parts), lastVersion}, operator == "" && rest == ""
}

// versionSpanOf holds one version, or with all every version that starts with
// its numbers.
func versionSpanOf(parts []int, all bool) versionSpan {
	if all {
		return versionSpan{justBefore(parts), nextVersion(parts, len(parts))}
	}
	return versionSpan{justBefore(parts), justAfter(parts)}
}

// cautious reads the operators ^, which keeps the first number that is not
// zero, and ~, which keeps the first two numbers.
func cautious(operator string, parts []int) versionSpan {
	kept := min(len(parts), 2)
	if operator == "^" {
		kept = len(parts)
		if i := slices.IndexFunc(parts, func(part int) bool { return part != 0 }); i >= 0 {
			kept = i + 1
		}
	}
	return versionSpan{justBefore(parts), nextVersion(parts, kept)}
}

// widerRuntime reports whether current has the runtime of line with every
// version that line has.
func widerRuntime(line string, current []string) bool {
	if kindOf(line) != kindRuntime {
		return false
	}
	owner, old, ok := cutRuntime(line)
	return ok && slices.ContainsFunc(current, func(other string) bool {
		if kindOf(other) != kindRuntime {
			return false
		}
		name, r, ok := cutRuntime(other)
		return ok && name == owner && r.holds(old)
	})
}

// cutRuntime splits a line into what has the runtime, with its name, and the
// versions.
func cutRuntime(line string) (name string, r versionRange, ok bool) {
	fields := strings.SplitN(line, " ", 4)
	if len(fields) != 4 {
		return "", nil, false
	}
	r, ok = recordedRange.read(fields[3])
	return fields[0] + " " + fields[2], r, ok
}

func runtimeLine(owner, runtime string, r versionRange) string {
	return strings.Join([]string{owner, kindRuntime, runtime, r.String()}, " ")
}

// sdkRange returns the versions in text, which stands in file at line.
func sdkRange(file string, line int, form rangeForm, text string) versionRange {
	r, ok := form.read(text)
	if !ok {
		sdkFail(file, line, "the guard cannot tell the supported versions in %q", text)
	}
	return r
}

// rubyRuntime returns the line of the Ruby versions that the gem supports.
// RubyGems does not install the gem on another one.
func rubyRuntime(fsys fs.FS) string {
	const what = "the Ruby versions of the gem"
	supported, found := anyVersion, false
	for r := newReader(fsys, rubyGemspec, ruby); !r.done(); {
		if r.next() != "." {
			continue
		}
		at := *r
		if !r.accept("required_ruby_version") {
			continue
		}
		if found || !r.accept("=") {
			at.fail(what)
		}
		found = true
		list := r.accept("[")
		last := 0
		for more := true; more; more = r.accept(",") {
			if r.done() || !r.tokens[0].quoted {
				at.fail(what)
			}
			last = r.line()
			supported = supported.and(sdkRange(rubyGemspec, last, gemRange, strings.Trim(r.next(), `"'`)))
		}
		if list {
			last = r.line()
			r.expect("]", what)
		}
		if len(supported) == 0 || !r.done() && (r.line() == last || r.peek() == ".") {
			at.fail(what)
		}
	}
	return runtimeLine("gem", "ruby", supported)
}

// pythonRuntime returns the line of the Python versions on which every file
// that builds the distribution lets it be installed.
func pythonRuntime(fsys fs.FS) string {
	supported := anyVersion
	limit := func(file string, line int, form rangeForm, text string) {
		if supported = supported.and(sdkRange(file, line, form, text)); len(supported) == 0 {
			sdkFail(file, line, "with %q the distribution supports no Python version", text)
		}
	}
	for _, setting := range tomlSettings(pythonManifest, sdkRead(fsys, pythonManifest)) {
		dependency, isDependency := strings.CutPrefix(setting.key, "tool.poetry.dependencies.")
		dependency = strings.ToLower(dependency)
		switch {
		case setting.key == "project.requires-python":
			limit(pythonManifest, setting.line, pythonRange, setting.value)
		case isDependency && dependency == pythonLanguage:
			limit(pythonManifest, setting.line, poetryRange, setting.value)
		case setting.key == "tool.poetry.dependencies", strings.HasPrefix(setting.key, "project.requires-python."),
			isDependency && strings.HasPrefix(dependency, pythonLanguage+"."):
			sdkFail(pythonManifest, setting.line, "the guard cannot tell the Python versions in %s = %s", setting.key, setting.value)
		}
	}
	if fileExists(fsys, pythonSetup) {
		for _, arguments := range pythonSetupCalls(fsys) {
			for _, argument := range arguments {
				whole := *argument
				if !argument.accept("python_requires") {
					continue
				}
				argument.expect("=", "the Python versions of the distribution")
				if len(argument.tokens) != 1 || !argument.tokens[0].quoted {
					whole.refuse("the Python versions of the distribution")
				}
				line := argument.tokens[0].line
				limit(pythonSetup, line, pythonRange, strings.Trim(argument.next(), `"'`))
			}
		}
	}
	return runtimeLine("distribution", pythonLanguage, supported)
}

// rustEditions holds the first Rust version that knows each edition.
var rustEditions = map[string]string{"2015": "1.0", "2018": "1.31", "2021": "1.56", "2024": "1.85"}

// rustRuntime returns the line of the Rust versions that can build the crate:
// those from rust-version on that know its edition. It refuses a manifest
// without rust-version, because the code and the dependencies of the crate can
// need a later version than its edition does.
func rustRuntime(fsys fs.FS) string {
	supported := sdkRange(rustManifest, 0, minimumRange, rustEditions["2015"])
	declared := false
	for _, setting := range tomlSettings(rustManifest, sdkRead(fsys, rustManifest)) {
		key, value := setting.key, setting.value
		switch {
		case key == "package.rust-version":
			declared = true
			supported = supported.and(sdkRange(rustManifest, setting.line, minimumRange, value))
		case key == "package.edition" && rustEditions[value] != "":
			supported = supported.and(sdkRange(rustManifest, setting.line, minimumRange, rustEditions[value]))
		case key == "package.edition", strings.HasPrefix(key, "package.edition."), strings.HasPrefix(key, "package.rust-version."):
			sdkFail(rustManifest, setting.line, "the guard cannot tell the Rust versions in %s = %s", key, value)
		}
	}
	if !declared {
		sdkFail(rustManifest, 0, "the crate declares no rust-version")
	}
	return runtimeLine("crate", "rust", supported)
}

// typescriptRuntime returns the line of the Node.js versions that the field
// engines of the package names.
func typescriptRuntime(fsys fs.FS) string {
	supported := anyVersion
	src := sdkRead(fsys, typescriptManifest)
	d := json.NewDecoder(strings.NewReader(src))
	line := func() int { return 1 + strings.Count(src[:d.InputOffset()], "\n") }
	token := func() json.Token {
		value, err := d.Token()
		if err != nil {
			sdkFail(typescriptManifest, line(), "%v", err)
		}
		return value
	}
	token() // the start of the object, which typescriptEntries has read
	for d.More() {
		if token() != "engines" {
			var other json.RawMessage
			if err := d.Decode(&other); err != nil {
				sdkFail(typescriptManifest, line(), "%v", err)
			}
			continue
		}
		if token() != json.Delim('{') {
			sdkFail(typescriptManifest, line(), "the guard cannot read the field engines")
		}
		supported = anyVersion
		for d.More() {
			engine, value := token(), token()
			text, ok := value.(string)
			if engine != "node" || !ok {
				sdkFail(typescriptManifest, line(), "the guard does not know the engine %v with the value %v", engine, value)
			}
			supported = sdkRange(typescriptManifest, line(), nodeRange, text)
		}
		token()
	}
	return runtimeLine("package", "node", supported)
}

// goRuntime returns the line of the Go versions that can build the Go SDK. Its
// go.mod names the lowest one.
func goRuntime(root string) (string, error) {
	file := goSDK + "/go.mod"
	src, err := os.ReadFile(filepath.Join(root, file)) // #nosec G304 -- a path fixed in this code
	if err != nil {
		return "", err
	}
	module, supported := "", versionRange(nil)
	for i, line := range strings.Split(string(src), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "module":
			module = strings.Trim(strings.Join(fields[1:], " "), "\"`")
		case "go":
			r, ok := minimumRange.read(strings.Join(fields[1:], " "))
			if !ok || supported != nil {
				return "", fmt.Errorf("%s:%d: %w: the guard cannot tell the Go versions in %q", file, i+1, errSDKSourceForm, strings.TrimSpace(line))
			}
			supported = r
		}
	}
	if module == "" || supported == nil {
		return "", fmt.Errorf("%s:0: %w: the file lacks the line of the module or of the Go version", file, errSDKSourceForm)
	}
	return runtimeLine(module, "go", supported), nil
}

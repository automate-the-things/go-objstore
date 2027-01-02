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
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/types/descriptorpb"
)

var (
	errSDKSourceForm = errors.New("the source cannot be read by the guard")
	errSDKNoGuard    = errors.New("no guard reads the public API of")
)

// sdkReaders holds what lists the public API of each SDK that is not written
// in Go. The file system is the SDK's directory.
var sdkReaders = map[string]func(fs.FS) []string{
	"python":     pythonAPI,
	"ruby":       rubyAPI,
	"rust":       rustAPI,
	"typescript": typescriptAPI,
	sdkCSharp:    csharpAPI,
}

const sdkCSharp = "csharp"

// SDKFile returns the path of an SDK's baseline from the repository root.
func SDKFile(name string) string { return "api/surface/sdk-" + name + ".txt" }

// SDKGuard compares the public API of the SDK in api/sdks/<name> with its
// baseline.
func SDKGuard(root, name string) (Guard, error) {
	lines, err := SDKAPI(os.DirFS(filepath.Join(root, sdkDir, name)), name)
	if err != nil {
		return Guard{}, err
	}
	if name == sdkCSharp {
		// The build looks for these files in the directories above, too.
		for dir := sdkDir; ; dir = path.Dir(dir) {
			if err := csharpImported(os.DirFS(root), dir); err != nil {
				return Guard{}, err
			}
			if dir == "." {
				break
			}
		}
	}
	return LineGuard("public API of the "+name+" SDK", SDKFile(name), lines), nil
}

// SDKAPI returns the public API of an SDK, read from its source in fsys. It
// has one sorted line per class, function, method, field and parameter:
//
//	rest_client.RestClient.put method
//	rest_client.RestClient.put.1 required-parameter key
//
// A parameter that a caller gives by position has its position in the symbol.
// The readers know the forms the SDKs use. Any other form in a place that can
// declare a public name is an error, so no name goes missing unseen.
func SDKAPI(fsys fs.FS, name string) (lines []string, err error) {
	read := sdkReaders[name]
	if read == nil {
		return nil, fmt.Errorf("%w %s", errSDKNoGuard, name)
	}
	defer func() {
		if r := recover(); r != nil {
			failure, ok := r.(sdkFailure)
			if !ok {
				panic(r)
			}
			lines, err = nil, fmt.Errorf("%s/%s/%w", sdkDir, name, failure.err)
		}
	}()
	lines = read(fsys)
	if len(lines) == 0 {
		sdkFail(".", 0, "it declares no public name")
	}
	slices.Sort(lines)
	return slices.Compact(lines), nil
}

// sdkFailure carries an error from the depth of a reader to SDKAPI.
type sdkFailure struct{ err error }

func sdkFail(file string, line int, format string, args ...any) {
	panic(sdkFailure{fmt.Errorf("%s:%d: %w: %s", file, line, errSDKSourceForm, fmt.Sprintf(format, args...))})
}

func sdkRead(fsys fs.FS, file string) string {
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		panic(sdkFailure{fmt.Errorf("%s: %w: %w", file, errSDKSourceForm, err)})
	}
	return string(data)
}

// sdkFiles returns the files with the extension ext below dir, without the
// directories in skip.
func sdkFiles(fsys fs.FS, dir, ext string, skip ...string) []string {
	var files []string
	err := fs.WalkDir(fsys, dir, func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && slices.Contains(skip, name):
			return fs.SkipDir
		case !d.IsDir() && path.Ext(name) == ext:
			files = append(files, name)
		}
		return nil
	})
	if err != nil {
		panic(sdkFailure{fmt.Errorf("%s: %w: %w", dir, errSDKSourceForm, err)})
	}
	return files
}

// sdkLine is one line without the start of its symbol, which is not known
// while a declaration is read when it can be exported under another name.
type sdkLine struct{ suffix, kind, detail string }

func (l sdkLine) at(symbol string) string {
	return strings.TrimSpace(symbol + l.suffix + " " + l.kind + " " + l.detail)
}

func requiredIf(required bool, kind string) string {
	if required {
		return requiredPrefix + kind
	}
	return kind
}

// The lexer.

type language int

const (
	python language = iota
	ruby
	rust
	typescript
	csharp
)

// Keywords of the SDK languages that the readers match in more than one place.
const (
	keywordPrivate   = "private"
	keywordStatic    = "static"
	keywordConst     = "const"
	keywordAbstract  = "abstract"
	keywordProtected = "protected"
	keywordReadonly  = "readonly"
	keywordPublic    = "public"
	// keywordInterface is the word in the source; kindInterface is the kind in the surface.
	keywordInterface = "interface"
	keywordEnum      = "enum"
	keywordClass     = "class"
	keywordStruct    = "struct"
	keywordAsync     = "async"
	keywordType      = "type"
)

type sdkToken struct {
	text      string
	line, col int
	// quoted is set for a string or character literal.
	quoted bool
	// full is set for a name that is written with its module, as in ./a.B.
	full bool
}

func (t sdkToken) word() bool {
	r, _ := utf8.DecodeRuneInString(t.text)
	return t.quoted || t.full || isWordRune(r) || r == '\'' || r == '$'
}

func isWordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

type lexer struct {
	file, src string
	lang      language
	tokens    []sdkToken
}

const (
	importFrom = "from" // names the module of an import
	ellipsis   = "..."  // stands for a value left out, or a list of parameters

	// settingDescription is the description of a package, a model or a schema.
	settingDescription = "description"
)

var (
	rustRaw      = regexp.MustCompile(`^b?r(#*)"`)
	csharpString = regexp.MustCompile(`^[$@]*"`)
	csharpIgnore = regexp.MustCompile(`^#(region|endregion|pragma|nullable)\b`)
	operators    = []string{ellipsis, "=>", "->", "::", "**"}
)

func (x *lexer) line(at int) int { return strings.Count(x.src[:at], "\n") + 1 }

func (x *lexer) unended(at int, what string) {
	sdkFail(x.file, x.line(at), "a %s has no end", what)
}

// lex splits src into tokens and drops the comments.
func lex(file, src string, lang language) []sdkToken {
	x := &lexer{file: file, src: src, lang: lang}
	line, lineStart := 1, 0
	for i := 0; i < len(src); {
		end := x.comment(i)
		quoted := false
		if end == i {
			end = x.literal(i)
			quoted = end > i
		}
		if end == i {
			end = x.plain(i)
		}
		text := src[i:end]
		if quoted || (!x.isComment(i) && strings.TrimSpace(text) != "") {
			x.tokens = append(x.tokens, sdkToken{text: text, line: line, col: i - lineStart, quoted: quoted})
		}
		if n := strings.Count(text, "\n"); n > 0 {
			line += n
			lineStart = i + strings.LastIndexByte(text, '\n') + 1
		}
		i = end
	}
	return x.tokens
}

func (x *lexer) isComment(i int) bool { return x.comment(i) > i }

// comment returns the end of the comment at i, or i.
func (x *lexer) comment(i int) int {
	rest := x.src[i:]
	toLineEnd := func() int {
		if n := strings.IndexByte(rest, '\n'); n >= 0 {
			return i + n
		}
		return len(x.src)
	}
	switch x.lang {
	case python, ruby:
		if rest[0] == '#' {
			return toLineEnd()
		}
		return i
	case csharp:
		if rest[0] == '#' {
			if !csharpIgnore.MatchString(rest) {
				sdkFail(x.file, x.line(i), "unknown directive %q", x.src[i:toLineEnd()])
			}
			return toLineEnd()
		}
	case rust, typescript:
	}
	if strings.HasPrefix(rest, "//") {
		return toLineEnd()
	}
	if !strings.HasPrefix(rest, "/*") {
		return i
	}
	depth := 0
	for j := i; j < len(x.src)-1; j++ {
		switch {
		case x.src[j:j+2] == "/*" && (depth == 0 || x.lang == rust):
			depth++
			j++
		case x.src[j:j+2] == "*/":
			depth--
			j++
			if depth == 0 {
				return j + 1
			}
		}
	}
	x.unended(i, "comment")
	return i
}

// literal returns the end of the string, character or pattern at i, or i.
func (x *lexer) literal(i int) int {
	rest := x.src[i:]
	c := rest[0]
	afterWord := i > 0 && isWordRune(rune(x.src[i-1]))
	switch x.lang {
	case python:
		if c == '"' || c == '\'' {
			if triple := strings.Repeat(string(c), 3); strings.HasPrefix(rest, triple) {
				return x.quoted(i, 3, triple, true, "")
			}
			return x.quoted(i, 1, string(c), false, "")
		}
	case ruby:
		if c == '"' {
			return x.quoted(i, 1, `"`, false, "#{")
		}
		if c == '\'' {
			return x.quoted(i, 1, "'", false, "")
		}
	case rust:
		if m := rustRaw.FindStringSubmatch(rest); m != nil && !afterWord {
			return x.verbatim(i, len(m[0]), `"`+m[1])
		}
		if c == '"' {
			return x.quoted(i, 1, `"`, true, "")
		}
		if c == '\'' {
			_, size := utf8.DecodeRuneInString(rest[1:])
			if strings.HasPrefix(rest[1:], `\`) || strings.HasPrefix(rest[1+size:], "'") {
				return x.quoted(i, 1, "'", false, "")
			}
		}
	case typescript:
		switch c {
		case '"', '\'':
			return x.quoted(i, 1, string(c), false, "")
		case '`':
			return x.quoted(i, 1, "`", true, "${")
		case '/':
			if x.patternCanStart() {
				return x.pattern(i)
			}
		}
	case csharp:
		if c == '\'' {
			return x.quoted(i, 1, "'", false, "")
		}
		prefix := csharpString.FindString(rest)
		hole := ""
		if strings.Contains(prefix, "$") {
			hole = "{"
		}
		switch {
		case prefix == "":
		case strings.HasPrefix(rest[len(prefix)-1:], `"""`):
			return x.verbatim(i, len(prefix)+2, `"""`)
		case strings.Contains(prefix, "@") && hole != "":
			sdkFail(x.file, x.line(i), "a verbatim string with values")
		case strings.Contains(prefix, "@"):
			end := x.verbatim(i, len(prefix), `"`)
			for strings.HasPrefix(x.src[end:], `"`) { // "" stands for one quote
				end = x.verbatim(end, 1, `"`)
			}
			return end
		default:
			return x.quoted(i, len(prefix), `"`, false, hole)
		}
	}
	return i
}

func (x *lexer) verbatim(i, open int, end string) int {
	n := strings.Index(x.src[i+open:], end)
	if n < 0 {
		x.unended(i, "string")
	}
	return i + open + n + len(end)
}

// quoted returns the end of a string with escapes. hole starts a value inside
// the string, which ends at the matching brace and can hold strings itself.
func (x *lexer) quoted(i, open int, end string, lines bool, hole string) int {
	for j := i + open; j < len(x.src); {
		rest := x.src[j:]
		switch {
		case rest[0] == '\\':
			j += 2
		case strings.HasPrefix(rest, end):
			return j + len(end)
		case hole == "{" && strings.HasPrefix(rest, "{{"):
			j += 2
		case hole != "" && strings.HasPrefix(rest, hole):
			j = x.value(j + len(hole))
		case rest[0] == '\n' && !lines:
			x.unended(i, "string")
		default:
			j++
		}
	}
	x.unended(i, "string")
	return i
}

func (x *lexer) value(i int) int {
	for j := i; j < len(x.src); {
		if end := x.literal(j); end > j {
			j = end
			continue
		}
		switch x.src[j] {
		case '}':
			return j + 1
		case '{':
			j = x.value(j + 1)
		default:
			j++
		}
	}
	x.unended(i, "value in a string")
	return i
}

// patternCanStart tells a regular expression from a division.
func (x *lexer) patternCanStart() bool {
	if len(x.tokens) == 0 {
		return true
	}
	last := x.tokens[len(x.tokens)-1]
	return last.text == "return" || !last.word() && !slices.Contains([]string{")", "]", "}"}, last.text)
}

func (x *lexer) pattern(i int) int {
	class := false
	for j := i + 1; j < len(x.src) && x.src[j] != '\n'; j++ {
		switch x.src[j] {
		case '\\':
			j++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				return j + 1
			}
		}
	}
	x.unended(i, "regular expression")
	return i
}

// plain returns the end of the word, space or operator at i.
func (x *lexer) plain(i int) int {
	rest := x.src[i:]
	r, size := utf8.DecodeRuneInString(rest)
	start := 0
	if x.lang == rust && r == '\'' || x.lang == typescript && r == '$' { // a lifetime, a name
		start = size
	}
	word := func(r rune) bool { return isWordRune(r) || x.lang == typescript && r == '$' }
	if start > 0 || word(r) {
		if n := strings.IndexFunc(rest[start:], func(r rune) bool { return !word(r) }); n >= 0 {
			return i + start + max(n, 1-start)
		}
		return len(x.src)
	}
	for _, op := range operators {
		if strings.HasPrefix(rest, op) {
			return i + len(op)
		}
	}
	return i + size
}

// The token reader, shared by the languages.

type sdkReader struct {
	file   string
	lang   language
	tokens []sdkToken
	// module is the module of a Rust crate that the tokens are in, such as
	// "a.b", and nothing for the crate itself. One file can hold several.
	module string
	// generics holds the type parameters of the Rust item that the tokens are
	// in. They hide the names of the module.
	generics []string
	// public is the name of the exported TypeScript declaration that the tokens
	// are in, and nothing for one that the package does not export.
	public string
}

func newReader(fsys fs.FS, file string, lang language) *sdkReader {
	return &sdkReader{file: file, lang: lang, tokens: lex(file, sdkRead(fsys, file), lang)}
}

func (r *sdkReader) inside(tokens []sdkToken) *sdkReader {
	return &sdkReader{file: r.file, lang: r.lang, tokens: tokens, module: r.module, generics: r.generics, public: r.public}
}

func (r *sdkReader) done() bool { return len(r.tokens) == 0 }

func (r *sdkReader) peek() string {
	if r.done() {
		return ""
	}
	return r.tokens[0].text
}

func (r *sdkReader) next() string {
	if r.done() {
		sdkFail(r.file, 0, "a declaration has no end")
	}
	text := r.tokens[0].text
	r.tokens = r.tokens[1:]
	return text
}

// line returns the line of the next token, or 0 after the last one.
func (r *sdkReader) line() int {
	if r.done() {
		return 0
	}
	return r.tokens[0].line
}

func (r *sdkReader) fail(what string) {
	sdkFail(r.file, r.line(), "unknown form of %s at %q", what, r.peek())
}

// refuse fails as fail does, and gives the whole text of r.
func (r *sdkReader) refuse(what string) {
	sdkFail(r.file, r.tokens[0].line, "unknown form of %s: %s", what, typeText(r.tokens))
}

func (r *sdkReader) accept(text string) bool {
	if r.done() || r.tokens[0].quoted || r.peek() != text {
		return false
	}
	r.next()
	return true
}

func (r *sdkReader) expect(text, what string) {
	if !r.accept(text) {
		r.fail(what)
	}
}

func (r *sdkReader) name(what string) string {
	if r.done() || r.tokens[0].quoted || !r.tokens[0].word() {
		r.fail(what)
	}
	return r.next()
}

func (r *sdkReader) end(what string) {
	if !r.done() {
		r.fail(what)
	}
}

var closers = map[string]string{"(": ")", "[": "]", "{": "}", "<": ">"}

// group takes the bracketed tokens at the start and returns what is inside.
func (r *sdkReader) group(what string) []sdkToken {
	if r.done() || closers[r.peek()] == "" || r.tokens[0].quoted {
		r.fail(what)
	}
	n := r.match(0, r.peek() == "<")
	inside := r.tokens[1:n]
	r.tokens = r.tokens[n+1:]
	return inside
}

// match returns the index of the bracket that closes the one at from.
func (r *sdkReader) match(from int, angles bool) int {
	var open []string
	for i := from; i < len(r.tokens); i++ {
		t := r.tokens[i]
		switch {
		case t.quoted, !angles && (t.text == "<" || t.text == ">"):
		case closers[t.text] != "":
			open = append(open, closers[t.text])
		case slices.Contains([]string{")", "]", "}", ">"}, t.text):
			if t.text != open[len(open)-1] {
				sdkFail(r.file, t.line, "the bracket %q closes nothing", t.text)
			}
			open = open[:len(open)-1]
			if len(open) == 0 {
				return i
			}
		}
	}
	sdkFail(r.file, r.tokens[from].line, "the bracket %q has no end", r.tokens[from].text)
	return 0
}

// until takes the tokens before the first of stops outside brackets. In
// TypeScript a brace that follows one of these tokens starts a type, not a
// body.
func (r *sdkReader) until(angles bool, stops ...string) []sdkToken {
	for i := 0; i < len(r.tokens); i++ {
		t := r.tokens[i]
		if t.quoted {
			continue
		}
		objectType := r.lang == typescript && t.text == "{" && i > 0 &&
			slices.Contains([]string{":", "|", "&", "=>", "=", ","}, r.tokens[i-1].text)
		if !objectType && slices.Contains(stops, t.text) {
			taken := r.tokens[:i]
			r.tokens = r.tokens[i:]
			return taken
		}
		if closers[t.text] != "" && (angles || t.text != "<") {
			i = r.match(i, angles)
		}
	}
	taken := r.tokens
	r.tokens = nil
	return taken
}

// split cuts tokens at each separator outside brackets.
func (r *sdkReader) split(tokens []sdkToken, separator string) []*sdkReader {
	var parts []*sdkReader
	in := r.inside(tokens)
	for !in.done() {
		part := in.until(true, separator)
		if len(part) == 0 {
			in.fail("a list")
		}
		parts = append(parts, r.inside(part))
		in.accept(separator)
	}
	return parts
}

// typeText writes tokens in one way, whatever the line breaks and spaces in
// the source are.
func typeText(tokens []sdkToken) string {
	var b strings.Builder
	is := func(t sdkToken, texts ...string) bool { return !t.quoted && slices.Contains(texts, t.text) }
	var last sdkToken
	for i, t := range tokens {
		if t.text == "," && (i+1 == len(tokens) || is(tokens[i+1], ")", "]", "}", ">")) {
			continue
		}
		operator := is(t, "|", "=>", "->", "=", "+") || is(last, "|", "=>", "->", "=", "+", ",", ":", ";")
		words := t.word() && last.text != "" && (last.word() || is(last, ")", "]", "}", ">", "?"))
		if b.Len() > 0 && (operator || words) {
			b.WriteByte(' ')
		}
		b.WriteString(t.text)
		last = t
	}
	return b.String()
}

// The names under which the SDKs are published.

// publishedName matches a name that PyPI and RubyGems accept.
var publishedName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`)

// tomlSetting is a key of a TOML file with the names of its tables before it,
// such as package.name. The value has no quotes around it.
type tomlSetting struct {
	line       int
	key, value string
}

// tomlSettings returns the settings of a TOML file. The value of a list or a
// table is its text, on one line and without its comments.
func tomlSettings(file, src string) []tomlSetting {
	var settings []tomlSetting
	table := ""
	plain := strings.NewReplacer(" ", "", "\t", "", "\r", "", `"`, "", "'", "")
	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); i++ {
		number := i + 1
		line, open := tomlLine(file, number, lines[i])
		if line == "" {
			continue
		}
		for open > 0 {
			if i++; i == len(lines) {
				sdkFail(file, number, "a value has no end")
			}
			more, opened := tomlLine(file, i+1, lines[i])
			line += " " + more
			open += opened
		}
		key, value, _ := strings.Cut(line, "=")
		key, value = plain.Replace(key), strings.TrimSpace(value)
		if strings.HasPrefix(key, "[") {
			table = strings.Trim(key, "[]")
			continue
		}
		if table != "" {
			key = table + "." + key
		}
		if n := len(value) - 1; n > 0 && value[0] == value[n] && (value[0] == '"' || value[0] == '\'') {
			value = value[1:n]
		}
		settings = append(settings, tomlSetting{number, key, value})
	}
	return settings
}

// tomlLine returns a line without its comment, and how many more brackets it
// opens than it closes.
func tomlLine(file string, number int, line string) (text string, open int) {
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case '#':
			return strings.TrimSpace(line[:i]), open
		case '[', '{':
			open++
		case ']', '}':
			open--
		case '"', '\'':
			if strings.HasPrefix(line[i:], strings.Repeat(string(c), 3)) {
				sdkFail(file, number, "a text in three quotes, which the guard does not read")
			}
			for i++; i < len(line) && line[i] != c; i++ {
				if c == '"' && line[i] == '\\' {
					i++
				}
			}
			if i >= len(line) {
				sdkFail(file, number, "a text has no end")
			}
		}
	}
	return strings.TrimSpace(line), open
}

// Python.

const (
	pythonManifest = "pyproject.toml"
	pythonSetup    = "setup.py"
	// pythonBackend is the tool that builds the wheel, and pythonPackages the
	// setting that puts the whole directory objstore into it.
	pythonBackend  = "poetry.core.masonry.api"
	pythonPackages = `[{include="objstore"}]`
	// pythonFound is the same for a build with setup.py.
	pythonFound = `find_packages(exclude = ["tests", "tests.*"])`
)

// The settings that do not decide which modules a build puts into the
// distribution: those of Poetry, and the arguments of setup.
var (
	poetryInert = []string{
		"authors", "classifiers", "dependencies", settingDescription, "dev-dependencies", "documentation", "extras", "group", "homepage",
		"keywords", "license", "maintainers", "name", "plugins", "readme", "repository", "scripts", "source", "urls", "version",
	}
	setupInert = []string{
		"author", "author_email", "classifiers", settingDescription, "entry_points", "extras_require", "install_requires", "keywords",
		"license", "long_description", "long_description_content_type", "maintainer", "maintainer_email", "name", "project_urls",
		"python_requires", "url", "version",
	}
)

// pythonIdentity returns the line for the name under which a caller installs
// the distribution. A build reads it from the table project or tool.poetry of
// pyproject.toml, and an older tool from setup.py, so all of them must agree.
// The second line holds the supported Python versions.
func pythonIdentity(fsys fs.FS) []string {
	if _, err := fs.Stat(fsys, pythonManifest); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	name := ""
	for _, setting := range tomlSettings(pythonManifest, sdkRead(fsys, pythonManifest)) {
		key, value := setting.key, setting.value
		named := key == "project.name" || key == "tool.poetry.name"
		switch {
		case slices.Contains([]string{"project", "tool", "tool.poetry"}, key),
			strings.HasPrefix(key, "project.name."), strings.HasPrefix(key, "tool.poetry.name."),
			named && !publishedName.MatchString(value):
			sdkFail(pythonManifest, setting.line, "the guard cannot tell the name of the distribution: %s = %s", key, value)
		case named && name != "" && name != value:
			sdkFail(pythonManifest, setting.line, "the distribution has the names %s and %s", name, value)
		case named:
			name = value
		}
	}
	if name == "" {
		sdkFail(pythonManifest, 0, "the distribution has no name")
	}
	if _, err := fs.Stat(fsys, pythonSetup); !errors.Is(err, fs.ErrNotExist) {
		if other := pythonSetupName(fsys); other != name {
			sdkFail(pythonSetup, 0, "the distribution has the name %s, but %s in %s", other, name, pythonManifest)
		}
	}
	return []string{"distribution name " + name, pythonRuntime(fsys)}
}

// pythonSetupCalls returns the arguments of each call of setup in setup.py.
func pythonSetupCalls(fsys fs.FS) [][]*sdkReader {
	var calls [][]*sdkReader
	for r := newReader(fsys, pythonSetup, python); !r.done(); {
		if r.next() == "setup" && r.peek() == "(" {
			calls = append(calls, r.split(r.group("a call of setup"), ","))
		}
	}
	return calls
}

// pythonSetupName returns the name that setup.py gives to the one call of setup.
func pythonSetupName(fsys fs.FS) string {
	var names []string
	for _, arguments := range pythonSetupCalls(fsys) {
		for _, argument := range arguments {
			whole := *argument
			if !argument.accept("name") {
				continue
			}
			argument.expect("=", "the name of the distribution")
			if len(argument.tokens) != 1 || !argument.tokens[0].quoted {
				whole.refuse("the name of the distribution")
			}
			names = append(names, strings.Trim(argument.next(), `"'`))
		}
	}
	if len(names) != 1 {
		sdkFail(pythonSetup, 0, "the file gives %d names to the distribution, not one", len(names))
	}
	return names[0]
}

// pythonPackaged checks that a build puts every module below objstore into the
// distribution, because pythonAPI lists them from the source. It knows the
// settings that the SDK uses, and refuses any other that can leave a module out.
func pythonPackaged(fsys fs.FS) {
	if _, err := fs.Stat(fsys, pythonManifest); errors.Is(err, fs.ErrNotExist) {
		return
	}
	backend, packages := "", ""
	for _, setting := range tomlSettings(pythonManifest, sdkRead(fsys, pythonManifest)) {
		poetry, isPoetry := strings.CutPrefix(setting.key, "tool.poetry.")
		poetry, _, _ = strings.Cut(poetry, ".")
		switch {
		case setting.key == "build-system.build-backend":
			backend = setting.value
		case setting.key == "tool.poetry.packages":
			packages = strings.NewReplacer(" ", "", "\t", "", "'", `"`).Replace(setting.value)
			packages = strings.Replace(packages, "},]", "}]", 1)
		case strings.HasPrefix(setting.key, "build-system") && setting.key != "build-system.requires",
			isPoetry && !slices.Contains(poetryInert, poetry):
			sdkFail(pythonManifest, setting.line, "the guard cannot tell which modules the wheel holds: %s = %s", setting.key, setting.value)
		}
	}
	if backend != pythonBackend {
		sdkFail(pythonManifest, 0, "the guard cannot tell which modules the wheel holds: the build backend is %q, not %s", backend, pythonBackend)
	}
	if packages != pythonPackages {
		sdkFail(pythonManifest, 0, "the guard cannot tell which modules the wheel holds: tool.poetry.packages is %q, not %s", packages, pythonPackages)
	}
	if _, err := fs.Stat(fsys, pythonSetup); errors.Is(err, fs.ErrNotExist) {
		return
	}
	found := false
	for _, arguments := range pythonSetupCalls(fsys) {
		for _, argument := range arguments {
			whole := *argument
			name := argument.next()
			if name == "packages" && argument.accept("=") && pythonValue(argument.tokens) == pythonFound {
				found = true
			} else if !slices.Contains(setupInert, name) {
				whole.refuse("the modules of the distribution")
			}
		}
	}
	if !found {
		sdkFail(pythonSetup, 0, "the file names no packages")
	}
	for _, file := range sdkFiles(fsys, "objstore", ".py") { // find_packages needs this file in each directory
		if init := path.Join(path.Dir(file), "__init__.py"); !fileExists(fsys, init) {
			sdkFail(pythonSetup, 0, "the distribution lacks %s, because there is no %s", file, init)
		}
	}
}

func fileExists(fsys fs.FS, file string) bool {
	_, err := fs.Stat(fsys, file)
	return err == nil
}

// pythonAPI lists every module of the package without a leading underscore,
// and the names the package itself exports, what the generated code in proto
// offers, and the name of the distribution.
func pythonAPI(fsys fs.FS) []string {
	identity := pythonIdentity(fsys)
	var lines []string
	pkg := &pythonPackage{fsys: fsys, bound: map[string]map[string][]pythonBinding{}}
	for _, file := range sdkFiles(fsys, "objstore", ".py", "objstore/proto") {
		module := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(file, "objstore/"), ".py"), "/", ".")
		p := &pythonReader{file: file, lines: pythonLines(file, sdkRead(fsys, file)), pkg: pkg}
		switch {
		case module == "__init__":
			p.exports()
		case strings.HasPrefix(module, "_"):
			continue
		default:
			p.block(module+".", 0, pythonModule)
		}
		lines = append(lines, p.out...)
	}
	if lines = append(lines, pythonStubs(fsys)...); len(lines) == 0 { // a distribution alone is no API
		return nil
	}
	pythonPackaged(fsys)
	return append(lines, identity...)
}

type pythonScope int

const (
	pythonModule pythonScope = iota
	pythonClass
	pythonEnum
	// pythonBranch is the body of a try or if statement.
	pythonBranch
)

// pythonTypeCall matches a call that makes a class, whose names are values.
var pythonTypeCall = regexp.MustCompile(`^([\w.]+\.)?(namedtuple|NamedTuple|TypedDict|Enum|type|make_dataclass|create_model)\(`)

// pythonLimitedType matches a value that is a type with constraints. A field
// shows only the name of such a type. The other form is a call of Field under
// the name of its module, whose arguments nothing would read.
var pythonLimitedType = regexp.MustCompile(`^([\w.]+\.)?(Annotated\[|con(bytes|date|decimal|float|frozenset|int|list|set|str)\()|^[\w.]+\.Field\(`)

// pythonFieldAlias matches an import that gives Field another name.
var pythonFieldAlias = regexp.MustCompile(`^from .*\bField as `)

// pythonInert holds the arguments of Field that change neither what a model
// accepts nor what it holds.
var pythonInert = []string{"deprecated", settingDescription, "examples", "json_schema_extra", "title"}

// pythonModelConfig is the name that holds the configuration of a model.
const pythonModelConfig = "model_config"

type pythonDecorator struct {
	name      string
	arguments *sdkReader
}

type pythonReader struct {
	file  string
	lines []*sdkReader
	out   []string
	// pkg says what the imported names of the file stand for. The reader of a
	// generated file has none.
	pkg *pythonPackage
}

// pythonLines joins the tokens of each logical line, without the backslashes
// that only join two lines.
func pythonLines(file, src string) []*sdkReader {
	var lines []*sdkReader
	r := &sdkReader{file: file, lang: python, tokens: lex(file, src, python)}
	for !r.done() {
		n := 0
		for {
			if t := r.tokens[n]; !t.quoted && slices.Contains([]string{"(", "[", "{"}, t.text) {
				n = r.match(n, false)
			}
			last := r.tokens[n]
			n++
			lastLine := last.line + strings.Count(last.text, "\n")
			if n == len(r.tokens) || last.text != `\` && r.tokens[n].line > lastLine {
				break
			}
		}
		joins := func(t sdkToken) bool { return !t.quoted && t.text == `\` }
		if tokens := slices.DeleteFunc(slices.Clone(r.tokens[:n]), joins); len(tokens) > 0 {
			lines = append(lines, r.inside(tokens))
		}
		r.tokens = r.tokens[n:]
	}
	return lines
}

func (p *pythonReader) add(format string, args ...any) {
	p.out = append(p.out, strings.TrimSpace(fmt.Sprintf(format, args...)))
}

// exports reads __init__.py, where only imports from the package export names.
// Each has a line with the declaration it stands for.
func (p *pythonReader) exports() {
	for _, l := range p.lines {
		switch {
		case l.tokens[0].quoted:
		case l.peek() == importFrom:
			module, names := pythonImport(l)
			for _, name := range names {
				p.add("%s export %s", name.exported, p.pkg.target(module, name.imported))
			}
		case l.accept("__all__"):
			// `from package import *` takes exactly these names.
			l.expect("=", "the export list")
			names := l.group("the export list")
			l.end("the export list")
			for _, name := range l.split(names, ",") {
				value := name.next()
				if !strings.HasPrefix(value, `"`) && !strings.HasPrefix(value, "'") {
					name.fail("a name in the export list")
				}
				name.end("the export list")
				p.add("%s listed", strings.Trim(value, `"'`))
			}
		case l.peek() == "__version__":
		default:
			l.fail("an export")
		}
	}
}

// pythonName is a name that a module imports, and the name it gets there.
type pythonName struct{ imported, exported string }

// pythonImport reads `from module import names`. The module has its full name,
// also when the source gives it relative to the file.
func pythonImport(l *sdkReader) (module string, names []pythonName) {
	l.expect(importFrom, "an import")
	module = typeText(l.until(false, "import"))
	if name := strings.TrimLeft(module, "."); name != module {
		dir := path.Dir(l.file)
		for range len(module) - len(name) - 1 {
			dir = path.Dir(dir)
		}
		module = strings.TrimSuffix(strings.ReplaceAll(dir, "/", ".")+"."+name, ".")
	}
	l.expect("import", "an import")
	list := l.tokens
	if l.peek() == "(" {
		list = l.group("an import")
		l.end("an import")
	}
	for _, name := range l.split(list, ",") {
		imported := name.name("an import")
		exported := imported
		if name.accept("as") {
			exported = name.name("an import")
		}
		name.end("an import")
		names = append(names, pythonName{imported, exported})
	}
	return module, names
}

// pythonBinding is one meaning that a module gives to a name: the name of
// another module, that module itself when name is empty, or a declaration of
// its own when module is empty too.
type pythonBinding struct{ module, name string }

// pythonPackage finds what the names in the modules of the package stand for.
type pythonPackage struct {
	fsys fs.FS
	// bound holds the names of each file that was read.
	bound map[string]map[string][]pythonBinding
}

// file returns the file of a module of the package.
func (k *pythonPackage) file(module string) (file string, ok bool) {
	if module != "objstore" && !strings.HasPrefix(module, "objstore.") {
		return "", false
	}
	dir := strings.ReplaceAll(module, ".", "/")
	for _, file := range []string{dir + ".py", dir + "/__init__.py"} {
		if _, err := fs.Stat(k.fsys, file); err == nil {
			return file, true
		}
	}
	return "", false
}

// bindings returns what each name at the top of a file stands for, in all the
// branches there.
func (k *pythonPackage) bindings(file string) map[string][]pythonBinding {
	if bound := k.bound[file]; bound != nil {
		return bound
	}
	bound := map[string][]pythonBinding{}
	add := func(name string, b pythonBinding) {
		if !slices.Contains(bound[name], b) {
			bound[name] = append(bound[name], b)
		}
	}
	p := &pythonReader{file: file, lines: pythonLines(file, sdkRead(k.fsys, file))}
	for len(p.lines) > 0 {
		l := p.lines[0]
		p.lines = p.lines[1:]
		switch first := l.tokens[0]; {
		case first.quoted:
		case first.text == importFrom:
			from, names := pythonImport(l)
			for _, n := range names {
				add(n.exported, pythonBinding{from, n.imported})
			}
		case l.accept("import"):
			for _, item := range l.split(l.tokens, ",") {
				module := typeText(item.until(false, "as"))
				if item.accept("as") {
					add(item.name("an import"), pythonBinding{module: module})
				} else { // it binds the first part, which leads to the rest
					top, _, _ := strings.Cut(module, ".")
					add(top, pythonBinding{module: top})
				}
				item.end("an import")
			}
		case slices.Contains([]string{keywordAsync, "def", keywordClass}, first.text):
			l.accept(keywordAsync)
			l.next()
			add(l.peek(), pythonBinding{})
			p.skipBody(first.col)
		case len(l.tokens) > 1 && (l.tokens[1].text == "=" || l.tokens[1].text == ":"):
			add(first.text, pythonBinding{})
		}
	}
	k.bound[file] = bound
	return bound
}

// target returns the declaration that a name of a module stands for, as
// objstore.module.Name. It follows the imports from one module of the package
// to the next. A name that the branches of a module bind in more than one way
// has each target. seen holds the names on the way.
func (k *pythonPackage) target(module, name string, seen ...string) string {
	symbol := module + "." + name
	if _, ok := k.file(symbol); ok {
		return symbol // a module
	}
	if module != "objstore" && !strings.HasPrefix(module, "objstore.") {
		return symbol
	}
	file, ok := k.file(module)
	if !ok { // reading it fails, with its name
		file = strings.ReplaceAll(module, ".", "/") + "/__init__.py"
	}
	if slices.Contains(seen, symbol) {
		sdkFail(file, 0, "the import of %s leads back to itself", symbol)
	}
	seen = append(seen, symbol)
	var targets []string
	for _, b := range k.bindings(file)[name] {
		target := symbol
		if b.name != "" {
			target = k.target(b.module, b.name, seen...)
		} else if b.module != "" {
			target = b.module
		}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	if len(targets) == 0 {
		sdkFail(file, 0, "it does not declare %s, which another module imports", name)
	}
	return strings.Join(targets, " or ")
}

// resolved replaces each imported name in tokens by what it stands for, because
// the import can change while the name stays. A name that the file declares
// itself and one that is built in stay as they are.
func (p *pythonReader) resolved(tokens []sdkToken) []sdkToken {
	if p.pkg == nil {
		return tokens
	}
	module := strings.ReplaceAll(strings.TrimSuffix(p.file, ".py"), "/", ".")
	bound := p.pkg.bindings(p.file)
	is := func(i int, text string) bool {
		return i >= 0 && i < len(tokens) && !tokens[i].quoted && tokens[i].text == text
	}
	var out []sdkToken
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		imported := slices.ContainsFunc(bound[t.text], func(b pythonBinding) bool { return b.module != "" })
		if t.quoted || !imported || is(i-1, ".") || is(i+1, "=") { // a member or a keyword
			out = append(out, t)
			continue
		}
		t.text = p.pkg.target(module, t.text)
		for is(i+1, ".") && i+2 < len(tokens) && !strings.HasPrefix(t.text, "objstore.proto") {
			if _, ok := p.pkg.file(t.text); !ok {
				break
			}
			t.text = p.pkg.target(t.text, tokens[i+2].text)
			i += 2
		}
		out = append(out, t)
	}
	return out
}

func pythonPrivate(name string) bool {
	return strings.HasPrefix(name, "_") && !(strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__"))
}

// skipBody drops the lines that belong to a statement at indent.
func (p *pythonReader) skipBody(indent int) {
	for len(p.lines) > 0 && p.lines[0].tokens[0].col > indent {
		p.lines = p.lines[1:]
	}
}

func (p *pythonReader) block(prefix string, indent int, scope pythonScope) {
	var decorators []pythonDecorator
	for len(p.lines) > 0 {
		l := p.lines[0]
		switch col := l.tokens[0].col; {
		case col < indent:
			return
		case col > indent:
			l.fail("an indented line")
		}
		p.lines = p.lines[1:]
		declares := scope != pythonBranch
		switch first := l.peek(); {
		case pythonFieldAlias.MatchString(typeText(l.tokens)):
			l.fail("an import of Field")
		case (first == "import" || first == importFrom) && (scope == pythonClass || scope == pythonEnum):
			l.fail("an import in a class")
		case l.tokens[0].quoted, first == "import", first == importFrom, first == "pass", first == ellipsis:
		case first == "@" && declares:
			l.next()
			decorators = append(decorators, pythonDecorator{typeText(l.until(false, "(")), l})
			continue
		case first == keywordClass && declares:
			if decorators != nil {
				l.fail("a decorated class")
			}
			if scope == pythonClass && len(l.tokens) > 1 && l.tokens[1].text == "Config" {
				l.fail("a model configuration")
			}
			p.class(prefix, indent, l)
		case (first == "def" || first == keywordAsync) && declares:
			p.function(prefix, indent, scope, decorators, l)
			p.skipBody(indent)
		case slices.Contains([]string{"try", "except", "else", "finally", "if"}, first) &&
			(scope == pythonModule || scope == pythonBranch):
			if len(p.lines) == 0 || p.lines[0].tokens[0].col <= indent {
				l.fail("a branch")
			}
			p.block(prefix, p.lines[0].tokens[0].col, pythonBranch)
		default:
			p.assignment(prefix, scope, l)
		}
		decorators = nil
	}
}

func (p *pythonReader) class(prefix string, indent int, l *sdkReader) {
	l.next()
	name := l.name("a class")
	var bases []string
	if l.peek() == "(" {
		for _, base := range l.split(l.group("a class"), ",") {
			if len(base.tokens) > 1 && base.tokens[1].text == "=" && base.peek() != "metaclass" {
				base.fail("a class") // it configures a model
			}
			bases = append(bases, typeText(p.resolved(base.tokens)))
		}
	}
	if l.peek() != ":" {
		l.fail("a class")
	}
	if pythonPrivate(name) {
		p.skipBody(indent)
		return
	}
	p.add("%s%s class", prefix, name)
	for _, base := range bases {
		if pythonPrivate(base[strings.LastIndexByte(base, '.')+1:]) {
			sdkFail(p.file, l.tokens[0].line, "the public class %s has the private base %s", name, base)
		}
		p.add("%s%s extends %s", prefix, name, base)
	}
	l.next()
	if !l.done() { // the body is on the same line
		if l.peek() != "pass" && l.peek() != ellipsis {
			l.fail("a class body")
		}
		return
	}
	if len(p.lines) == 0 || p.lines[0].tokens[0].col <= indent {
		l.fail("a class body")
	}
	scope := pythonClass
	if slices.Contains(bases, "Enum") || slices.Contains(bases, "enum.Enum") {
		scope = pythonEnum
	}
	p.block(prefix+name+".", p.lines[0].tokens[0].col, scope)
}

func (p *pythonReader) function(prefix string, indent int, scope pythonScope, decorators []pythonDecorator, l *sdkReader) {
	kind := "function"
	if scope != pythonModule {
		kind = "method"
	}
	receiver := scope != pythonModule
	async := l.accept(keywordAsync)
	l.expect("def", "a function")
	name := l.name("a function")
	for _, decorator := range decorators {
		switch decorator.name {
		case "retry": // it keeps the parameters
		case "model_validator", "field_validator": // a model with it can refuse more values
			p.known("a validator", decorator.arguments)
			p.add("%s%s required-validator %s %s", prefix, decorator.name, name, p.valueOf(decorator.arguments.tokens))
		case "property":
			kind = "property"
		case "staticmethod":
			kind, receiver = "static-method", false
		case "classmethod":
			kind = "class-method"
		case name + ".setter":
			kind = "setter"
		default:
			sdkFail(p.file, l.tokens[0].line, "unknown decorator %q", decorator.name)
		}
	}
	if async {
		kind = "async-" + kind
	}
	parameters := l.split(l.group("a function"), ",")
	if pythonPrivate(name) {
		return
	}
	symbol := prefix + name
	p.add("%s %s", symbol, kind)
	if l.accept("->") {
		result := p.typeOf(l.until(false, ":"))
		// Nobody reads the result of a constructor or a setter, and a setter
		// has the symbol of its property.
		if name != "__init__" && !strings.HasSuffix(kind, "setter") {
			p.add("%s returns %s", symbol, result)
		}
	}
	if receiver {
		if len(parameters) == 0 {
			l.fail("a method without self")
		}
		if name == "__init__" {
			l.expect(":", "a constructor")
			p.constructor(prefix, parameters[0].peek(), indent, l)
		}
		parameters = parameters[1:]
	}
	// An annotation has a line of its own, so adding one is an addition.
	annotation := func(param *sdkReader, symbol string) {
		if param.accept(":") {
			p.add("%s type %s", symbol, p.typeOf(param.until(false, "=")))
		}
	}
	position, keywordOnly := 0, false
	for _, param := range parameters {
		switch {
		case param.accept("**"):
			p.add("%s.** keywords", symbol)
			param.name("a parameter")
			annotation(param, symbol+".**")
			continue
		case param.accept("*"):
			keywordOnly = true
			if !param.done() {
				p.add("%s.* arguments", symbol)
				param.name("a parameter")
				annotation(param, symbol+".*")
			}
			continue
		}
		name := param.name("a parameter")
		if keywordOnly {
			annotation(param, symbol+"."+name+":")
		} else {
			annotation(param, fmt.Sprintf("%s.%d", symbol, position+1))
		}
		required := !param.accept("=")
		if required {
			param.end("a parameter")
		}
		if keywordOnly {
			symbol := symbol + "." + name + ":"
			p.add("%s %s", symbol, requiredIf(required, "keyword-parameter"))
			p.defaultOf(symbol, param)
			continue
		}
		position++
		symbol := fmt.Sprintf("%s.%d", symbol, position)
		p.add("%s %s %s", symbol, requiredIf(required, "parameter"), name)
		p.defaultOf(symbol, param)
	}
}

// defaultOf adds the line of the default that value holds. It says what a
// caller gets that leaves the parameter or field out, so a changed default is
// incompatible.
func (p *pythonReader) defaultOf(symbol string, value *sdkReader) {
	if value.done() {
		return
	}
	p.known("a default", value)
	p.add("%s default %s", symbol, p.valueOf(value.tokens))
}

// known refuses a value that holds a plain name, which can stand for another
// value without a change here. Only the members of a class or module and the
// results of a call are read.
func (p *pythonReader) known(what string, value *sdkReader) {
	text := func(i int) string {
		if i < 0 || i >= len(value.tokens) || value.tokens[i].quoted {
			return ""
		}
		return value.tokens[i].text
	}
	for i := range value.tokens {
		first, _ := utf8.DecodeRuneInString(text(i))
		prefix := i+1 < len(value.tokens) && value.tokens[i+1].quoted // of a string
		if (first == '_' || unicode.IsLetter(first)) && !prefix && !slices.Contains([]string{"None", "True", "False"}, text(i)) &&
			text(i-1) != "." && !slices.Contains([]string{".", "(", "="}, text(i+1)) {
			value.fail(what)
		}
	}
}

// pythonValue writes a value in one way, whatever its line breaks, spaces and
// quotes are.
func pythonValue(value []sdkToken) string { return typeText(pythonQuotes(value)) }

// valueOf writes a value as pythonValue does, with what its names stand for.
func (p *pythonReader) valueOf(value []sdkToken) string {
	return typeText(p.resolved(pythonQuotes(value)))
}

// pythonQuotes puts each string of a value in double quotes.
func pythonQuotes(value []sdkToken) []sdkToken {
	tokens := slices.Clone(value)
	for i, t := range tokens {
		if t.quoted && !strings.Contains(t.text, `"`) && !strings.Contains(t.text, `\`) {
			tokens[i].text = `"` + strings.Trim(t.text, "'") + `"`
		}
	}
	return tokens
}

// typeOf writes an annotation in one way, whatever its line breaks, spaces and
// quotes are.
func (p *pythonReader) typeOf(annotation []sdkToken) string {
	return typeText(p.resolved(p.unquoted(annotation)))
}

// unquoted replaces each forward reference in an annotation by the tokens in
// its quotes. The strings in Literal, and those after the type in Annotated,
// are values and stay.
func (p *pythonReader) unquoted(annotation []sdkToken) []sdkToken {
	var tokens []sdkToken
	r := &sdkReader{file: p.file, lang: python, tokens: annotation}
	for !r.done() {
		t := r.tokens[0]
		r.tokens = r.tokens[1:]
		if t.quoted {
			text := strings.Trim(t.text, t.text[:1])
			tokens = append(tokens, p.unquoted(lex(p.file, text, python))...)
			continue
		}
		tokens = append(tokens, t)
		if t.text != "Literal" && t.text != "Annotated" || r.peek() != "[" {
			continue
		}
		n := r.match(0, false)
		values := r.inside(r.tokens[1:n])
		tokens = append(tokens, r.tokens[0])
		if t.text == "Annotated" {
			tokens = append(tokens, p.unquoted(values.until(false, ","))...)
		}
		tokens = append(tokens, pythonQuotes(values.tokens)...)
		tokens = append(tokens, r.tokens[n])
		r.tokens = r.tokens[n+1:]
	}
	return tokens
}

// constructor lists the public fields that __init__ assigns on self, its first
// parameter. first holds what follows the colon on the line of the def.
func (p *pythonReader) constructor(prefix, self string, indent int, first *sdkReader) {
	body := []*sdkReader{first}
	for _, l := range p.lines {
		if l.tokens[0].col <= indent {
			break
		}
		body = append(body, l)
	}
	for _, l := range body {
		text := func(i int) string {
			if i < 0 || i >= len(l.tokens) {
				return ""
			}
			return l.tokens[i].text
		}
		for i := range l.tokens {
			if text(i) == "setattr" || text(i) == "__dict__" {
				l.fail("a field set by its name")
			}
			if text(i) != self || text(i-1) == "." || text(i+1) != "." {
				continue
			}
			assigned := false
			switch text(i + 3) {
			case "=":
				assigned = text(i+4) != "=" // a comparison
			case ":": // an annotation when it starts the line, else the end of a condition
				rest := l.inside(l.tokens[i+4:])
				rest.until(false, "=")
				assigned = i == 0 && !rest.done()
			case ",":
				if i == 0 {
					l.fail("a field")
				}
			}
			if name := text(i + 2); assigned && !pythonPrivate(name) {
				p.add("%s%s attribute", prefix, name)
			}
		}
	}
}

// assignment reads a constant, an enum value or a field. A field of a model
// is also a keyword of its constructor, which refuses a value of another type
// than the annotated one.
func (p *pythonReader) assignment(prefix string, scope pythonScope, l *sdkReader) {
	name := l.name("a statement")
	annotated := l.accept(":")
	fieldType := ""
	if annotated {
		fieldType = p.typeOf(l.until(false, "="))
	}
	assigned := l.accept("=")
	if !annotated && !assigned {
		l.fail("a statement")
	}
	required := !assigned
	value := typeText(l.tokens)
	given, factory := l.inside(l.tokens), ""
	if !pythonPrivate(name) && pythonTypeCall.MatchString(value) {
		l.fail("a type")
	}
	if pythonLimitedType.MatchString(value) {
		l.fail("a type with constraints")
	}
	var constraints []string
	if l.accept("Field") {
		arguments := l.split(l.group("a field"), ",")
		l.end("a field")
		required = true
		given = l.inside(nil)
		for i, argument := range arguments {
			keyword := len(argument.tokens) > 1 && argument.tokens[1].text == "="
			switch {
			case strings.HasPrefix(argument.peek(), "*"), keyword && strings.HasSuffix(argument.peek(), "alias"):
				argument.fail("a field")
			case keyword && argument.peek() == "default_factory":
				required = false
				factory = p.valueOf(argument.tokens[2:])
			case keyword && argument.peek() == "default":
				given = l.inside(argument.tokens[2:])
				required = pythonNoDefault(given.tokens)
			case i == 0 && !keyword:
				given = argument
				required = pythonNoDefault(given.tokens)
			case !keyword:
				argument.fail("a field")
			case !slices.Contains(pythonInert, argument.peek()):
				limit := l.inside(argument.tokens[2:])
				p.known("a constraint", limit)
				constraints = append(constraints, argument.peek()+" required-constraint "+p.valueOf(limit.tokens))
			}
		}
	}
	switch {
	case pythonPrivate(name):
	case scope == pythonEnum:
		p.add("%s%s value %s", prefix, name, value)
	case scope == pythonClass && name == pythonModelConfig:
		p.known("a model configuration", given)
		p.add("%s%s constant", prefix, name)
		p.add("%s%s required-configuration %s", prefix, name, p.valueOf(given.tokens))
	case scope == pythonClass && annotated:
		for _, constraint := range constraints {
			p.add("%s%s.%s", prefix, name, constraint)
		}
		p.add("%s%s %s %s", prefix, name, requiredIf(required, "field"), fieldType)
		switch {
		case factory != "":
			p.add("%s%s default-factory %s", prefix, name, factory)
		case !required:
			p.defaultOf(prefix+name, given)
		}
	default:
		p.add("%s%s constant", prefix, name)
	}
}

// pythonNoDefault reports whether the value in place of the default of a model
// field says that the field has none.
func pythonNoDefault(value []sdkToken) bool {
	return slices.Contains([]string{ellipsis, "Ellipsis"}, typeText(value))
}

// Ruby.

var (
	rubyScope     = regexp.MustCompile(`^(class|module)\s+([A-Z]\w*)(?:\s*<\s*([A-Z][\w:]*))?(\s*;\s*end)?$`)
	rubyMethod    = regexp.MustCompile(`^def\s+((?:self\.)?[A-Za-z_]\w*[?!=]?|(?:self\.)?(?:\[\]=?|==|<=>))\s*(\(.*\))?(\s*;\s*end)?$`)
	rubyConstant  = regexp.MustCompile(`^([A-Z]\w*)\s*=[^=]`)
	rubyTypeCall  = regexp.MustCompile(`=\s*(Struct|Class|Module|Data)\.(new|define)\b`)
	rubyAttribute = regexp.MustCompile(`^attr_(accessor|reader|writer)\s+(.+)$`)
	rubyMixin     = regexp.MustCompile(`^(include|extend|prepend)\s+([A-Z][\w:]*)$`)
	rubyAlias     = regexp.MustCompile(`^alias(?:_method)?\s+:?([\w?!]+),?\s+:?([\w?!]+)$`)
	rubyRequire   = regexp.MustCompile(`^require(_relative)?\s+["']([^"']+)["']$`)
	rubyClause    = regexp.MustCompile(`^(rescue|ensure|else)\b`)
	// rubyWords matches a list of words or symbols that needs no quotes.
	rubyWords = regexp.MustCompile(`^%([wi])\[([^\[\]#\\]*)\](?:\.freeze)?\s*(?:#.*)?$`)
)

type rubyBlock struct {
	prefix  string
	indent  int
	private bool
	// method is set for the body of a method, which declares nothing.
	method bool
}

// rubyEntry is the file that `require "objstore"` loads, and rubyStubDir holds
// the generated code.
const (
	rubyEntry   = "lib/objstore.rb"
	rubyStubDir = "lib/objstore/proto"
	rubyGemspec = "objstore.gemspec"
	// rubyVersion is the constant that every release changes.
	rubyVersion = "ObjectStore.VERSION"
)

// rubyIdentity returns the line for the name under which a caller installs the
// gem. The specification must set it once, as a string on a line of its own.
// Any other use of the name can change it. The second line holds the supported
// Ruby versions.
func rubyIdentity(fsys fs.FS) []string {
	if _, err := fs.Stat(fsys, rubyGemspec); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	name := ""
	r := newReader(fsys, rubyGemspec, ruby)
	for !r.done() {
		if r.next() != "." || !r.accept("name") {
			continue
		}
		at := *r
		if name != "" || !r.accept("=") || r.done() || !r.tokens[0].quoted {
			at.fail("the name of the gem")
		}
		line := r.tokens[0].line
		name = strings.Trim(r.next(), `"'`)
		if !publishedName.MatchString(name) || !r.done() && (r.tokens[0].line == line || r.peek() == ".") {
			at.fail("the name of the gem")
		}
	}
	if name == "" {
		sdkFail(rubyGemspec, 0, "the gem has no name")
	}
	return []string{"gem name " + name, rubyRuntime(fsys)}
}

// rubyAPI lists what the gem loads from its entry point on, what the generated
// code in proto offers that it loads, and the name of the gem. The source is
// read by its indentation: a declaration ends at the "end" below its first
// letter, and a class has its members two spaces deeper.
func rubyAPI(fsys fs.FS) []string {
	identity := rubyIdentity(fsys)
	var lines []string
	loaded := rubyLoaded{FS: fsys, files: []string{rubyEntry}}
	for i := 0; i < len(loaded.files); i++ { // a file adds those it requires
		out, required := rubyFile(fsys, loaded.files[i])
		lines = append(lines, out...)
		for _, file := range required {
			if !slices.Contains(loaded.files, file) {
				loaded.files = append(loaded.files, file)
			}
		}
	}
	if lines = append(lines, rubyStubs(loaded)...); len(lines) == 0 { // a gem alone is no API
		return nil
	}
	rubyPackaged(fsys, loaded.files)
	return append(lines, identity...)
}

var (
	rubySetting      = regexp.MustCompile(`^spec\.(\w+)`)
	rubyFiles        = regexp.MustCompile(`^spec\.files\s*=\s*`)
	rubyFilesTerm    = regexp.MustCompile(`^(?:Dir\.glob\(\s*(?:"([\w./{},*-]+)"|'([\w./{},*-]+)')\s*\)|%w\[([\w./\s-]*)\])\s*`)
	rubyRequirePaths = regexp.MustCompile(`^spec\.require_paths\s*=\s*(?:\[\s*(?:"lib"|'lib')\s*\]|%w\[\s*lib\s*\])\s*(?:#.*)?$`)

	// rubyGemInert holds the settings that change neither which files the gem
	// holds nor where Ruby looks for them.
	rubyGemInert = []string{
		"add_dependency", "add_development_dependency", "authors", settingDescription, "email", "homepage", "license",
		"metadata", "name", "required_ruby_version", "summary", "version",
	}
)

// rubyPackaged checks that the gem holds every file that its entry point loads,
// because rubyAPI reads them from the source, and that Ruby finds them below
// lib. It knows the settings that the SDK uses, and refuses any other.
func rubyPackaged(fsys fs.FS, loaded []string) {
	if !fileExists(fsys, rubyGemspec) {
		return
	}
	var held []*regexp.Regexp
	at := 0
	raw := strings.Split(sdkRead(fsys, rubyGemspec), "\n")
	for i := 0; i < len(raw); i++ {
		number, text := i+1, strings.TrimSpace(raw[i])
		tokens := lex(rubyGemspec, text, ruby)
		for rubyContinues(tokens) && i+1 < len(raw) {
			i++
			text += " " + strings.TrimSpace(raw[i])
			tokens = append(tokens, lex(rubyGemspec, strings.TrimSpace(raw[i]), ruby)...)
		}
		setting := ""
		if m := rubySetting.FindStringSubmatch(text); m != nil {
			setting = m[1]
		}
		places := func(t sdkToken) bool {
			return !t.quoted && slices.Contains([]string{"files", "require_path", "require_paths"}, t.text)
		}
		switch {
		case len(tokens) == 0, text == "end", text == "Gem::Specification.new do |spec|":
		case rubyRequirePaths.MatchString(text):
		case rubyFiles.MatchString(text) && at == 0:
			held, at = rubyHeld(number, text[len(rubyFiles.FindString(text)):]), number
		case !slices.Contains(rubyGemInert, setting), slices.ContainsFunc(tokens, places):
			sdkFail(rubyGemspec, number, "the guard cannot tell which files the gem holds and where Ruby finds them: %s", text)
		}
	}
	for _, file := range loaded {
		if !slices.ContainsFunc(held, func(pattern *regexp.Regexp) bool { return pattern.MatchString(file) }) {
			sdkFail(rubyGemspec, at, "the gem lacks %s, which its entry point loads", file)
		}
	}
}

// rubyHeld reads the sum of lists that the files of the gem are set to, and
// returns a pattern for each name or glob in it.
func rubyHeld(line int, list string) []*regexp.Regexp {
	var held []*regexp.Regexp
	for rest := list; ; {
		m := rubyFilesTerm.FindStringSubmatch(rest)
		if m == nil {
			sdkFail(rubyGemspec, line, "the guard cannot tell which files the gem holds: %s", list)
		}
		for _, glob := range strings.Fields(m[1] + m[2] + m[3]) {
			pattern, err := regexp.Compile(rubyGlob(glob))
			if err != nil {
				sdkFail(rubyGemspec, line, "the glob %q cannot be read: %v", glob, err)
			}
			held = append(held, pattern)
		}
		rest = rest[len(m[0]):]
		if rest == "" || rest[0] == '#' {
			return held
		}
		if rest[0] != '+' {
			sdkFail(rubyGemspec, line, "the guard cannot tell which files the gem holds: %s", list)
		}
		rest = strings.TrimSpace(rest[1:])
	}
}

// rubyGlob writes a glob of Ruby as a regular expression. A wildcard at the
// start of a name does not match a dot there.
func rubyGlob(glob string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(glob); i++ {
		first := i == 0 || strings.IndexByte("/{,", glob[i-1]) >= 0
		switch c := glob[i]; {
		case first && strings.HasPrefix(glob[i:], "**/"):
			b.WriteString(`(?:[^/.][^/]*/)*`)
			i += 2
		case c == '*' && first:
			b.WriteString(`(?:[^/.][^/]*)?`)
		case c == '*':
			b.WriteString(`[^/]*`)
		case c == '{':
			depth++
			b.WriteString(`(?:`)
		case c == '}':
			depth--
			b.WriteString(`)`)
		case c == ',' && depth > 0:
			b.WriteString(`|`)
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return `^(?:` + b.String() + `)$`
}

// rubyLoaded is the source of the gem. A pattern finds only the files in it
// that the gem loads.
type rubyLoaded struct {
	fs.FS
	files []string
}

func (l rubyLoaded) Glob(pattern string) ([]string, error) {
	var found []string
	for _, file := range l.files {
		match, err := path.Match(pattern, file)
		if err != nil {
			return nil, err
		}
		if match {
			found = append(found, file)
		}
	}
	return found, nil
}

// rubyRequired returns the file of the gem that a line of file loads, or "".
// A gem file that `require` names is below lib. Any other is of another gem.
func rubyRequired(fsys fs.FS, file, text string) string {
	m := rubyRequire.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	name := strings.TrimSuffix(m[2], ".rb") + ".rb"
	if m[1] != "" {
		return path.Join(path.Dir(file), name)
	}
	if _, err := fs.Stat(fsys, path.Join("lib", name)); err != nil {
		return ""
	}
	return path.Join("lib", name)
}

// rubyFile returns the declarations of a file and the files that it loads.
// The client loads the generated code in a method, at its first call. No
// other file counts as loaded there, because its names are missing until then.
func rubyFile(fsys fs.FS, file string) (out, required []string) {
	src := sdkRead(fsys, file)
	if path.Dir(file) == rubyStubDir {
		for line := range strings.SplitSeq(src, "\n") {
			if name := rubyRequired(fsys, file, strings.TrimSpace(line)); name != "" {
				required = append(required, name)
			}
		}
		return nil, required
	}
	add := func(format string, args ...any) { out = append(out, strings.TrimSpace(fmt.Sprintf(format, args...))) }
	blocks := []rubyBlock{{indent: -2}}
	raw := strings.Split(src, "\n")
	for i := 0; i < len(raw); i++ {
		number := i + 1
		text := strings.TrimSpace(raw[i])
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		indent := len(raw[i]) - len(strings.TrimLeft(raw[i], " "))
		block := &blocks[len(blocks)-1]
		if indent == block.indent && text == "end" {
			blocks = blocks[:len(blocks)-1]
			continue
		}
		if block.method {
			if indent <= block.indent && !(indent == block.indent && rubyClause.MatchString(text)) {
				sdkFail(file, number, "a method has no end before %q", text)
			}
			if name := rubyRequired(fsys, file, text); path.Dir(name) == rubyStubDir {
				required = append(required, name)
			}
			continue
		}
		if indent != block.indent+2 {
			sdkFail(file, number, "unknown form at %q", text)
		}
		// A declaration goes on while a bracket is open or a comma ends the line.
		tokens := lex(file, text, ruby)
		for rubyContinues(tokens) {
			i++
			if i == len(raw) {
				sdkFail(file, number, "a declaration has no end")
			}
			text += " " + strings.TrimSpace(raw[i])
			tokens = append(tokens, lex(file, strings.TrimSpace(raw[i]), ruby)...)
		}
		public := !block.private
		if m := rubyScope.FindStringSubmatch(text); m != nil {
			symbol := block.prefix + m[2]
			add("%s %s", symbol, m[1])
			if m[3] != "" {
				add("%s extends %s", symbol, m[3])
			}
			if m[4] == "" {
				blocks = append(blocks, rubyBlock{prefix: symbol + ".", indent: indent})
			}
		} else if text == "class << self" {
			blocks = append(blocks, rubyBlock{prefix: block.prefix + "self.", indent: indent})
		} else if m := rubyMethod.FindStringSubmatch(text); m != nil {
			// keywordPrivate does not hide a method defined on self.
			if public || strings.HasPrefix(m[1], "self.") {
				symbol := block.prefix + m[1]
				add("%s method", symbol)
				if m[2] != "" {
					out = append(out, rubyParameters(file, number, symbol, m[2])...)
				}
			}
			if m[3] == "" {
				blocks = append(blocks, rubyBlock{indent: indent, method: true})
			}
		} else if m := rubyAttribute.FindStringSubmatch(text); m != nil {
			for name := range strings.SplitSeq(m[2], ",") {
				name, ok := strings.CutPrefix(strings.TrimSpace(name), ":")
				if !ok {
					sdkFail(file, number, "unknown form of an attribute at %q", text)
				}
				if public && m[1] != "writer" {
					add("%s%s reader", block.prefix, name)
				}
				if public && m[1] != "reader" {
					add("%s%s= writer", block.prefix, name)
				}
			}
		} else if m := rubyMixin.FindStringSubmatch(text); m != nil {
			add("%s %s %s", strings.TrimSuffix(block.prefix, "."), m[1], m[2])
		} else if m := rubyConstant.FindStringSubmatch(text); m != nil && !rubyTypeCall.MatchString(text) {
			out = append(out, rubyContents(file, number, block.prefix+m[1], text)...)
		} else if m := rubyAlias.FindStringSubmatch(text); m != nil {
			if public {
				add("%s%s alias %s", block.prefix, m[1], m[2])
			}
		} else if text == keywordPrivate || text == keywordProtected || text == keywordPublic {
			block.private = text != keywordPublic
		} else if !rubyRequire.MatchString(text) {
			sdkFail(file, number, "unknown form at %q", text)
		} else if name := rubyRequired(fsys, file, text); name != "" {
			required = append(required, name)
		}
	}
	if len(blocks) != 1 {
		sdkFail(file, len(raw), "a declaration has no end")
	}
	return out, required
}

func rubyContinues(tokens []sdkToken) bool {
	depth := 0
	for _, t := range tokens {
		switch {
		case t.quoted:
		case t.text == "(" || t.text == "[" || t.text == "{":
			depth++
		case t.text == ")" || t.text == "]" || t.text == "}":
			depth--
		}
	}
	return depth > 0 || len(tokens) > 0 && tokens[len(tokens)-1].text == ","
}

// rubyTokens reads the text of a declaration that starts at line.
func rubyTokens(file string, line int, text string) *sdkReader {
	r := &sdkReader{file: file, lang: ruby, tokens: lex(file, text, ruby)}
	for i := range r.tokens {
		r.tokens[i].line = line
	}
	return r
}

// rubyContents returns the lines of a constant: its name, and what it holds. A
// list has a line for each entry, because the code of a caller depends on the
// entries that it uses. A new entry is an addition.
func rubyContents(file string, line int, symbol, text string) []string {
	lines := []string{symbol + " constant"}
	if symbol == rubyVersion {
		return lines
	}
	_, value, _ := strings.Cut(text, "=")
	if m := rubyWords.FindStringSubmatch(strings.TrimSpace(value)); m != nil {
		for word := range strings.FieldsSeq(m[2]) {
			if m[1] == "i" {
				word = ":" + word
			} else {
				word = `"` + word + `"`
			}
			lines = append(lines, symbol+" entry "+word)
		}
		return lines
	}
	const what = "a constant"
	r := rubyTokens(file, line, value)
	if n := len(r.tokens) - 2; n > 0 && r.tokens[n].text == "." && r.tokens[n+1].text == "freeze" {
		r.tokens = r.tokens[:n]
	}
	if r.peek() != "[" && r.peek() != "{" {
		return append(lines, symbol+" value "+rubyValue(r, what))
	}
	for _, entry := range r.split(r.group(what), ",") {
		lines = append(lines, symbol+" entry "+rubyValue(entry, what))
	}
	r.end(what)
	return lines
}

// rubyValue writes a value in one way, whatever its spaces and quotes are. It
// refuses a value that calls a method or names a variable, because the result
// can change without a change here. A constant has lines of its own.
func rubyValue(r *sdkReader, what string) string {
	if r.done() {
		r.fail(what)
	}
	for _, t := range r.tokens {
		if t.quoted && t.text[0] == '"' && strings.Contains(t.text, "#{") {
			r.refuse(what)
		}
	}
	var tokens []sdkToken
	source := pythonQuotes(r.tokens)
	for i := 0; i < len(source); i++ {
		t := source[i]
		first, _ := utf8.DecodeRuneInString(t.text)
		name := !t.quoted && (first == '_' || unicode.IsLetter(first))
		key := i+1 < len(source) && source[i+1].text == ":"
		if t.text == ":" && !t.quoted && i+1 < len(source) && source[i+1].col == t.col+1 && source[i+1].word() &&
			(i == 0 || !source[i-1].word()) { // a symbol
			i++
			t.text, t.quoted = ":"+source[i].text, true
		} else if name && !key && !unicode.IsUpper(first) && !slices.Contains([]string{"nil", "true", "false"}, t.text) {
			r.refuse(what)
		}
		tokens = append(tokens, t)
	}
	return typeText(tokens)
}

func rubyParameters(file string, line int, symbol, text string) []string {
	var out []string
	r := rubyTokens(file, line, text)
	// A changed default changes what a caller gets that leaves the parameter out.
	defaultOf := func(symbol string, value *sdkReader) {
		if !value.done() {
			out = append(out, symbol+" default "+rubyValue(value, "a default"))
		}
	}
	position := 0
	for _, param := range r.split(r.group("parameters"), ",") {
		switch {
		case param.accept("**"):
			out = append(out, symbol+".** keywords")
		case param.accept("*"):
			out = append(out, symbol+".* arguments")
		case param.accept("&"):
			out = append(out, symbol+".& block")
		default:
			name := param.name("a parameter")
			switch {
			case param.accept(":"):
				keyword := symbol + "." + name + ":"
				out = append(out, keyword+" "+requiredIf(param.done(), "keyword-parameter"))
				defaultOf(keyword, param)
			default:
				position++
				required := !param.accept("=")
				if required {
					param.end("a parameter")
				}
				positional := fmt.Sprintf("%s.%d", symbol, position)
				out = append(out, positional+" "+requiredIf(required, "parameter")+" "+name)
				defaultOf(positional, param)
			}
		}
	}
	return out
}

// Rust.

const (
	rustManifest  = "Cargo.toml"
	rustBuildFile = "build.rs"
	rustEntry     = "src/lib.rs"
)

// rustGenerated is the body of a module that build.rs generates from the gRPC
// contract. Any other file could declare what the baseline does not list.
const rustGenerated = `include!("proto/objstore.v1.rs");`

// rustName is a name of a package or a library in Cargo.toml.
var rustName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// rustIdentity returns the lines for the name that a caller writes in a path, for
// the one in its Cargo.toml and for the supported Rust versions. It refuses a Cargo.toml that builds the library
// from another file than src/lib.rs, or runs another build script. Without a path, Cargo takes that file, and
// without a name of the library that of the package, with _ for each -.
func rustIdentity(fsys fs.FS) []string {
	if _, err := fs.Stat(fsys, rustManifest); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	names := map[string]string{}
	for _, setting := range tomlSettings(rustManifest, sdkRead(fsys, rustManifest)) {
		key, value := setting.key, setting.value
		switch {
		case key == "lib" || key == "lib.path" && value != rustEntry:
			sdkFail(rustManifest, setting.line, "the library is not built from %s: %s = %s", rustEntry, key, value)
		case key == "package.build" && value != rustBuildFile:
			sdkFail(rustManifest, setting.line, "the code is not generated by %s: %s = %s", rustBuildFile, key, value)
		case key == "package" || strings.HasPrefix(key, "package.name.") || strings.HasPrefix(key, "lib.name."),
			(key == "package.name" || key == "lib.name") && !rustName.MatchString(value):
			sdkFail(rustManifest, setting.line, "the guard cannot tell the name of the crate: %s = %s", key, value)
		case key == "package.name" || key == "lib.name":
			names[key] = value
		}
	}
	name := names["package.name"]
	if name == "" {
		sdkFail(rustManifest, 0, "the package has no name")
	}
	return []string{
		"crate name " + cmp.Or(names["lib.name"], strings.ReplaceAll(name, "-", "_")),
		"crate package " + name,
		rustRuntime(fsys),
	}
}

// rustAPI lists the public modules of the crate, from src/lib.rs on.
func rustAPI(fsys fs.FS) []string {
	identity := rustIdentity(fsys)
	c := &rustCrate{fsys: fsys, types: map[string][]string{}, modules: map[string]*rustModule{}}
	c.bind(newReader(fsys, rustEntry, rust))
	c.items(newReader(fsys, rustEntry, rust), "")
	// An impl block can be in another module than its type.
	for _, m := range c.members {
		switch symbols := c.types[m.owner]; {
		case len(symbols) == 0: // a private type
		case len(symbols) > 1:
			sdkFail(m.file, m.line, "%q names the types %s", m.owner, strings.Join(symbols, " and "))
		case m.kind == "implements" && rustSerialized(m.detail):
			sdkFail(m.file, m.line, "the code of %s for %q decides how it is written", m.detail, m.owner)
		default:
			c.out = append(c.out, m.at(symbols[0]))
		}
	}
	if len(c.out) == 0 {
		return nil
	}
	return append(c.out, identity...)
}

// rustSerialized reports whether a trait, as a derive or an impl names it, is
// one of the two traits of serde.
func rustSerialized(trait string) bool {
	trait, _, _ = strings.Cut(trait, "<")
	trait = trait[strings.LastIndex(trait, ":")+1:]
	return trait == "Serialize" || trait == "Deserialize"
}

// serdeInert holds the arguments of #[serde] that change neither what is
// written nor what is read, and serdeOptional those that only let more be read.
// A type that gets one of serdeStrict no longer reads or writes what it did.
// Any other argument is refused, as it names code that decides the text.
var (
	serdeInert    = []string{"borrow", "crate", "expecting"}
	serdeOptional = []string{"alias", "default", "other"}
	serdeStrict   = []string{
		"content", "deny_unknown_fields", "flatten", "rename", "rename_all", "rename_all_fields", "skip", "skip_deserializing",
		"skip_serializing", "skip_serializing_if", "tag", "transparent", "untagged",
	}
)

// serde lists the arguments of the attributes #[serde] of a type, a variant or
// a field. They set the names that a caller finds in the serialized text. A
// field of a variant has no line, so its attributes are listed at the variant,
// with the name of the field.
func (c *rustCrate) serde(symbol, field string, attributes []*sdkReader) {
	for _, in := range attributes {
		in.next()
		arguments := in.split(in.group("a serde attribute"), ",")
		in.end("a serde attribute")
		for _, argument := range arguments {
			whole := *argument
			name := argument.name("a serde attribute")
			strict := slices.Contains(serdeStrict, name)
			switch {
			case slices.Contains(serdeInert, name):
				continue
			case !strict && !slices.Contains(serdeOptional, name):
				whole.refuse("a serde attribute")
			case argument.accept("="):
				if len(argument.tokens) != 1 || !argument.tokens[0].quoted {
					whole.refuse("a serde attribute")
				}
			case argument.peek() != "(":
				argument.end("a serde attribute")
			}
			// The kind has the name, so the order of the arguments is free.
			c.add(symbol+".serde", requiredIf(strict, name), strings.TrimSpace(field+" "+typeText(argument.tokens)))
		}
	}
}

type rustCrate struct {
	fsys fs.FS
	out  []string
	// types holds the symbols of the public types by their last name.
	types   map[string][]string
	members []rustMember
	// modules holds the names in each module. Without them a type is listed as
	// it is written.
	modules map[string]*rustModule
}

// rustModule says where the names in a module come from.
type rustModule struct {
	file  string
	names map[string][]rustBinding
	// globs holds the modules of which it imports everything.
	globs []rustBinding
	// generated is set for a module whose names the guard does not read.
	generated bool
}

// rustBinding is one meaning of a name in a module. A type and a macro can share a
// name.
type rustBinding struct {
	// path is what an import stands for, and nil for a declaration. It starts
	// with an empty name when it starts at the crates, as ::a::B does.
	path []string
	// open is set for a name that other modules can use.
	open bool
}

type rustMember struct {
	sdkLine
	owner, file string
	line        int
}

type rustAttributes struct {
	test          bool
	exports       bool
	nonExhaustive bool
	// from marks a field that thiserror generates a From impl for.
	from    bool
	derives []string
	// asyncTrait holds the attribute async_trait as it is written. It decides
	// whether the futures of the trait are Send.
	asyncTrait string
	// serde holds each attribute #[serde]. It is read only for a public type.
	serde []*sdkReader
	// path is at the attribute #[path], which gives a module another file. It
	// is nil without one.
	path *sdkReader
}

// rustInert holds the attributes that a condition can add, because they change
// neither the names nor the types of an item. Any other can, as derive,
// non_exhaustive and the attribute macros do, and the API then depends on the
// target or the features.
var rustInert = []string{"allow", "deny", "deprecated", "doc", "expect", "feature", "forbid", "inline", "must_use", "warn"}

func (c *rustCrate) attributes(r *sdkReader) rustAttributes {
	var a rustAttributes
	for r.accept("#") {
		inner := r.accept("!")
		in := r.inside(r.group("an attribute"))
		var text strings.Builder
		for _, t := range in.tokens {
			text.WriteString(t.text)
		}
		written := strings.TrimPrefix(strings.TrimPrefix(text.String(), "::"), "async_trait::")
		if name, _, _ := strings.Cut(written, "("); name == "async_trait" {
			a.asyncTrait = "#[" + written + "]"
			continue
		}
		switch in.peek() {
		case "r": // r#path is another way to write path
			in.refuse("an attribute")
		case "path":
			if inner { // for the modules in this one
				in.refuse("a module file")
			}
			a.path = in
		case "cfg_attr":
			in.next()
			for i, conditional := range in.split(in.group("a condition"), ",") {
				if i > 0 && !slices.Contains(rustInert, conditional.peek()) {
					conditional.fail("a condition")
				}
			}
		case "cfg":
			in.next()
			if inner || typeText(in.tokens) != "(test)" { // inner is for the whole module
				in.fail("a condition")
			}
			a.test = true
		case "derive":
			in.next()
			for _, d := range in.split(in.group("a derive"), ",") {
				a.derives = append(a.derives, c.typeText(d, true))
			}
		case "serde":
			a.serde = append(a.serde, in)
		case "macro_export":
			a.exports = true
		case "non_exhaustive":
			a.nonExhaustive = true
		case importFrom:
			a.from = true
		}
	}
	return a
}

// skip drops the rest of an item: its body, or the text to the semicolon.
func (r *sdkReader) skip() {
	r.until(false, "{", ";")
	if !r.accept(";") {
		r.group("a body")
	}
}

func (c *rustCrate) add(symbol, kind, detail string) {
	c.out = append(c.out, sdkLine{"", kind, detail}.at(symbol))
}

func (c *rustCrate) items(r *sdkReader, prefix string) {
	for !r.done() {
		a := c.attributes(r)
		if r.done() {
			return // attributes of the module itself
		}
		public := r.accept("pub")
		if public && r.peek() == "(" { // pub(crate)
			r.group("a visibility")
			public = false
		}
		public = public && !a.test
		switch item := r.peek(); item {
		case "impl":
			r.next()
			c.impl(r, a.test)
		case "use", keywordType, keywordStatic:
			r.next()
			c.simple(r, prefix, item, public)
		case "mod":
			r.next()
			c.module(r, public, a)
		case keywordStruct, keywordEnum, "trait":
			r.next()
			if !public {
				r.skip()
				continue
			}
			c.typeItem(r, prefix, item, a)
		case "macro_rules":
			if a.exports {
				r.fail("an item")
			}
			r.skip()
		case keywordConst, keywordAsync, "unsafe", "fn", "extern":
			if item == keywordConst && len(r.tokens) > 2 && r.tokens[2].text == ":" {
				r.next()
				c.simple(r, prefix, item, public)
				continue
			}
			lines := c.function(r, "function")
			if public {
				for _, l := range lines {
					c.out = append(c.out, l.at(prefix))
				}
			}
		default:
			r.fail("an item")
		}
	}
}

func (c *rustCrate) simple(r *sdkReader, prefix, item string, public bool) {
	tokens := r.until(false, ";")
	r.expect(";", "an item")
	if !public {
		return
	}
	in := r.inside(tokens)
	switch item {
	case "use":
		from := typeText(in.until(false, "{", "*", "as"))
		// The members of a type are listed at its module, so it must be public.
		module := strings.TrimPrefix(from[:max(strings.LastIndex(from, "::"), 0)], "crate::")
		if !slices.ContainsFunc(c.out, func(l string) bool {
			return l == strings.ReplaceAll(module, "::", ".")+" module"
		}) {
			sdkFail(r.file, tokens[0].line, "%q is exported from a module that is not public", from)
		}
		switch {
		case in.accept("*"):
			c.add(prefix+from+"*", "use", "")
		case in.peek() == "{":
			for _, name := range in.split(in.group("a use"), ",") {
				if len(name.tokens) != 1 {
					name.fail("a use")
				}
				c.add(prefix+name.peek(), "use", from+name.peek())
			}
		case in.accept("as"):
			c.add(prefix+in.name("a use"), "use", from)
		default:
			c.add(prefix+from[strings.LastIndex(from, ":")+1:], "use", from)
		}
		in.end("a use")
	case keywordType:
		name := in.name("a type")
		in.scope()
		c.add(prefix+name, "type", c.typeText(in, false))
	default:
		name := in.name("a constant")
		in.expect(":", "a constant")
		c.add(prefix+name, item, c.typeText(in.inside(in.until(true, "=")), false))
	}
}

// open returns the source of the module that r declares, which is nil for one
// that only a test build has. The guard does not read a generated one.
func (c *rustCrate) open(r *sdkReader, a rustAttributes) (in *sdkReader, generated bool) {
	if a.path != nil && !a.test {
		a.path.refuse("a module file")
	}
	symbol := strings.TrimPrefix(r.module+"."+r.name("a module"), ".")
	if !r.accept(";") {
		in = r.inside(r.group("a module"))
	}
	if a.test {
		return nil, false
	}
	if in == nil {
		in = newReader(c.fsys, "src/"+strings.ReplaceAll(symbol, ".", "/")+".rs", rust)
	}
	in.module = symbol
	generated = in.peek() == "include"
	if generated && typeText(in.tokens) != rustGenerated {
		in.refuse("a generated module")
	}
	return in, generated
}

func (c *rustCrate) module(r *sdkReader, public bool, a rustAttributes) {
	in, generated := c.open(r, a)
	switch {
	case in == nil:
	case generated && public:
		c.add(in.module, "generated-module", "")
		c.out = append(c.out, rustProto(c.fsys, in.module)...)
	case generated: // code for its own types only
	case public:
		c.add(in.module, "module", "")
		c.items(in, in.module+".")
	default:
		// Its impl blocks still count: one can be for a public type.
		hidden := &rustCrate{fsys: c.fsys, types: map[string][]string{}, modules: c.modules}
		hidden.items(in, in.module+".")
		c.members = append(c.members, hidden.members...)
	}
}

// bind reads the names in the module of r and in those below it, and none of
// the types.
func (c *rustCrate) bind(r *sdkReader) {
	m := &rustModule{file: r.file, names: map[string][]rustBinding{}}
	c.modules[r.module] = m
	plain := &rustCrate{fsys: c.fsys}
	for !r.done() {
		a := plain.attributes(r)
		if r.done() {
			return // attributes of the module itself
		}
		open := r.accept("pub")
		if open && r.peek() == "(" { // pub(crate)
			r.group("a visibility")
		}
		add := func(name string, path []string) {
			switch {
			case a.test:
			case name == "*":
				m.globs = append(m.globs, rustBinding{path, open})
			default:
				m.names[name] = append(m.names[name], rustBinding{path, open})
			}
		}
		switch item := r.peek(); item {
		case "use":
			r.next()
			r.inside(r.until(false, ";")).rustUses(nil, add)
			r.expect(";", "an item")
		case "mod":
			r.next()
			if in, generated := c.open(r, a); generated {
				c.modules[in.module] = &rustModule{file: in.file, generated: true}
				add(in.module[strings.LastIndex(in.module, ".")+1:], nil)
			} else if in != nil {
				c.bind(in)
				add(in.module[strings.LastIndex(in.module, ".")+1:], nil)
			}
		case keywordStruct, keywordEnum, "trait":
			r.next()
			add(r.name("a type"), nil)
			r.skip()
		case keywordType, keywordStatic, keywordConst:
			if item != keywordConst || len(r.tokens) > 2 && r.tokens[2].text == ":" {
				r.next()
				add(r.name("an item"), nil)
				r.until(false, ";")
				r.expect(";", "an item")
				continue
			}
			r.skip()
		default: // no name of a type, or an item that items refuses
			r.skip()
		}
	}
}

// rustUses calls add with each name that a use declaration gives, and the path
// that it stands for, which starts with path. The name * stands for everything
// at the path.
func (r *sdkReader) rustUses(path []string, add func(name string, path []string)) {
	if len(path) == 0 && r.accept("::") {
		path = []string{""}
	}
	for {
		if r.accept("*") {
			add("*", path)
			break
		}
		if r.peek() == "{" {
			for _, part := range r.split(r.group("a use"), ",") {
				part.rustUses(path, add)
			}
			break
		}
		path = append(slices.Clone(path), r.name("a use"))
		if r.accept("::") {
			continue
		}
		if last := len(path) - 1; last > 0 && path[last] == "self" {
			path = path[:last]
		}
		name := path[len(path)-1]
		if r.accept("as") {
			name = r.name("a use")
		}
		add(name, path)
		break
	}
	r.end("a use")
}

// resolve returns the full path of what a path in a module stands for. One
// that starts with a name that the module does not have stays, as that is a
// crate or a name that every module has. seen holds the names on the way, as
// two modules can import everything of each other.
func (c *rustCrate) resolve(module string, path []string, derive bool, seen ...string) string {
	if path[0] == "" {
		return strings.Join(path[1:], "::")
	}
	target, rest := module, path
	if rest[0] == "crate" {
		target, rest = "", rest[1:]
	}
	for len(rest) > 0 && (rest[0] == "self" || rest[0] == "super") {
		if rest[0] == "super" {
			target = target[:max(strings.LastIndex(target, "."), 0)]
		}
		rest = rest[1:]
	}
	full := c.member(target, rest, module, derive, seen...)
	if full == "" && len(rest) < len(path) {
		sdkFail(c.modules[module].file, 0, "the crate has no %s", strings.Join(path, "::"))
	}
	if full == "" {
		return strings.Join(path, "::")
	}
	return full
}

// member returns the full path of what a path stands for that starts in a
// module, as the module from sees it, or nothing when the module does not have
// it. A derive is a macro, which only an import can give.
func (c *rustCrate) member(module string, path []string, from string, derive bool, seen ...string) string {
	m := c.modules[module]
	if len(path) == 0 || m.generated {
		return rustPath(module, path)
	}
	below := strings.TrimPrefix(module+"."+path[0], ".")
	if c.modules[below] != nil {
		return c.member(below, path[1:], from, derive, seen...)
	}
	at := module + " " + path[0]
	if slices.Contains(seen, at) {
		return ""
	}
	seen = append(slices.Clone(seen), at)
	sees := func(n rustBinding) bool {
		return n.open || strings.HasPrefix(from+".", strings.TrimPrefix(module+".", "."))
	}
	var found []string
	for _, n := range m.names[path[0]] {
		switch {
		case !sees(n):
		case n.path != nil:
			found = append(found, c.resolve(module, slices.Concat(n.path, path[1:]), false, seen...))
		case !derive:
			return rustPath(module, path)
		}
	}
	if found != nil {
		slices.Sort(found)
		return strings.Join(slices.Compact(found), " or ")
	}
	for _, g := range m.globs {
		if own, ok := c.own(c.resolve(module, g.path, false, seen...)); ok && sees(g) {
			if full := c.member(own, path, from, derive, seen...); full != "" {
				return full
			}
		}
	}
	return ""
}

// rustPath writes a path that starts in a module of the crate.
func rustPath(module string, path []string) string {
	full := append([]string{"crate"}, strings.FieldsFunc(module, func(r rune) bool { return r == '.' })...)
	return strings.Join(append(full, path...), "::")
}

// own returns the module of the crate that has a full path, and whether there
// is one.
func (c *rustCrate) own(full string) (module string, ok bool) {
	name, ok := strings.CutPrefix(full, "crate")
	module = strings.ReplaceAll(strings.TrimPrefix(name, "::"), "::", ".")
	return module, ok && c.modules[module] != nil
}

// outside returns the paths outside the crate of which a module imports
// everything, itself or through another module. The guard cannot tell which
// names they give.
func (c *rustCrate) outside(module string, seen ...string) []string {
	if slices.Contains(seen, module) {
		return nil
	}
	var paths []string
	for _, g := range c.modules[module].globs {
		full := c.resolve(module, g.path, false)
		if own, ok := c.own(full); ok {
			paths = append(paths, c.outside(own, append(slices.Clone(seen), module)...)...)
		} else if !strings.HasPrefix(full, "crate::") {
			paths = append(paths, full)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// rustPrimitives are types that a module of the same name does not hide.
var rustPrimitives = strings.Fields("bool char str i8 i16 i32 i64 i128 isize u8 u16 u32 u64 u128 usize f32 f64")

// typeText writes the type in r with the full path of each type in it, because
// an import can change while the name that it gives stays. derive is set for
// the macro of a derive.
func (c *rustCrate) typeText(r *sdkReader, derive bool) string {
	if c.modules[r.module] == nil {
		return typeText(r.tokens)
	}
	var out []sdkToken
	is := func(i int, text string) bool {
		return i >= 0 && i < len(r.tokens) && !r.tokens[i].quoted && r.tokens[i].text == text
	}
	name := func(i int) bool {
		return i < len(r.tokens) && r.tokens[i].word() && !r.tokens[i].quoted && r.tokens[i].text[0] != '\''
	}
	for i := 0; i < len(r.tokens); i++ {
		t := r.tokens[i]
		var path []string
		switch {
		case is(i, "::") && !is(i-1, ">") && name(i+1): // from the crates on
			path = []string{"", r.tokens[i+1].text}
			i++
		case name(i) && !is(i-1, "::"):
			path = []string{t.text}
		default:
			out = append(out, t)
			continue
		}
		for is(i+1, "::") && name(i+2) {
			path = append(path, r.tokens[i+2].text)
			i += 2
		}
		t.text, t.full = strings.TrimPrefix(strings.Join(path, "::"), "::"), true
		if !slices.Contains(r.generics, path[0]) && (len(path) > 1 || !c.kept(path[0], is(i+1, ":"), is(i+1, "="))) {
			t.text = c.resolve(r.module, path, derive)
			if first, _ := utf8.DecodeRuneInString(t.text); len(path) == 1 && t.text == path[0] && unicode.IsUpper(first) {
				for _, outside := range c.outside(r.module) {
					t.text += " or " + outside + "::" + path[0]
				}
			}
		}
		out = append(out, t)
	}
	return typeText(out)
}

// scope adds the type parameters that r is at, and returns what drops them again
// at the end of the item.
func (r *sdkReader) scope() func() {
	outer := r.generics
	if r.peek() == "<" {
		at := *r
		for _, part := range r.split(at.group("a type parameter"), ",") {
			part.accept(keywordConst)
			r.generics = append(slices.Clone(r.generics), part.peek())
		}
	}
	return func() { r.generics = outer }
}

// kept reports whether a name in a type stands for itself: a receiver, a
// primitive type, the label of a value, or the name that a bound gives a type.
func (*rustCrate) kept(name string, label, given bool) bool {
	first, _ := utf8.DecodeRuneInString(name)
	return given || label && !unicode.IsUpper(first) || name == "self" || name == "Self" || slices.Contains(rustPrimitives, name)
}

func (c *rustCrate) typeItem(r *sdkReader, prefix, item string, a rustAttributes) {
	name := r.name("a type")
	symbol := prefix + name
	c.types[name] = append(c.types[name], symbol)
	defer r.scope()()
	head := c.typeText(r.inside(r.until(true, "{", "(", ";")), false)
	if item == "trait" {
		head = strings.TrimSpace(a.asyncTrait + " " + head)
	}
	c.add(symbol, item, head)
	for _, derive := range a.derives {
		c.add(symbol, "derives", derive)
	}
	c.serde(symbol, "", a.serde)
	serialized := slices.ContainsFunc(a.derives, rustSerialized)
	if r.accept(";") {
		return
	}
	tuple := r.peek() == "("
	body := r.group("a type")
	if tuple {
		r.expect(";", "a tuple type")
	}
	if item == "trait" {
		in := r.inside(body)
		for !in.done() {
			test := c.attributes(in).test
			for _, l := range c.function(in, "method") {
				if !test {
					c.out = append(c.out, l.at(symbol+"."))
				}
			}
		}
		return
	}
	// Other code can match all variants of an enum, and write a struct whose
	// fields are all public, unless the type is non_exhaustive. A new variant
	// or field then stops it from compiling.
	members := c.fields(r, body)
	exhaustive := !a.nonExhaustive && (item == keywordEnum || item == keywordStruct && allPublicFields(members, tuple))
	if exhaustive {
		c.add(symbol, "exhaustive", "")
	}
	var discriminants []string
	if item == keywordEnum {
		discriminants = rustDiscriminants(members)
	}
	for i, member := range members {
		if item == keywordEnum {
			variant := member.name("a variant")
			c.serde(symbol+"."+variant, "", member.serde)
			detail := c.variant(symbol, variant, member.sdkReader)
			if discriminants != nil {
				detail = discriminants[i]
			}
			c.add(symbol+"."+variant, requiredIf(exhaustive, "variant"), detail)
			continue
		}
		if member.from {
			c.conversion(symbol, *member.sdkReader, !tuple)
		}
		public := member.accept("pub") && (member.peek() != "(" || tuple)
		if !public && !serialized {
			continue
		}
		if !public && !tuple && member.peek() == "(" {
			member.group("a visibility")
		}
		field := fmt.Sprint(i)
		if !tuple {
			field = member.name("a field")
			member.expect(":", "a field")
		}
		c.serde(symbol+"."+field, "", member.serde)
		if public {
			c.add(symbol+"."+field, requiredIf(exhaustive, "field"), c.typeText(member.sdkReader, false))
		} else {
			// Its name is in the text that the type is written as.
			c.add(symbol+"."+field, "serialized-field", c.typeText(member.sdkReader, false))
		}
	}
}

// rustIntegerSuffix is the type at the end of an integer.
var rustIntegerSuffix = regexp.MustCompile(`[iu](8|16|32|64|128|size)$`)

// rustDiscriminants returns the value of each variant, such as "= 1", when none
// has fields, and nil otherwise. Other code can cast such a variant to an integer.
// A variant without a value has the one of the variant before it plus one, so
// another order changes values that the source does not show.
func rustDiscriminants(members []rustField) []string {
	var values []string
	next := int64(0)
	for _, member := range members {
		variant := *member.sdkReader
		variant.name("a variant")
		empty := ""
		switch text := typeText(variant.tokens); {
		case text == "()" || text == "{}": // no fields either
			empty = text + " "
		case variant.accept("="):
			next = variant.integer("the value of a variant", rustIntegerSuffix)
		case text != "":
			return nil
		}
		values = append(values, fmt.Sprintf("%s= %d", empty, next))
		next++
	}
	return values
}

// integer returns the number that the rest of r writes, without the suffix that
// gives its type in a language that has one. It refuses an expression: the baseline would not show a change
// of what that refers to.
func (r *sdkReader) integer(what string, suffix *regexp.Regexp) int64 {
	text := strings.ReplaceAll(strings.ReplaceAll(typeText(r.tokens), " ", ""), "_", "")
	if suffix != nil {
		text = suffix.ReplaceAllString(text, "")
	}
	text = strings.TrimLeft(text, "+")
	base := 0 // as the prefix says
	if digits := strings.TrimPrefix(text, "-"); len(digits) > 1 && digits[0] == '0' && digits[1] >= '0' && digits[1] <= '9' {
		base = 10
	}
	value, err := strconv.ParseInt(text, base, 64)
	if err != nil {
		r.fail(what)
	}
	return value
}

// rustField is a field or a variant without its attributes.
type rustField struct {
	*sdkReader
	// from is set for a field that has the attribute #[from].
	from  bool
	serde []*sdkReader
}

// fields reads the attributes of each field or variant in body, and drops
// those that only a test build has.
func (c *rustCrate) fields(r *sdkReader, body []sdkToken) []rustField {
	var fields []rustField
	for _, member := range r.split(body, ",") {
		if a := c.attributes(member); !a.test {
			fields = append(fields, rustField{member, a.from, a.serde})
		}
	}
	return fields
}

// allPublicFields reports whether every member of a struct is a public field.
// It reads copies of the members, so they can be read again.
func allPublicFields(members []rustField, tuple bool) bool {
	for _, member := range members {
		copied := *member.sdkReader
		if !copied.accept("pub") || copied.peek() == "(" && !tuple {
			return false
		}
	}
	return true
}

// conversion lists the From impl that the attribute #[from] of a field
// generates, as an impl block in the source is listed.
func (c *rustCrate) conversion(symbol string, field sdkReader, named bool) {
	if field.accept("pub") && named && field.peek() == "(" {
		field.group("a visibility")
	}
	if named {
		field.name("a field")
		field.expect(":", "a field")
	}
	c.add(symbol, "implements", "From<"+c.typeText(&field, false)+">")
}

// variant returns the values of the variant name without their attributes, and
// lists the conversions they generate for the enum symbol.
func (c *rustCrate) variant(symbol, name string, member *sdkReader) string {
	if member.done() {
		return ""
	}
	if member.peek() == "=" {
		return typeText(member.tokens)
	}
	open := member.peek()
	var values []string
	for i, value := range c.fields(member, member.group("a variant")) {
		field := fmt.Sprint(i)
		if open == "{" {
			field = value.peek()
		}
		c.serde(symbol+"."+name, field, value.serde)
		if value.from {
			c.conversion(symbol, *value.sdkReader, open == "{")
		}
		values = append(values, c.typeText(value.sdkReader, false))
	}
	member.end("a variant")
	return open + strings.Join(values, ", ") + closers[open]
}

// rustBuild is the build script that the guard knows. The first path is that of
// the image, which gets api/proto there, so both hold the recorded contract. The
// whole script counts: a line anywhere in it can choose another contract, other
// options or another directory.
const rustBuild = `
use std::fs;
use std::path::Path;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let (proto_file, proto_dir) = if Path::new("/proto/objstore.proto").exists() {
        ("/proto/objstore.proto", "/proto")
    } else {
        ("../../proto/objstore.proto", "../../proto")
    };

    println!("cargo:rerun-if-changed={}", proto_file);

    let proto_out_dir = Path::new("src/proto");
    if !proto_out_dir.exists() {
        fs::create_dir_all(proto_out_dir)?;
    }

    tonic_build::configure()
        .build_server(false)
        .build_client(true)
        .out_dir("src/proto")
        .compile(&[proto_file], &[proto_dir])?;

    Ok(())
}
`

// rustGenerators holds the crates that decide what the build generates, with the
// table of Cargo.toml and the version that protoToRust and rustClient know.
// tonic-build brings its own prost-build, and the generated code uses the others.
var rustGenerators = []struct{ table, crate, version string }{
	{"build-dependencies", "tonic-build", "0.11"},
	{"dependencies", "tonic", "0.11"},
	{"dependencies", "prost", "0.12"},
	{"dependencies", "prost-types", "0.12"},
}

// rustClient is the client that tonic-build 0.11 generates for every service,
// without its RPCs. "Client" stands for the name.
const rustClient = `
#[derive(Debug, Clone)]
pub struct Client<T> { inner: Grpc<T> }

impl Client<Channel> {
    pub async fn connect<D>(dst: D) -> Result<Self, transport::Error>
        where D: TryInto<Endpoint>, D::Error: Into<StdError> {}
}

impl<T> Client<T> {
    pub fn new(inner: T) -> Self {}
    pub fn with_origin(inner: T, origin: Uri) -> Self {}
    pub fn with_interceptor<F>(inner: T, interceptor: F) -> Client<InterceptedService<T, F>>
        where F: Interceptor, T::ResponseBody: Default,
              T: Service<Request<BoxBody>, Response = Response<<T as GrpcService<BoxBody>>::ResponseBody>>,
              <T as Service<Request<BoxBody>>>::Error: Into<StdError> + Send + Sync {}
    pub fn send_compressed(mut self, encoding: CompressionEncoding) -> Self {}
    pub fn accept_compressed(mut self, encoding: CompressionEncoding) -> Self {}
    pub fn max_decoding_message_size(mut self, limit: usize) -> Self {}
    pub fn max_encoding_message_size(mut self, limit: usize) -> Self {}
}
`

// rustGeneratedWith returns a line for each of rustGenerators, and refuses
// another version: it can generate another API from the same contract.
func rustGeneratedWith(fsys fs.FS, symbol string) []string {
	versions := map[string]string{}
	for _, setting := range tomlSettings(rustManifest, sdkRead(fsys, rustManifest)) {
		if strings.HasPrefix(setting.key, "patch.") || strings.HasPrefix(setting.key, "replace.") {
			sdkFail(rustManifest, setting.line, "the guard cannot tell which crate %s takes", setting.key)
		}
		versions[setting.key] = setting.value
	}
	var out []string
	for _, g := range rustGenerators {
		if got := versions[g.table+"."+g.crate]; got != g.version {
			sdkFail(rustManifest, 0, "the guard knows what %s %s generates, not %q", g.crate, g.version, got)
		}
		out = append(out, sdkLine{"", "generated-with", g.crate + " " + g.version}.at(symbol))
	}
	return out
}

// checkRustBuild refuses a build script that differs from rustBuild in more than
// its comments and white space, and an SDK without one.
func checkRustBuild(fsys fs.FS) {
	known := lex(rustBuildFile, rustBuild, rust)
	script := lex(rustBuildFile, sdkRead(fsys, rustBuildFile), rust)
	for i, t := range script {
		if i >= len(known) || t.text != known[i].text || t.quoted != known[i].quoted {
			sdkFail(rustBuildFile, t.line, "the guard does not know which contract and options this script uses, from %q on", t.text)
		}
	}
	if len(script) < len(known) {
		sdkFail(rustBuildFile, 0, "the guard does not know which contract and options this script uses, without %q", known[len(script)].text)
	}
}

// rustProto lists what the module symbol gets from the gRPC contract. A build
// generates it, so it is not in the source.
func rustProto(fsys fs.FS, symbol string) []string {
	checkRustBuild(fsys)
	set, err := ProtoSet()
	if err != nil {
		panic(sdkFailure{err})
	}
	// The contract is after the files that it imports.
	return append(rustGeneratedWith(fsys, symbol), rustProtoLines(set.GetFile()[len(set.GetFile())-1], symbol)...)
}

// protoToRust turns a file of the gRPC contract into the public types that
// prost 0.12 and tonic 0.11 generate from it.
type protoToRust struct {
	file *descriptorpb.FileDescriptorProto
	out  []string
}

// rustProtoLines lists the types that are generated from the file, in the module
// symbol. The gRPC contract allows a new field, but in Rust it stops a struct
// literal or, in a oneof, an exhaustive match from compiling. So each has a line
// that is required, besides the one with its type.
func rustProtoLines(file *descriptorpb.FileDescriptorProto, symbol string) []string {
	p := &protoToRust{file: file}
	for _, message := range file.GetMessageType() {
		p.message(symbol, "."+file.GetPackage(), message)
	}
	for _, enum := range file.GetEnumType() {
		p.enum(symbol, enum)
	}
	for _, service := range file.GetService() {
		p.client(symbol, service)
	}
	return p.out
}

func (p *protoToRust) add(symbol, kind, detail string) {
	p.out = append(p.out, sdkLine{"", kind, detail}.at(symbol))
}

func (p *protoToRust) fail(name, what string) {
	sdkFail(p.file.GetName(), 0, "the guard cannot tell what Rust makes of %s %q", what, name)
}

var (
	protoTypeName  = regexp.MustCompile(`^([A-Z][a-z0-9]+)+$`)
	protoFieldName = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z][a-z0-9]*)*$`)
	protoValueName = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z][A-Z0-9]*)*$`)
	protoWordStart = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// rustKeywords cannot name a field as they are.
var rustKeywords = strings.Fields(`abstract as async await become box break const continue crate do dyn else enum extern
	false final fn for if impl in let loop macro match mod move mut override priv pub ref return self static struct super
	trait true try type typeof unsafe unsized use virtual where while yield`)

// typeName returns the name of a type, which Rust keeps in this form.
func (p *protoToRust) typeName(name string) string {
	if !protoTypeName.MatchString(name) {
		p.fail(name, "the type")
	}
	return name
}

// snake returns the name of the module or the method for a type or an RPC.
func (p *protoToRust) snake(name string) string {
	return p.fieldName(strings.ToLower(protoWordStart.ReplaceAllString(p.typeName(name), "${1}_${2}")))
}

func (p *protoToRust) fieldName(name string) string {
	if !protoFieldName.MatchString(name) || slices.Contains(rustKeywords, name) {
		p.fail(name, "the name")
	}
	return name
}

// camel returns the name of a variant for a name in snake case of either case.
func camel(name string) string {
	var out strings.Builder
	for word := range strings.SplitSeq(strings.ToLower(name), "_") {
		out.WriteString(strings.ToUpper(word[:1]) + word[1:])
	}
	return out.String()
}

// message lists the struct of a message in the module, and in a module with the
// name of the message what is declared inside it. parent is the scope of the
// message in the contract.
func (p *protoToRust) message(module, parent string, message *descriptorpb.DescriptorProto) {
	symbol := module + "." + p.typeName(message.GetName())
	inner := module + "." + p.snake(message.GetName())
	parent += "." + message.GetName()
	p.add(symbol, keywordStruct, "")
	p.add(symbol, "exhaustive", "")
	entries := map[string]*descriptorpb.DescriptorProto{}
	for _, nested := range message.GetNestedType() {
		if nested.GetOptions().GetMapEntry() {
			entries[parent+"."+nested.GetName()] = nested
			continue
		}
		p.message(inner, parent, nested)
	}
	for _, enum := range message.GetEnumType() {
		p.enum(inner, enum)
	}
	oneofs := make([][]*descriptorpb.FieldDescriptorProto, len(message.GetOneofDecl()))
	for _, field := range message.GetField() {
		if field.OneofIndex != nil && !field.GetProto3Optional() {
			oneofs[field.GetOneofIndex()] = append(oneofs[field.GetOneofIndex()], field)
			continue
		}
		typ := p.fieldType(field, entries)
		if field.GetProto3Optional() && !strings.HasPrefix(typ, "Option<") {
			typ = "Option<" + typ + ">"
		}
		p.field(symbol+"."+p.fieldName(field.GetName()), typ)
	}
	for i, fields := range oneofs {
		if len(fields) == 0 {
			continue // it stands for an optional field
		}
		name := p.fieldName(message.GetOneofDecl()[i].GetName())
		enum := inner + "." + camel(name)
		p.field(symbol+"."+name, "Option<"+p.snake(message.GetName())+"::"+camel(name)+">")
		p.add(enum, keywordEnum, "")
		p.add(enum, "exhaustive", "")
		for _, field := range fields {
			variant := enum + "." + camel(p.fieldName(field.GetName()))
			p.add(variant, "variant", "("+p.valueType(field)+")")
			p.add(variant, requiredPrefix+"match-arm", "")
		}
	}
}

// field lists a field of a message, which a struct literal has to give.
func (p *protoToRust) field(symbol, typ string) {
	p.add(symbol, "field", typ)
	p.add(symbol, requiredPrefix+"initializer", "")
}

// protoScalars holds the Rust type of each type that is neither a message nor a
// group. A field holds an enum as its number.
var protoScalars = map[descriptorpb.FieldDescriptorProto_Type]string{
	descriptorpb.FieldDescriptorProto_TYPE_DOUBLE:   "f64",
	descriptorpb.FieldDescriptorProto_TYPE_FLOAT:    "f32",
	descriptorpb.FieldDescriptorProto_TYPE_INT32:    "i32",
	descriptorpb.FieldDescriptorProto_TYPE_SINT32:   "i32",
	descriptorpb.FieldDescriptorProto_TYPE_SFIXED32: "i32",
	descriptorpb.FieldDescriptorProto_TYPE_ENUM:     "i32",
	descriptorpb.FieldDescriptorProto_TYPE_INT64:    "i64",
	descriptorpb.FieldDescriptorProto_TYPE_SINT64:   "i64",
	descriptorpb.FieldDescriptorProto_TYPE_SFIXED64: "i64",
	descriptorpb.FieldDescriptorProto_TYPE_UINT32:   "u32",
	descriptorpb.FieldDescriptorProto_TYPE_FIXED32:  "u32",
	descriptorpb.FieldDescriptorProto_TYPE_UINT64:   "u64",
	descriptorpb.FieldDescriptorProto_TYPE_FIXED64:  "u64",
	descriptorpb.FieldDescriptorProto_TYPE_BOOL:     "bool",
	descriptorpb.FieldDescriptorProto_TYPE_STRING:   "String",
	descriptorpb.FieldDescriptorProto_TYPE_BYTES:    "Vec<u8>",
}

// valueType returns the type of one value of a field.
func (p *protoToRust) valueType(field *descriptorpb.FieldDescriptorProto) string {
	if field.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
		return p.messageType(field.GetTypeName())
	}
	typ := protoScalars[field.GetType()]
	if typ == "" {
		p.fail(field.GetName(), "the type of the field")
	}
	return typ
}

// fieldType returns the type of a field. entries holds the types that stand for
// a map field, by their full names.
func (p *protoToRust) fieldType(field *descriptorpb.FieldDescriptorProto, entries map[string]*descriptorpb.DescriptorProto) string {
	if entry := entries[field.GetTypeName()]; entry != nil {
		return "HashMap<" + p.valueType(entry.GetField()[0]) + ", " + p.valueType(entry.GetField()[1]) + ">"
	}
	typ := p.valueType(field)
	switch {
	case field.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED:
		return "Vec<" + typ + ">"
	case field.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE:
		return "Option<" + typ + ">"
	}
	return typ
}

// messageType returns the path of a message from the module of the package.
func (p *protoToRust) messageType(name string) string {
	if name == ".google.protobuf.Timestamp" {
		return "prost_types::Timestamp"
	}
	local, ok := strings.CutPrefix(name, "."+p.file.GetPackage()+".")
	if !ok {
		p.fail(name, "the type")
	}
	parts := strings.Split(local, ".")
	for i := range parts[:len(parts)-1] {
		parts[i] = p.snake(parts[i])
	}
	return strings.Join(parts, "::")
}

// enum lists an enum. A value loses the name of the enum at its start.
func (p *protoToRust) enum(module string, enum *descriptorpb.EnumDescriptorProto) {
	symbol := module + "." + p.typeName(enum.GetName())
	p.add(symbol, keywordEnum, "")
	p.add(symbol, "exhaustive", "")
	for _, value := range enum.GetValue() {
		if !protoValueName.MatchString(value.GetName()) {
			p.fail(value.GetName(), "the value")
		}
		name := camel(value.GetName())
		if short, ok := strings.CutPrefix(name, enum.GetName()); ok && short != "" && short[0] >= 'A' && short[0] <= 'Z' {
			name = short
		}
		p.add(symbol+"."+name, requiredPrefix+"variant", fmt.Sprintf("= %d", value.GetNumber()))
	}
}

// client lists the client of a service with one method for each RPC, after what
// every client has.
func (p *protoToRust) client(module string, service *descriptorpb.ServiceDescriptorProto) {
	name := p.typeName(service.GetName()) + "Client"
	symbol := module + "." + p.snake(name) + "." + name
	source := strings.ReplaceAll(rustClient, "Client<", name+"<")
	every := &rustCrate{types: map[string][]string{}}
	every.items(&sdkReader{file: rustBuildFile, lang: rust, tokens: lex(rustBuildFile, source, rust)}, strings.TrimSuffix(symbol, name))
	p.out = append(p.out, every.out...)
	for _, m := range every.members {
		p.out = append(p.out, m.at(symbol))
	}
	for _, method := range service.GetMethod() {
		request := "impl IntoRequest<" + p.messageType(method.GetInputType()) + ">"
		if method.GetClientStreaming() {
			request = "impl IntoStreamingRequest<Message = " + p.messageType(method.GetInputType()) + ">"
		}
		response := p.messageType(method.GetOutputType())
		if method.GetServerStreaming() {
			response = "Streaming<" + response + ">"
		}
		rpc := symbol + "." + p.snake(method.GetName())
		p.add(rpc, "method", "async (&mut self) -> Result<Response<"+response+">, Status>")
		p.add(rpc+".1", requiredPrefix+"parameter", "request: "+request)
	}
}

func (c *rustCrate) impl(r *sdkReader, test bool) {
	line := r.tokens[0].line
	defer r.scope()()
	if r.peek() == "<" {
		r.group("an impl")
	}
	head := r.inside(r.until(true, "{"))
	body := r.inside(r.group("an impl"))
	if test {
		return
	}
	first := head.until(true, "for", "where")
	owner := first
	trait := head.accept("for")
	if trait {
		owner = head.until(true, "where")
	}
	if len(owner) == 0 {
		head.fail("an impl")
	}
	name := typeText(r.inside(owner).until(false, "<"))
	name = name[strings.LastIndexAny(name, ":&")+1:]
	add := func(l sdkLine) { c.members = append(c.members, rustMember{l, name, r.file, line}) }
	if trait {
		add(sdkLine{"", "implements", c.typeText(r.inside(first), false)})
		return
	}
	for !body.done() {
		a := c.attributes(body)
		public := body.accept("pub")
		if public && body.peek() == "(" {
			body.group("a visibility")
			public = false
		}
		if body.peek() == keywordConst && len(body.tokens) > 2 && body.tokens[2].text == ":" {
			body.next()
			constant := body.name("a constant")
			body.next()
			typ := c.typeText(body.inside(body.until(true, "=", ";")), false)
			body.until(false, ";")
			body.expect(";", "a constant")
			if public && !a.test {
				add(sdkLine{"." + constant, keywordConst, typ})
			}
			continue
		}
		for _, l := range c.function(body, "method") {
			if public && !a.test {
				l.suffix = "." + l.suffix
				add(l)
			}
		}
	}
}

// function reads one function. The suffix of each line starts with its name.
// A method without a body is one that every implementation must have.
func (c *rustCrate) function(r *sdkReader, kind string) []sdkLine {
	qualifiers := typeText(r.until(false, "fn", "{", ";"))
	r.expect("fn", "an item")
	name := r.name("a function")
	defer r.scope()()
	generics := ""
	if r.peek() == "<" {
		generics = "<" + c.typeText(r.inside(r.group("a function")), false) + ">"
	}
	parameters := r.split(r.group("a function"), ",")
	result := c.typeText(r.inside(r.until(true, "{", ";")), false)
	required := r.accept(";")
	if !required {
		r.group("a function")
	}
	receiver := ""
	var lines []sdkLine
	position := 0
	for i, param := range parameters {
		text := typeText(param.tokens)
		if i == 0 && regexp.MustCompile(`^(&('\w+ )?)?(mut )?self\b`).MatchString(text) {
			receiver = c.typeText(param, false)
			continue
		}
		position++
		param.accept("mut")
		parameter := param.name("a parameter")
		param.expect(":", "a parameter")
		lines = append(lines, sdkLine{
			fmt.Sprintf("%s.%d", name, position), requiredPrefix + "parameter",
			parameter + ": " + c.typeText(param, false),
		})
	}
	detail := strings.Join(strings.Fields(qualifiers+" "+generics+"("+receiver+") "+result), " ")
	return append(lines, sdkLine{name, requiredIf(required, kind), detail})
}

// TypeScript.

// typescriptAPI lists the name of the package and what its entry points export.
func typescriptAPI(fsys fs.FS) []string {
	var out []string
	packageName, format, entries := typescriptEntries(fsys)
	index := entries["types"]
	exports := typescriptExports(fsys, index)
	for name, lines := range exports {
		for _, l := range lines {
			if l.kind == kindValueExport {
				continue
			}
			if l.kind == kindDefault && typescriptNamed(l.detail) {
				sdkFail(index, 0, "the guard cannot tell the value of the default %s of %s%s", l.detail, name, l.suffix)
			}
			if strings.HasSuffix(l.kind, keywordClass) || l.kind == kindInterface {
				for _, base := range typescriptName.FindAllString(l.detail, -1) {
					base = strings.TrimPrefix(base, typescriptOwn)
					if exports[base] == nil && !slices.Contains([]string{"extends", "implements", "Error"}, base) {
						sdkFail(index, 0, "%s has the base %s, which is not exported", name, base[strings.LastIndex(base, ".")+1:])
					}
				}
			}
			out = append(out, l.at(name))
		}
	}
	for entry, file := range entries {
		offered := typescriptExports(fsys, file)
		for name, lines := range offered {
			if slices.Contains(lines, typescriptValue) {
				out = append(out, sdkLine{"", kindValueExport, entry}.at(name))
			}
		}
		if file != index {
			typescriptImplements(entry, file, exports, offered)
		}
	}
	if len(out) == 0 { // a package alone is no API
		return nil
	}
	if format == typescriptModule {
		typescriptResolves(fsys)
	}
	return append(out, "package name "+packageName, "package types-format "+format, typescriptRuntime(fsys))
}

// typescriptModule is the directory of the build for import. A compiler takes
// the declarations in it as ES modules, those in the other one as CommonJS.
const typescriptModule = "esm"

// typescriptResolves refuses declarations for ES modules whose imports a
// compiler does not find. In an ES module the path of a file needs its
// extension, and the build adds it to the code but not to the declarations.
func typescriptResolves(fsys fs.FS) {
	for _, file := range sdkFiles(fsys, "src", ".ts") {
		for r := newReader(fsys, file, typescript); !r.done(); {
			if !r.accept(importFrom) && !r.accept("import") {
				r.next()
				continue
			}
			r.accept("(")
			if r.done() || !r.tokens[0].quoted {
				continue
			}
			line := r.tokens[0].line
			module := strings.Trim(r.next(), "'\"`")
			if strings.HasPrefix(module, ".") && !strings.HasSuffix(module, ".js") {
				sdkFail(file, line, "the types are those of the build for import, where a compiler does not find %q without its extension", module)
			}
		}
	}
}

// kindDefault is the kind of the value that a parameter has without an argument.
const kindDefault = "default"

var (
	typescriptText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'`)
	typescriptWord = regexp.MustCompile(`[\w$]+\s*:?`)
	// typescriptPlain matches a word that has the same meaning everywhere: a
	// number, the key of an object, or a value of the language.
	typescriptPlain = regexp.MustCompile(`^(\d.*|.*:|(null|undefined|true|false)\s*)$`)
)

// typescriptNamed reports whether a default takes its value from a name, or
// from a template, which can hold one.
func typescriptNamed(value string) bool {
	value = typescriptText.ReplaceAllString(value, "0")
	return strings.Contains(value, "`") || slices.ContainsFunc(typescriptWord.FindAllString(value, -1), func(word string) bool {
		return !typescriptPlain.MatchString(word)
	})
}

// typescriptImplements refuses an entry point whose code lacks a part of what
// the types declare. The compiler reads only the types, so a caller would find
// out when the program runs. A name that the entry point does not offer has no
// line for it in the baseline.
func typescriptImplements(entry, file string, declared, offered map[string][]sdkLine) {
	at := func(name string, lines []sdkLine) []string {
		var out []string
		for _, l := range typesOnly(lines) {
			out = append(out, l.at(name))
		}
		return out
	}
	for _, name := range slices.Sorted(maps.Keys(declared)) { // one report for one source
		lines := declared[name]
		isClass := func(l sdkLine) bool { return strings.HasSuffix(l.kind, keywordClass) }
		if offered[name] == nil || !slices.Contains(lines, typescriptValue) && !slices.ContainsFunc(lines, isClass) {
			continue
		}
		if diff := CompareLines(at(name, lines), at(name, offered[name])); diff.Incompatible() {
			sdkFail(file, 0, "the entry point %s offers another %s than the types declare:\n%s", entry, name, diff)
		}
	}
}

// kindConstant is the kind of a constant. Its detail is its type.
const kindConstant = "constant"

// kindValueExport is the kind of a name that code can use as a value, and not
// only as a type. Its detail is the entry point that offers it.
const kindValueExport = "value-export"

// typescriptValue marks a declaration that exists when the program runs.
var typescriptValue = sdkLine{"", kindValueExport, ""}

// typesOnly returns the lines of a declaration that is exported as a type.
func typesOnly(lines []sdkLine) []sdkLine {
	return slices.DeleteFunc(slices.Clone(lines), func(l sdkLine) bool { return l == typescriptValue })
}

const typescriptManifest = "package.json"

// typescriptBuilt matches a file that the build writes for a module in src.
var typescriptBuilt = regexp.MustCompile(`^(?:\./)?dist/(cjs|esm)/([\w/-]+)(\.js|\.d\.ts)$`)

// typescriptPackageName matches a name that npm accepts for a new package.
var typescriptPackageName = regexp.MustCompile(`^(?:@[a-z0-9~-][a-z0-9._~-]*/)?[a-z0-9~-][a-z0-9._~-]*$`)

// typescriptEntries returns the name under which a caller installs and
// imports the package, and the module in src behind each entry point that it
// publishes: for the compiler, for import and for require. A tool that does not
// know the field exports reads an older field instead, which must lead to the
// same module. format is the directory of the build that the types come from,
// which decides the kind of module that they describe.
func typescriptEntries(fsys fs.FS) (name, format string, entries map[string]string) {
	fail := func(format string, args ...any) { sdkFail(typescriptManifest, 0, format, args...) }
	var manifest struct {
		Name, Main, Module, Types       string
		Private                         bool
		Files                           []string
		Exports                         json.RawMessage
		Scripts, Dependencies           map[string]string
		Typings, TypesVersions, Browser json.RawMessage
		Type                            string
	}
	if err := json.Unmarshal([]byte(sdkRead(fsys, typescriptManifest)), &manifest); err != nil {
		fail("%v", err)
	}
	if manifest.Typings != nil || manifest.TypesVersions != nil || manifest.Browser != nil {
		fail("typings, typesVersions or browser gives an entry point")
	}
	if !typescriptPackageName.MatchString(manifest.Name) {
		fail("the guard cannot tell the name %q of the package", manifest.Name)
	}
	if manifest.Private {
		fail("the field private keeps the package from being published")
	}
	var exports struct {
		Root struct{ Types, Import, Require string } `json:"."`
	}
	decoder := json.NewDecoder(bytes.NewReader(manifest.Exports))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&exports); err != nil {
		fail("the field exports: %v", err)
	}
	// Node.js loads a file in the format that the nearest package.json names.
	scope := cmp.Or(manifest.Type, formatCommonJS)
	if scope != formatCommonJS && scope != formatModule {
		fail("the guard does not know the type %q of the package", scope)
	}
	builds, marked, copied := typescriptBuilds(manifest.Scripts)
	published := func(file string) bool {
		return manifest.Files == nil || slices.ContainsFunc(manifest.Files, func(entry string) bool {
			return strings.HasPrefix(path.Clean(file)+"/", path.Clean(entry)+"/")
		})
	}
	entries = map[string]string{}
	for _, e := range []struct{ name, file, oldName, old, dir, ext, format string }{
		{"types", exports.Root.Types, "types", manifest.Types, "", ".d.ts", ""},
		{"import", exports.Root.Import, "module", manifest.Module, typescriptModule, ".js", formatModule},
		{"require", exports.Root.Require, "main", manifest.Main, "cjs", ".js", formatCommonJS},
	} {
		module := func(file string) string {
			m := typescriptBuilt.FindStringSubmatch(file)
			if len(m) == 0 || e.dir != "" && m[1] != e.dir || m[3] != e.ext {
				fail("the entry point %s is %q, which the build does not write for it", e.name, file)
			}
			if !published(file) {
				fail("the entry point %s is %q, which the field files leaves out", e.name, file)
			}
			source := "src/" + m[2] + ".ts"
			// A later compiler run replaces what an earlier one wrote.
			var last string
			for _, settings := range builds {
				if slices.Contains(typescriptWrites(fsys, settings, source), path.Clean(file)) {
					last = settings
				}
			}
			if last == "" {
				fail("the entry point %s is %q, which no compiler settings of the build write: %s", e.name, file, strings.Join(builds, ", "))
			}
			if e.format == "" {
				return source
			}
			if format := typescriptFormat(fsys, last, scope); format != e.format {
				fail("the entry point %s is %q, which %s writes in the format %s and not %s", e.name, file, last, format, e.format)
			}
			// The script fix-esm.cjs names the right format in both directories.
			if !marked && scope != e.format {
				fail("the entry point %s is %q, which Node.js loads in the format %s and not %s", e.name, file, scope, e.format)
			}
			return source
		}
		entries[e.name] = module(e.file)
		if old := module(e.old); old != entries[e.name] {
			fail("the field %s leads to %s, but the entry point %s to %s", e.oldName, old, e.name, entries[e.name])
		}
	}
	// The gRPC client reads the contract when it starts.
	if manifest.Dependencies[typescriptLoader] != "" {
		if !copied {
			fail("the build does not write %s, which the gRPC client reads", typescriptContract)
		}
		if !published(typescriptContract) || slices.ContainsFunc(manifest.Files, func(entry string) bool { return strings.HasPrefix(entry, "!") }) {
			fail("the field files can leave out %s, which the gRPC client reads", typescriptContract)
		}
	}
	return manifest.Name, typescriptBuilt.FindStringSubmatch(exports.Root.Types)[1], entries
}

// typescriptLoader is the module that reads a .proto file when the program
// runs, so a package that depends on it must ship the contract.
const typescriptLoader = "@grpc/proto-loader"

// typescriptContract is the contract in the package. The script
// typescriptCopy of the package.json, with the text typescriptCopyText, copies
// it there from its one source.
const (
	typescriptContract = "dist/proto/objstore.proto"
	typescriptCopy     = "copy:proto"
	typescriptCopyText = "mkdir -p dist/proto && cp ../../proto/objstore.proto " + typescriptContract
)

// typescriptBuilds returns the settings files of the compiler runs in the
// script build. A command that the guard does not know could remove or replace
// what the compiler wrote, so it is an error. marked says that the build ends
// with the script that writes a package.json with the module format into the
// directory of each build. That script also completes the paths of the imports,
// so no compiler run can follow it. copied says that the build copies the
// contract into the package.
func typescriptBuilds(scripts map[string]string) (builds []string, marked, copied bool) {
	fail := func(format string, args ...any) { sdkFail(typescriptManifest, 0, format, args...) }
	if scripts["postbuild"] != "" {
		fail("the script postbuild can change the files of the build")
	}
	for command := range strings.SplitSeq(scripts["build"], "&&") {
		words := strings.Fields(command)
		switch command = strings.Join(words, " "); {
		case len(words) == 3 && strings.HasPrefix(command, "tsc -p ") && !marked:
			builds = append(builds, words[2])
		case command == "npm run clean:dist" && builds == nil && !marked && !copied:
		case command == "node scripts/fix-esm.cjs":
			marked = true
		case command == "npm run "+typescriptCopy && scripts[typescriptCopy] == typescriptCopyText:
			copied = true
		default:
			fail("the guard does not know the command %q at its place in the script build", command)
		}
	}
	return builds, marked, copied
}

// The module formats of a JavaScript file, by their names in the field type of
// a package.json.
const (
	formatCommonJS = "commonjs"
	formatModule   = "module"
)

// typescriptFormat returns the module format in which the compiler writes the
// JavaScript files with the settings in file. scope is the format that the
// package.json names, which some values of the option module follow.
func typescriptFormat(fsys fs.FS, file, scope string) string {
	var module string
	readTypescriptSettings(fsys, file).read(file, optionModule, &module)
	switch strings.ToLower(module) {
	case formatCommonJS:
		return formatCommonJS
	case "es6", "es2015", "es2020", "es2022", "esnext":
		return formatModule
	case "node16", "node18", "node20", "nodenext":
		return scope
	case "":
		sdkFail(file, 0, "the compiler option %s is missing", optionModule)
	default:
		sdkFail(file, 0, "the guard does not know the value %q of the compiler option %s", module, optionModule)
	}
	return ""
}

// typescriptSettings is what a settings file of the compiler says together
// with the files that it extends.
type typescriptSettings struct {
	options          map[string]json.RawMessage
	include, exclude []string
}

// typescriptSettingsFile matches a settings file next to the package.json. The
// paths in it start at the root of the package.
var typescriptSettingsFile = regexp.MustCompile(`^(?:\./)?[\w.-]+\.json$`)

// typescriptNeutral holds the options that decide neither which files the
// compiler writes nor their module format.
var typescriptNeutral = []string{
	"target", "lib", "declarationMap", "sourceMap", "strict", "noImplicitAny", "strictNullChecks",
	"strictFunctionTypes", "strictBindCallApply", "strictPropertyInitialization", "noImplicitThis", "alwaysStrict",
	"noUnusedLocals", "noUnusedParameters", "noImplicitReturns", "noFallthroughCasesInSwitch", "esModuleInterop",
	"skipLibCheck", "forceConsistentCasingInFileNames", "resolveJsonModule", "moduleResolution",
}

// The options that decide which files the compiler writes, and in which module
// format.
const (
	optionDeclaration     = "declaration"
	optionDeclarationOnly = "emitDeclarationOnly"
	optionNoEmit          = "noEmit"
	optionDeclarationDir  = "declarationDir"
	optionOutDir          = "outDir"
	optionRootDir         = "rootDir"
	optionModule          = formatModule
)

var typescriptOutput = []string{
	optionDeclaration, optionDeclarationOnly, optionNoEmit, optionDeclarationDir, optionOutDir, optionRootDir,
	optionModule,
}

// readTypescriptSettings reads a settings file. An option replaces the same
// option of the file that it extends, and so does a list of files. seen holds
// the files that led to this one.
func readTypescriptSettings(fsys fs.FS, file string, seen ...string) typescriptSettings {
	if !typescriptSettingsFile.MatchString(file) {
		sdkFail(typescriptManifest, 0, "the guard does not follow the path %q of compiler settings", file)
	}
	file = path.Clean(file)
	if slices.Contains(seen, file) {
		sdkFail(file, 0, "the compiler settings extend themselves")
	}
	fields := map[string]json.RawMessage{}
	typescriptSetting(file, "the compiler settings", json.RawMessage(sdkRead(fsys, file)), &fields)
	settings := typescriptSettings{options: map[string]json.RawMessage{}}
	if extends, ok := fields["extends"]; ok {
		var base string
		typescriptSetting(file, "extends", extends, &base)
		settings = readTypescriptSettings(fsys, base, append(seen, file)...)
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		switch name {
		case "extends":
		case "include":
			settings.include = nil
			typescriptSetting(file, name, fields[name], &settings.include)
		case "exclude":
			settings.exclude = nil
			typescriptSetting(file, name, fields[name], &settings.exclude)
		case "compilerOptions":
			options := map[string]json.RawMessage{}
			typescriptSetting(file, name, fields[name], &options)
			for _, option := range slices.Sorted(maps.Keys(options)) {
				if !slices.Contains(typescriptNeutral, option) && !slices.Contains(typescriptOutput, option) {
					sdkFail(file, 0, "the guard does not know the compiler option %s", option)
				}
			}
			maps.Copy(settings.options, options)
		default:
			sdkFail(file, 0, "the guard does not know the compiler setting %s", name)
		}
	}
	return settings
}

// typescriptSetting reads one value of a settings file. The value null leaves
// the zero value, as the compiler does.
func typescriptSetting(file, name string, value json.RawMessage, to any) {
	if err := json.Unmarshal(value, to); err != nil {
		sdkFail(file, 0, "%s: %v", name, err)
	}
}

// read reads the value of an option into to. An option that file does not set
// leaves it as it is.
func (settings typescriptSettings) read(file, option string, to any) {
	if value, ok := settings.options[option]; ok {
		typescriptSetting(file, option, value, to)
	}
}

// typescriptWrites returns the files that the compiler writes for a module in
// src with the settings in file.
func typescriptWrites(fsys fs.FS, file, module string) []string {
	settings := readTypescriptSettings(fsys, file)
	on := func(option string) (value bool) {
		settings.read(file, option, &value)
		return value
	}
	dir := func(option string) (value string) {
		settings.read(file, option, &value)
		return value
	}
	if !slices.Equal(settings.include, []string{"src/**/*"}) {
		sdkFail(file, 0, "the guard cannot tell the modules of the build from include %q", settings.include)
	}
	for _, pattern := range settings.exclude {
		suffix, anywhere := strings.CutPrefix(pattern, "**/*")
		if strings.ContainsAny(suffix, "*?$") {
			sdkFail(file, 0, "the guard cannot tell what exclude %q leaves out", pattern)
		}
		if anywhere && strings.HasSuffix(module, suffix) || !anywhere && strings.HasPrefix(module+"/", path.Clean(pattern)+"/") {
			return nil
		}
	}
	root := dir(optionRootDir)
	if root == "" {
		sdkFail(file, 0, "the compiler option %s is missing", optionRootDir)
	}
	name, below := module, true
	if root = path.Clean(root); root != "." {
		name, below = strings.CutPrefix(module, root+"/")
	}
	if !below || on(optionNoEmit) {
		return nil
	}
	name = strings.TrimSuffix(name, ".ts")
	var files []string
	if !on(optionDeclarationOnly) {
		files = append(files, path.Join(dir(optionOutDir), name+".js"))
	}
	if on(optionDeclaration) {
		files = append(files, path.Join(cmp.Or(dir(optionDeclarationDir), dir(optionOutDir)), name+".d.ts"))
	}
	return files
}

// typescriptName matches a name in a type, also one with its module.
var typescriptName = regexp.MustCompile(`[\w$./@-]+`)

type typescriptPackage struct {
	fsys fs.FS
	// modules holds the exports of each module that was read, by name.
	modules map[string]map[string][]sdkLine
	// names holds what the names in each module stand for.
	names map[string]*typescriptNames
	// published holds the name that the package exports a declaration under, by
	// its full name.
	published map[string]string
}

// typescriptNames says where the names in a module come from.
type typescriptNames struct {
	// locals holds each name that the module declares or imports. One that it
	// declares has the empty import.
	locals map[string]typescriptImport
	// exports holds the names that the module offers, and all the modules of
	// which it offers everything.
	exports map[string]typescriptImport
	all     []string
}

// bindings reads the names of a module, and none of its types.
func (p *typescriptPackage) bindings(file string) *typescriptNames {
	if names := p.names[file]; names != nil {
		return names
	}
	names := &typescriptNames{locals: map[string]typescriptImport{}, exports: map[string]typescriptImport{}}
	p.names[file] = names
	var plain *typescriptPackage
	r := newReader(p.fsys, file, typescript)
	for !r.done() {
		if r.accept("import") {
			r.inside(r.statement()).imports(names.locals)
			continue
		}
		public := r.accept("export")
		if public && r.typesListed() {
			r.next()
		}
		switch {
		case public && r.accept("*"):
			names.all = append(names.all, r.from())
		case public && r.peek() == "{":
			listed := r.split(r.group("an export"), ",")
			file := ""
			if !r.accept(";") {
				file = r.from()
			}
			for _, n := range listed {
				name, exported, _ := n.typescriptItem("an export", nil)
				names.exports[exported] = typescriptImport{file: file, name: name}
			}
		default:
			name, _ := plain.declaration(r)
			names.locals[name] = typescriptImport{}
			if public {
				names.exports[name] = typescriptImport{name: name}
			}
		}
	}
	return names
}

// typesListed reports whether the word type comes before a list of exports, and
// so declares nothing.
func (r *sdkReader) typesListed() bool {
	return r.peek() == keywordType && len(r.tokens) > 1 && slices.Contains([]string{"*", "{"}, r.tokens[1].text)
}

// exported returns the full name of the declaration that a module offers under
// a name, or nothing when it offers none. seen holds the names on the way, as
// two modules can offer everything of each other.
func (p *typescriptPackage) exported(file, name string, seen ...string) string {
	at := file + " " + name
	if slices.Contains(seen, at) {
		return ""
	}
	seen = append(slices.Clone(seen), at)
	names := p.bindings(file)
	if from, ok := names.exports[name]; ok {
		if from.file != "" {
			return p.exported(from.file, from.name, seen...)
		}
		return p.local(file, from.name, seen...)
	}
	for _, from := range names.all {
		if full := p.exported(from, name, seen...); full != "" {
			return full
		}
	}
	return ""
}

// local returns the full name of what a name in a module stands for: its module
// and the name there. It returns nothing for a name that the module does not
// bind, such as one that is built in.
func (p *typescriptPackage) local(file, name string, seen ...string) string {
	from, ok := p.bindings(file).locals[name]
	switch {
	case !ok:
		return ""
	case from.module != "":
		return strings.TrimSuffix(from.module+"."+from.name, ".")
	case from.file == "":
		return "./" + strings.TrimSuffix(file, ".ts") + "." + name
	case from.name == "": // the module as a whole
		return "./" + strings.TrimSuffix(from.file, ".ts")
	}
	full := p.exported(from.file, from.name, seen...)
	if full == "" {
		sdkFail(file, 0, "%q is imported from %s, which does not export it", from.name, from.file)
	}
	return full
}

// publish records the names that the package exports. A caller knows a type by
// that name, so the file that declares it can change.
func (p *typescriptPackage) publish(index string) {
	names := map[string]bool{}
	var add func(file string, seen ...string)
	add = func(file string, seen ...string) {
		if slices.Contains(seen, file) {
			return
		}
		for name := range p.bindings(file).exports {
			names[name] = true
		}
		for _, from := range p.bindings(file).all {
			add(from, append(slices.Clone(seen), file)...)
		}
	}
	add(index)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		full := p.exported(index, name)
		if p.published[full] == "" || strings.HasSuffix(full, "."+name) {
			p.published[full] = typescriptOwn + name
		}
	}
}

// typescriptOwn comes before a name that the package exports.
const typescriptOwn = "package."

// typeText writes a type of r with the full name of each type in it, because an
// import can change while the name that it gives stays.
func (p *typescriptPackage) typeText(r *sdkReader, tokens []sdkToken) string {
	if p == nil {
		return typeText(tokens)
	}
	var out []sdkToken
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		full := ""
		if t.word() && !t.quoted && !typescriptLabel(tokens, i) {
			full = p.local(r.file, t.text)
		}
		if full == "" {
			out = append(out, t)
			continue
		}
		from := p.bindings(r.file).locals[t.text]
		if from.file != "" && from.name == "" && i+2 < len(tokens) && tokens[i+1].text == "." {
			i += 2
			if full = p.exported(from.file, tokens[i].text); full == "" {
				sdkFail(r.file, t.line, "%s does not export %q", from.file, tokens[i].text)
			}
		}
		if name := p.published[full]; name != "" {
			full = name
		}
		t.text, t.full = full, true
		out = append(out, t)
	}
	return typeText(out)
}

// typescriptLabel reports whether the word at i in a type names a member or a
// parameter, and no type.
func typescriptLabel(tokens []sdkToken, i int) bool {
	is := func(i int, texts ...string) bool {
		return i >= 0 && i < len(tokens) && !tokens[i].quoted && slices.Contains(texts, tokens[i].text)
	}
	if is(i-1, ".", "{", ";") || is(i+1, "(", "in", "is") {
		return true
	}
	colon := is(i+1, ":") || is(i+1, "?") && is(i+2, ":")
	// After one of these, the colon belongs to a conditional type.
	return colon && !is(i-1, "?", "|", "&", "=>", "keyof", "typeof")
}

// typescriptExports returns the lines of each name that a caller of the package
// gets from index.
func typescriptExports(fsys fs.FS, index string) map[string][]sdkLine {
	p := &typescriptPackage{
		fsys: fsys, modules: map[string]map[string][]sdkLine{}, names: map[string]*typescriptNames{}, published: map[string]string{},
	}
	p.publish(index)
	return p.module(index)
}

func (p *typescriptPackage) module(file string) map[string][]sdkLine {
	if exports, ok := p.modules[file]; ok {
		return exports
	}
	exports := map[string][]sdkLine{}
	p.modules[file] = exports
	// locals holds every declaration of the module by its name in it.
	locals := map[string][]sdkLine{}
	imports := p.bindings(file).locals
	// all holds what `export *` offers. A name that the module exports itself
	// takes the place of one in it.
	all := map[string][]sdkLine{}
	var listed []typescriptExport
	r := newReader(p.fsys, file, typescript)
	for !r.done() {
		if r.accept("import") {
			r.statement()
			continue
		}
		public := r.accept("export")
		as := slices.Clone[[]sdkLine]
		if public && r.typesListed() {
			r.next()
			as = typesOnly
		}
		switch {
		case public && r.accept("*"):
			for name, lines := range p.module(r.from()) {
				all[name] = append(all[name], as(lines)...)
			}
		case public && r.peek() == "{":
			listed = append(listed, p.list(r, exports, as)...)
		default:
			name, lines := p.declaration(r)
			locals[name] = append(locals[name], lines...)
			if public {
				exports[name] = append(exports[name], lines...)
			}
		}
	}
	for _, l := range listed { // a declaration can follow its export
		lines := locals[l.name]
		if from := imports[l.name]; from.file != "" && from.name != "" {
			lines = from.as(p.module(from.file)[from.name])
		}
		if lines == nil {
			sdkFail(file, l.line, "%q is exported, but no module of the package declares it", l.name)
		}
		exports[l.exported] = append(exports[l.exported], l.as(lines)...)
	}
	for name, lines := range all {
		if exports[name] == nil {
			exports[name] = lines
		}
	}
	return exports
}

// typescriptAs returns what an import or an export passes on of a declaration:
// all of it, or only its type.
type typescriptAs func([]sdkLine) []sdkLine

// typescriptExport is a name of the module that an export list without a
// source offers.
type typescriptExport struct {
	name, exported string
	line           int
	as             typescriptAs
}

// typescriptImport is a name of another module. One of the package has a file,
// and any other the module as the source names it. Without a name it stands for
// the whole module.
type typescriptImport struct {
	file, module, name string
	as                 typescriptAs
}

// typescriptItem reads one name of an import or export list, and the name it
// gets there. as holds for the names without the word type.
func (r *sdkReader) typescriptItem(what string, as typescriptAs) (name, renamed string, itemAs typescriptAs) {
	name = r.name(what)
	if name == keywordType && !r.done() && r.peek() != "as" {
		name, as = r.name(what), typesOnly
	}
	renamed = name
	if r.accept("as") {
		renamed = r.name(what)
	}
	r.end(what)
	return name, renamed, as
}

// imports adds the names that an import statement gives to its module.
func (r *sdkReader) imports(names map[string]typescriptImport) {
	if !r.done() && r.tokens[0].quoted { // it only runs the module
		return
	}
	from := typescriptImport{as: slices.Clone[[]sdkLine]}
	if r.accept(keywordType) {
		from.as = typesOnly
	}
	clause := r.until(false, importFrom)
	r.expect(importFrom, "an import")
	module := strings.Trim(r.next(), `'"`)
	r.end("an import")
	if strings.HasPrefix(module, ".") {
		from.file = typescriptFile(r.file, module)
	} else {
		from.module = module
	}
	for _, part := range r.split(clause, ",") {
		switch {
		case part.accept("*"):
			part.expect("as", "an import")
			names[part.name("an import")] = from
		case part.peek() == "{":
			for _, n := range r.split(part.group("an import"), ",") {
				name, local, as := n.typescriptItem("an import", from.as)
				names[local] = typescriptImport{from.file, from.module, name, as}
			}
		default:
			whole := from
			whole.name = "default"
			names[part.name("an import")] = whole
		}
		part.end("an import")
	}
}

// typescriptFile returns the file of a module by its path from another file.
func typescriptFile(from, module string) string {
	return path.Join(path.Dir(from), strings.TrimSuffix(module, ".js")) + ".ts"
}

// from returns the file of the module that the rest of an export statement
// names.
func (r *sdkReader) from() string {
	r.expect(importFrom, "an export")
	if r.done() || !r.tokens[0].quoted {
		r.fail("an export")
	}
	name := strings.Trim(r.next(), `'"`)
	r.expect(";", "an export")
	if !strings.HasPrefix(name, ".") {
		sdkFail(r.file, 0, "an export from the package %q", name)
	}
	return typescriptFile(r.file, name)
}

// list reads an export list. It adds the names of another module to exports,
// and returns those of this module.
func (p *typescriptPackage) list(r *sdkReader, exports map[string][]sdkLine, as typescriptAs) []typescriptExport {
	var listed []typescriptExport
	names := r.split(r.group("an export"), ",")
	var source map[string][]sdkLine
	if !r.accept(";") {
		source = p.module(r.from())
	}
	for _, n := range names {
		line := n.tokens[0].line
		name, exported, as := n.typescriptItem("an export", as)
		if source == nil {
			listed = append(listed, typescriptExport{name, exported, line, as})
			continue
		}
		lines := source[name]
		if lines == nil {
			sdkFail(r.file, line, "%q is not exported by its module", name)
		}
		exports[exported] = append(exports[exported], as(lines)...)
	}
	return listed
}

// statement drops the tokens to the semicolon. A declaration before it means
// that the semicolon is missing.
func (r *sdkReader) statement() []sdkToken {
	tokens := r.until(false, ";")
	r.expect(";", "a statement")
	for i, t := range tokens {
		if i > 0 && t.col == 0 && slices.Contains([]string{"export", "import", keywordClass, "function", keywordInterface}, t.text) {
			sdkFail(r.file, t.line, "a statement without a semicolon before %q", t.text)
		}
	}
	return tokens
}

// declaration reads one declaration. With p it writes each type in it in full,
// and without p as the source has it.
func (p *typescriptPackage) declaration(r *sdkReader) (name string, lines []sdkLine) {
	declared := r.accept("declare") // the declaration of a value that is elsewhere
	abstract := r.accept(keywordAbstract)
	async := r.accept(keywordAsync)
	kind := r.next()
	line := r.line()
	r.public = ""
	if p != nil && p.published["./"+strings.TrimSuffix(r.file, ".ts")+"."+r.peek()] != "" {
		r.public = r.peek()
	}
	switch kind {
	case keywordClass, keywordInterface:
		name = r.name("a type")
		if abstract {
			kind = "abstract-class"
		}
		lines = append(lines, sdkLine{"", kind, p.typeText(r, r.until(true, "{"))})
		in := r.inside(r.group("a type"))
		for !in.done() {
			lines = append(lines, p.member(in, kind == keywordInterface)...)
		}
	case keywordEnum:
		name = r.name("an enum")
		lines = append(lines, sdkLine{"", kind, ""})
		lines = append(lines, r.typescriptValues(r.group("an enum"))...)
	case "function":
		name = r.name("a function")
		if async {
			kind = "async-function"
		}
		lines = p.function(r, "", kind, false)
	case keywordConst, "let":
		name = r.name("a constant")
		in := r.inside(r.statement())
		typ := ""
		if in.accept(":") {
			typ = p.typeText(r, in.until(true, "="))
		}
		p.typed(r, line, typ, "the constant "+name+" has no type")
		lines = append(lines, sdkLine{"", kindConstant, typ})
	case keywordType:
		name = r.name("a type")
		lines = append(lines, sdkLine{"", kind, p.typeText(r, r.statement())})
	default:
		sdkFail(r.file, 0, "unknown form of a declaration: %q before %q", kind, r.peek())
	}
	if !declared && kind != keywordInterface && kind != keywordType {
		lines = append(lines, typescriptValue)
	}
	return name, lines
}

// typescriptValues returns the value of each member of an enum, such as "= 1".
// A member without a value has the one of the member before it plus one, so
// another order or a member before it changes a value that the source does not
// show. TypeScript allows no such member after a text.
func (r *sdkReader) typescriptValues(body []sdkToken) []sdkLine {
	var lines []sdkLine
	next, counts := int64(0), true
	for _, member := range r.split(body, ",") {
		name := member.name("a value")
		value := ""
		switch given := member.accept("="); {
		case given && len(member.tokens) == 1 && strings.ContainsRune(`'"`, rune(member.peek()[0])):
			value, counts = member.next(), false
		case given:
			next, counts = member.integer("the number of a value", nil), true
		case !counts || !member.done():
			member.fail("the value of a member")
		}
		if counts {
			value = strconv.FormatInt(next, 10)
			next++
		}
		lines = append(lines, sdkLine{"." + name, "value", "= " + value})
	}
	return lines
}

func (p *typescriptPackage) member(r *sdkReader, inInterface bool) []sdkLine {
	modifiers := map[string]bool{}
	for slices.Contains([]string{
		keywordPublic, keywordPrivate, keywordProtected, keywordStatic, keywordAbstract, keywordAsync, keywordReadonly, "get", "set", "override", "declare",
	}, r.peek()) && len(r.tokens) > 1 && !slices.Contains([]string{"(", ":", "?", "<", "=", ";"}, r.tokens[1].text) {
		modifiers[r.next()] = true
	}
	prefix := typescriptPrefix(modifiers)
	private := modifiers[keywordPrivate] || r.accept("#")
	if private {
		p = nil // no caller sees its types
	}
	var lines []sdkLine
	if inInterface && r.peek() == "[" {
		lines = []sdkLine{{".[]", "index", p.typeText(r, r.until(true, ";", ","))}}
		if !r.accept(";") {
			r.expect(",", "an index")
		}
		return lines
	}
	line := r.line()
	name := r.name("a member")
	optional := r.accept("?")
	r.accept("!")
	// Every type that has the interface or extends the class must have it. An
	// abstract member is needed also when it is optional.
	required := inInterface && !optional || modifiers[keywordAbstract]
	switch {
	case r.peek() == "(" || r.peek() == "<":
		kind := "method"
		if modifiers["get"] {
			kind = "getter"
		} else if modifiers["set"] {
			kind = "setter"
		}
		lines = p.function(r, "."+name, requiredIf(required, prefix+kind), name == "constructor")
		if optional { // a caller has to check that the method is there
			lines[0].detail = strings.TrimSpace("optional " + lines[0].detail)
		}
	default:
		typ := ""
		if r.accept(":") {
			typ = p.typeText(r, r.until(true, "=", ";", ","))
		}
		p.typed(r, line, typ, "the field "+r.public+"."+name+" has no type")
		if optional {
			typ = strings.TrimSpace("optional " + typ)
		}
		if r.accept("=") {
			r.until(false, ";")
		}
		if !r.accept(";") && !(inInterface && (r.accept(",") || r.done())) {
			r.fail("a member")
		}
		lines = []sdkLine{{"." + name, requiredIf(required, prefix+"field"), typ}}
	}
	if private {
		return nil
	}
	return lines
}

// typescriptPrefix returns the modifiers that a caller or a subclass depends
// on, as the start of the kind of a member.
func typescriptPrefix(modifiers map[string]bool) string {
	prefix := ""
	for _, m := range []string{keywordProtected, keywordStatic, keywordAbstract, keywordReadonly} {
		if modifiers[m] {
			prefix += m + "-"
		}
	}
	return prefix
}

// typed refuses a public declaration without a type in the source: typ is its
// text. The compiler infers such a type from the code, so it can change while
// the line in the baseline stays. p is nil for a private member.
func (p *typescriptPackage) typed(r *sdkReader, line int, typ, problem string) {
	if p != nil && r.public != "" && typ == "" {
		sdkFail(r.file, line, "%s, and the guard does not infer it", problem)
	}
}

func (p *typescriptPackage) function(r *sdkReader, suffix, kind string, constructor bool) []sdkLine {
	line := r.line()
	generics := ""
	if r.peek() == "<" {
		generics = "<" + p.typeText(r, r.group("a function")) + ">"
	}
	parameters := r.split(r.group("a function"), ",")
	result := ""
	if r.peek() == ":" {
		tokens := r.until(true, "{", ";", ",")
		result = p.typeText(r, tokens[1:])
	}
	if !constructor && !strings.HasSuffix(kind, "setter") { // these have no result
		p.typed(r, line, result, r.public+suffix+" has no type for its result")
	}
	// The last method of an interface can go without a separator.
	if !r.accept(";") && !r.accept(",") && !r.done() {
		r.group("a function")
	}
	lines := []sdkLine{{suffix, kind, strings.TrimSpace(generics + " " + result)}}
	for i, param := range parameters {
		// A modifier makes the parameter of a constructor a field as well.
		modifiers := map[string]bool{}
		for constructor && slices.Contains([]string{keywordPublic, keywordReadonly, keywordPrivate, keywordProtected, "override"}, param.peek()) {
			modifiers[param.next()] = true
		}
		rest := param.accept(ellipsis)
		line := param.line()
		name := param.name("a parameter")
		undefined := param.accept("?")
		typ := ""
		if param.accept(":") {
			typ = p.typeText(r, param.until(true, "="))
		}
		p.typed(r, line, typ, "the parameter "+name+" of "+r.public+suffix+" has no type")
		value := param.accept("=")
		optional := value || undefined || rest
		if !optional {
			param.end("a parameter")
		}
		detail := strings.TrimSuffix(name+": "+typ, ": ")
		if rest {
			detail = ellipsis + detail
		}
		lines = append(lines, sdkLine{fmt.Sprintf("%s.%d", suffix, i+1), requiredIf(!optional, "parameter"), detail})
		if value {
			lines = append(lines, sdkLine{fmt.Sprintf("%s.%d", suffix, i+1), kindDefault, typeText(param.tokens)})
		}
		if len(modifiers) > 0 && !modifiers[keywordPrivate] {
			if undefined {
				typ = strings.TrimSpace("optional " + typ)
			}
			lines = append(lines, sdkLine{"." + name, typescriptPrefix(modifiers) + "field", typ})
		}
	}
	return lines
}

// C#.

// csharpTests is the directory that the project takes out of the library, and
// csharpTestFiles the pattern it does that with.
const (
	csharpTests     = "Tests"
	csharpTestFiles = csharpTests + "/**"
)

// The properties that say what a consumer of the library refers to.
const (
	propertyAssembly   = "AssemblyName"
	propertyPackage    = "PackageId"
	propertyFramework  = "TargetFramework"
	propertyFrameworks = "TargetFrameworks"
)

// propertyUsings makes the compiler add csharpImplicit to every file.
const propertyUsings = "ImplicitUsings"

// csharpProperties and csharpItems hold what a project can set without a change
// of the files that it compiles. Any other property or item is refused.
var (
	csharpProperties = []string{
		propertyAssembly, "Authors", "Company", "Copyright", "Description", "GenerateDocumentationFile", propertyUsings,
		"LangVersion", "Nullable", "PackageIcon", propertyPackage, "PackageLicenseExpression", "PackageProjectUrl",
		"PackageReadmeFile", "PackageReleaseNotes", "PackageTags", "Product", "RepositoryType", "RepositoryUrl",
		"RootNamespace", propertyFramework, propertyFrameworks, "Version", "VersionPrefix", "VersionSuffix",
	}
	csharpIdentifying = []string{propertyAssembly, propertyPackage, propertyFramework, propertyFrameworks, propertyUsings}
	csharpItems       = []string{"Content", "EmbeddedResource", "None", "PackageReference", "Protobuf"}
)

// csharpImported returns an error for a file in dir that the build reads
// without a word about it in the project. It can change the compiled files.
func csharpImported(fsys fs.FS, dir string) error {
	for _, name := range []string{"Directory.Build.props", "Directory.Build.targets", "Directory.Build.rsp", "Directory.Packages.props"} {
		file := path.Join(dir, name)
		if _, err := fs.Stat(fsys, file); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: %w: the build of the C# SDK imports it", file, errSDKSourceForm)
		}
	}
	return nil
}

// csharpFiles returns the source files that the project compiles, the lines
// that identify the library it builds and the types it generates, and the
// namespaces that the project imports in every file.
func csharpFiles(fsys fs.FS) (files, identity, used []string) {
	skip := []string{"bin", "obj", csharpTests}
	if err := csharpImported(fsys, "."); err != nil {
		panic(sdkFailure{err})
	}
	for i, project := range sdkFiles(fsys, ".", ".csproj", skip...) {
		if i > 0 || path.Dir(project) != "." {
			sdkFail(project, 0, "the SDK has another project than the one in its directory")
		}
		if _, err := fs.Stat(fsys, project+".user"); !errors.Is(err, fs.ErrNotExist) {
			sdkFail(project+".user", 0, "the project imports it")
		}
		tests, properties := csharpProject(fsys, project)
		if !tests {
			skip = skip[:2]
		}
		identity = slices.Concat(csharpIdentity(project, properties), csharpGenerated(fsys, project))
		if setting := properties[propertyUsings]; setting == "enable" || setting == "true" {
			used = csharpImplicit
		}
	}
	files = slices.DeleteFunc(sdkFiles(fsys, ".", ".cs", skip...), func(file string) bool {
		// The build leaves out each directory whose name starts with a dot.
		return strings.HasPrefix(file, ".") && strings.Contains(file, "/") || strings.Contains(path.Dir(file), "/.")
	})
	return files, identity, used
}

// csharpIdentity lists the name of the assembly, that of the package and the
// frameworks that the library supports. The build takes the name of the project
// for an assembly without one, and that of the assembly for the package.
func csharpIdentity(project string, properties map[string]string) []string {
	assembly := cmp.Or(properties[propertyAssembly], strings.TrimSuffix(path.Base(project), path.Ext(project)))
	lines := []string{
		"assembly name " + assembly,
		"assembly package " + cmp.Or(properties[propertyPackage], assembly),
	}
	one, several := properties[propertyFramework], properties[propertyFrameworks]
	if one != "" && several != "" || strings.Contains(one, ";") {
		sdkFail(project, 0, "the guard cannot tell which frameworks %q and %q are", one, several)
	}
	for _, framework := range strings.Split(cmp.Or(one, several), ";") {
		if framework = strings.TrimSpace(framework); framework != "" {
			lines = append(lines, "assembly framework "+framework)
		}
	}
	return lines
}

// The settings of a Protobuf item that decide which types are public.
const (
	protobufInclude  = "Include"
	protobufAccess   = "Access"
	protobufServices = "GrpcServices"
)

// csharpContracts is the directory of the .proto files that TestProto guards,
// as the project names it.
const csharpContracts = "../../proto/"

// protobufValues holds the values of each setting. The first is the one that
// the build takes for an item without the setting.
var protobufValues = map[string][]string{
	protobufAccess:   {"Public", "Internal"},
	protobufServices: {"Both", "Client", "Server", "None"},
}

// protobufGroup is an ItemGroup with its Protobuf items.
type protobufGroup struct {
	Attributes []xml.Attr     `xml:",any,attr"`
	Items      []protobufItem `xml:"Protobuf"`
}

type protobufItem struct {
	Attributes []xml.Attr `xml:",any,attr"`
	Elements   []struct {
		XMLName    xml.Name
		Attributes []xml.Attr `xml:",any,attr"`
		Elements   []struct{} `xml:",any"`
		Value      string     `xml:",chardata"`
	} `xml:",any"`
}

// csharpGenerated lists what the build generates from .proto files as public
// types: the messages of a file with the access Public, and the client and the
// server that the same item asks for. The gRPC contract has the names in the
// file. An item with the access Internal adds nothing that a caller can use.
func csharpGenerated(fsys fs.FS, project string) []string {
	var content struct {
		Groups []protobufGroup `xml:"ItemGroup"`
	}
	if err := xml.Unmarshal([]byte(sdkRead(fsys, project)), &content); err != nil {
		sdkFail(project, 0, "%v", err)
	}
	var lines []string
	read := map[string]bool{}
	for _, group := range content.Groups {
		for _, item := range group.Items {
			if len(group.Attributes) > 0 {
				sdkFail(project, 0, "the guard cannot tell when the build takes the group of a Protobuf item")
			}
			settings := item.settings(project)
			file := path.Clean(settings[protobufInclude])
			if read[file] {
				sdkFail(project, 0, "the project has two Protobuf items for %s", file)
			}
			read[file] = true
			if settings[protobufAccess] != "Public" {
				continue
			}
			line := "assembly protobuf " + file + " "
			lines = append(lines, line+protobufAccess+" Public")
			for _, service := range []string{"Client", "Server"} {
				if s := settings[protobufServices]; s == service || s == "Both" {
					lines = append(lines, line+protobufServices+" "+service)
				}
			}
		}
	}
	return lines
}

// settings returns each setting of the item, from an attribute or an element.
// It refuses one that can change the types in a way the guard does not know.
func (item protobufItem) settings(project string) map[string]string {
	settings := map[string]string{}
	set := func(name, value string) {
		known := slices.Contains(protobufValues[name], value)
		if name == protobufInclude {
			known = !strings.ContainsAny(value, "$@%*?;\\") && path.Ext(value) == ".proto" &&
				strings.HasPrefix(path.Clean(value), csharpContracts)
		}
		if _, again := settings[name]; again || !known {
			sdkFail(project, 0, "the guard cannot tell what a Protobuf item with %s=%q generates", name, value)
		}
		settings[name] = value
	}
	for _, a := range item.Attributes {
		set(a.Name.Local, a.Value)
	}
	for _, e := range item.Elements {
		if len(e.Attributes)+len(e.Elements) > 0 {
			sdkFail(project, 0, "the guard cannot tell the value of <%s> in a Protobuf item", e.XMLName.Local)
		}
		set(e.XMLName.Local, e.Value)
	}
	if settings[protobufInclude] == "" {
		sdkFail(project, 0, "a Protobuf item without %s", protobufInclude)
	}
	for name, values := range protobufValues {
		settings[name] = cmp.Or(settings[name], values[0])
	}
	return settings
}

// csharpProject refuses a project with a rule that can change the compiled
// files, and reports whether the project leaves out the tests. That is the one
// such rule that it knows. The properties are those of csharpIdentity.
func csharpProject(fsys fs.FS, file string) (tests bool, properties map[string]string) {
	properties = map[string]string{}
	var value strings.Builder
	var open []string // the elements around the current one
	var group xml.StartElement
	for d := xml.NewDecoder(strings.NewReader(sdkRead(fsys, file))); ; {
		token, err := d.Token()
		line, _ := d.InputPos()
		if errors.Is(err, io.EOF) {
			return tests, properties
		}
		if err != nil {
			sdkFail(file, line, "%v", err)
		}
		if text, ok := token.(xml.CharData); ok {
			value.Write(text)
			continue
		}
		if end, ok := token.(xml.EndElement); ok {
			if len(open) == 3 && slices.Contains(csharpIdentifying, end.Name.Local) {
				properties[end.Name.Local] = strings.TrimSpace(value.String())
				if strings.ContainsAny(value.String(), "$@%") {
					sdkFail(file, line, "the guard cannot tell the value %q of <%s>", value.String(), strings.Join(open, "/"))
				}
			}
			open = open[:len(open)-1]
			continue
		}
		e, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		open = append(open, e.Name.Local)
		known := true
		switch len(open) {
		case 1:
			known = slices.ContainsFunc(e.Attr, func(a xml.Attr) bool { return a.Name.Local == "Sdk" && a.Value == "Microsoft.NET.Sdk" })
		case 2:
			group = e
			known = e.Name.Local == "PropertyGroup" || e.Name.Local == "ItemGroup"
		case 3:
			switch {
			case group.Name.Local == "PropertyGroup":
				known = slices.Contains(csharpProperties, e.Name.Local)
				if slices.Contains(csharpIdentifying, e.Name.Local) {
					// A condition leaves open which value the build takes.
					known = len(group.Attr) == 0 && len(e.Attr) == 0
					value.Reset()
				}
			case e.Name.Local == "Compile":
				known = len(group.Attr) == 0 && len(e.Attr) == 1 && e.Attr[0].Name.Local == "Remove" && e.Attr[0].Value == csharpTestFiles
				tests = true
			default:
				known = slices.Contains(csharpItems, e.Name.Local)
			}
		}
		if !known {
			var text strings.Builder
			for _, a := range e.Attr {
				fmt.Fprintf(&text, " %s=%q", a.Name.Local, a.Value)
			}
			sdkFail(file, line, "the guard cannot tell what <%s%s> builds", strings.Join(open, "/"), text.String())
		}
	}
}

// csharpAPI lists the public types of the library. An overload has the types
// of its parameters in its symbol.
func csharpAPI(fsys fs.FS) []string {
	c := &csharpReader{implicit: map[string]string{}, constructed: map[string]bool{}, open: map[string]string{}, closed: map[string]bool{}}
	files, identity, used := csharpFiles(fsys)
	c.types, c.global = map[string]bool{}, csharpScope{used: used, aliases: map[string]*sdkReader{}}
	readers := make([]*sdkReader, len(files))
	for i, file := range files {
		readers[i] = newReader(fsys, file, csharp)
		c.declared(readers[i].inside(readers[i].tokens), "")
	}
	for _, r := range readers {
		c.scope = &csharpScope{used: slices.Clone(c.global.used), aliases: maps.Clone(c.global.aliases)}
		c.namespace(r, "")
	}
	for name, kind := range c.implicit {
		c.add(!c.constructed[name], name+".new()", kind, "")
	}
	for symbol, owner := range c.open {
		c.add(!c.closed[owner], symbol, "overridable", "")
	}
	for _, value := range c.named {
		// The value of an enum or a constant of the SDK has a line of its own.
		name := typeText(value.tokens)
		if !slices.ContainsFunc(c.out, func(line string) bool {
			return kindOf(line) == "value" && strings.HasSuffix("."+symbolOf(line), "."+name)
		}) {
			value.refuse("a default, which is no public value of the SDK")
		}
	}
	if len(c.out) == 0 { // a project alone is no API
		return nil
	}
	return append(c.out, identity...)
}

type csharpReader struct {
	out []string
	// implicit holds, by class, the kind of the constructor that C# supplies.
	implicit map[string]string
	// constructed holds the classes that C# supplies no constructor for.
	constructed map[string]bool
	// open holds the type of each member whose modifiers allow an override.
	open map[string]string
	// closed holds the types that no other type can derive from.
	closed map[string]bool
	// named holds each default that is the name of a value.
	named []*sdkReader
	// types holds the full name of every type in the source, public or not.
	types map[string]bool
	// global has what the project and each "global using" import in every file,
	// and scope what the current place in a file imports.
	global csharpScope
	scope  *csharpScope
	// at is the namespace or the type around the current declaration, followed
	// by the type parameters of the declaration.
	at string
}

const kindConstructor = "constructor"

func (c *csharpReader) add(public bool, symbol, kind, detail string) {
	if public {
		c.out = append(c.out, sdkLine{"", kind, detail}.at(symbol))
	}
}

var csharpModifiers = []string{
	keywordPublic, keywordPrivate, keywordProtected, "internal", keywordStatic, keywordAbstract, "sealed", "virtual", "override",
	keywordAsync, keywordReadonly, keywordConst, "partial", "required", "new", "unsafe", "extern", "volatile", "file",
}

func csharpHead(r *sdkReader) (map[string]bool, []csharpAttribute) {
	var attributes []csharpAttribute
	for r.peek() == "[" {
		for _, in := range r.split(r.group("an attribute"), ",") {
			attributes = append(attributes, readCSharpAttribute(in))
		}
	}
	modifiers := map[string]bool{}
	for slices.Contains(csharpModifiers, r.peek()) {
		modifiers[r.next()] = true
	}
	return modifiers, attributes
}

// csharpAttribute is an attribute without its target.
type csharpAttribute struct {
	name string
	// space is the namespace, when the source writes it.
	space     string
	arguments *sdkReader
	line      int
}

func readCSharpAttribute(in *sdkReader) csharpAttribute {
	if len(in.tokens) > 1 && in.tokens[1].text == ":" { // the target, as in [property: A]
		in.tokens = in.tokens[2:]
	}
	line := 0
	if !in.done() {
		line = in.tokens[0].line
	}
	name := typeText(in.until(false, "("))
	at := strings.LastIndexAny(name, ".:") + 1
	space := strings.TrimRight(strings.TrimPrefix(name[:at], "global::"), ".:")
	return csharpAttribute{strings.TrimSuffix(name[at:], csharpAttributeSuffix), space, in, line}
}

// json lists the attributes that decide what a type or a member is in JSON, as
// JsonPropertyName does. A member that is not public can have one, too.
func (c *csharpReader) json(symbol string, attributes []csharpAttribute) {
	for _, a := range attributes {
		c.attribute(a)
		if strings.HasPrefix(a.name, "Json") {
			c.add(true, symbol+".json", requiredPrefix+a.name, typeText(c.typeofs(a.arguments)))
		}
	}
}

const (
	csharpAttributeSuffix = "Attribute"
	csharpJSON            = "System.Text.Json.Serialization"
	csharpSystem          = "System"
	csharpGeneric         = "System.Collections.Generic"
	csharpInjection       = "Microsoft.Extensions.DependencyInjection"
)

// csharpImplicit holds the namespaces of propertyUsings for Microsoft.NET.Sdk.
var csharpImplicit = []string{
	csharpSystem, csharpGeneric, "System.IO", "System.Linq", "System.Net.Http", "System.Threading", "System.Threading.Tasks",
}

// csharpKnown holds the namespace of each type of another library that the
// public API of the SDK names. The source does not say which of the imported
// namespaces has a type, so a name that is not here is refused.
var csharpKnown = map[string]string{
	"Action":                csharpSystem,
	"DateTime":              csharpSystem,
	"Exception":             csharpSystem,
	"IDisposable":           csharpSystem,
	"TimeSpan":              csharpSystem,
	"Type":                  csharpSystem,
	"Dictionary":            csharpGeneric,
	"IDictionary":           csharpGeneric,
	"List":                  csharpGeneric,
	"Stream":                "System.IO",
	"HttpClient":            "System.Net.Http",
	"CancellationToken":     "System.Threading",
	"Task":                  "System.Threading.Tasks",
	"JsonSerializerOptions": "System.Text.Json",
	"Utf8JsonReader":        "System.Text.Json",
	"Utf8JsonWriter":        "System.Text.Json",
	"JsonConverter":         csharpJSON,
	"GrpcChannel":           "Grpc.Net.Client",
	"IConfiguration":        "Microsoft.Extensions.Configuration",
	"IHttpClientBuilder":    csharpInjection,
	"IServiceCollection":    csharpInjection,
	"ILogger":               "Microsoft.Extensions.Logging",
	"IOptions":              "Microsoft.Extensions.Options",

	"JsonConstructorAttribute":   csharpJSON,
	"JsonConverterAttribute":     csharpJSON,
	"JsonDerivedTypeAttribute":   csharpJSON,
	"JsonExtensionDataAttribute": csharpJSON,
	"JsonIgnoreAttribute":        csharpJSON,
	"JsonIncludeAttribute":       csharpJSON,
	"JsonPolymorphicAttribute":   csharpJSON,
	"JsonPropertyNameAttribute":  csharpJSON,
	"JsonPropertyOrderAttribute": csharpJSON,
	"JsonRequiredAttribute":      csharpJSON,
}

// csharpBuiltin holds the types that the language itself names, and
// csharpAround the other words that it puts around a type.
var (
	csharpBuiltin = strings.Fields(`bool byte char decimal double dynamic float int long nint nuint object sbyte short string uint ulong
		ushort var void`)
	csharpAround = strings.Fields("class default enum global in new notnull out params readonly ref scoped struct this unmanaged where")
)

// csharpScope holds what the using directives of a file, or of a namespace in
// it, import there. The scope of the file has the empty namespace.
type csharpScope struct {
	outer     *csharpScope
	namespace string
	// used holds namespaces, and types whose nested types are imported.
	used    []string
	aliases map[string]*sdkReader
}

// using reads a using directive.
func (s *csharpScope) using(r *sdkReader) {
	const what = "a using"
	r.expect("using", what)
	r.accept(keywordStatic)
	in := r.inside(r.until(false, ";"))
	r.expect(";", what)
	if len(in.tokens) > 1 && in.tokens[1].text == "=" {
		name := in.name(what)
		in.next()
		if s.aliases != nil {
			s.aliases[name] = in
		}
		return
	}
	s.used = append(s.used, strings.TrimPrefix(typeText(in.tokens), "global::"))
}

// csharpInside returns the name of a member of a namespace or a type.
func csharpInside(owner, name string) string { return strings.TrimPrefix(owner+"."+name, ".") }

// csharpOuter returns the namespace or the type around another one.
func csharpOuter(name string) string { return name[:max(strings.LastIndex(name, "."), 0)] }

// declared notes the name of each type in r, and each "global using", because a
// file can use what a later one declares.
func (c *csharpReader) declared(r *sdkReader, owner string) {
	const what = "a declaration"
	for !r.done() {
		switch word := r.peek(); {
		case closers[word] != "" && word != "<":
			r.group(what)
		case word == "global" && len(r.tokens) > 1 && r.tokens[1].text == "using":
			r.next()
			c.global.using(r)
		case word == "namespace":
			r.next()
			name := csharpInside(owner, typeText(r.until(false, ";", "{")))
			if r.accept(";") {
				owner = name
			} else {
				c.declared(r.inside(r.group(what)), name)
			}
		case word == "delegate":
			r.next()
			head := r.until(true, "(", ";")
			for i := len(head) - 1; i >= 0; i-- { // after the name are only type parameters
				if head[i].word() && (i+1 == len(head) || head[i+1].text == "<") {
					c.types[csharpInside(owner, head[i].text)] = true
					break
				}
			}
		case slices.Contains([]string{keywordClass, keywordStruct, keywordInterface, keywordEnum, "record"}, word):
			r.next()
			if word == "record" && !r.accept(keywordClass) {
				r.accept(keywordStruct)
			}
			if r.done() || !r.tokens[0].word() || r.peek() == "where" { // a constraint
				continue
			}
			name := csharpInside(owner, r.next())
			c.types[name] = true
			r.until(true, "{", ";")
			if r.peek() == "{" {
				c.declared(r.inside(r.group(what)), name)
			}
		default:
			r.next()
		}
	}
}

// csharpParameters matches a list of type parameters in a symbol.
var csharpParameters = regexp.MustCompile(`<[^<>]*>`)

// lookup returns what a name without a namespace before it stands for: a type
// of the SDK, of csharpKnown or of an alias, or the namespace of an alias. As
// the compiler does, it goes from the type around the name out to the file.
func (c *csharpReader) lookup(r *sdkReader, line int, name string) string {
	scope := c.scope
	for at := csharpParameters.ReplaceAllString(c.at, ""); ; at = csharpOuter(at) {
		if full := csharpInside(at, name); c.types[full] {
			return full
		}
		if scope.namespace == at {
			if target := scope.aliases[name]; target != nil {
				// The other directives beside it do not count for an alias.
				alias := *c
				alias.at, alias.scope = at, &csharpScope{outer: scope.outer, namespace: at}
				return alias.typeText(target, target.tokens)
			}
			var found []string
			for _, used := range scope.used {
				for from := at; ; from = csharpOuter(from) { // the source can leave out the start
					full := csharpInside(csharpInside(from, used), name)
					if c.types[full] || from == "" && csharpKnown[name] == used {
						if !slices.Contains(found, full) {
							found = append(found, full)
						}
						break
					}
					if from == "" {
						break
					}
				}
			}
			if len(found) > 1 {
				sdkFail(r.file, line, "%q can be %s", name, strings.Join(found, " or "))
			}
			if len(found) == 1 {
				return found[0]
			}
			if scope.outer != nil {
				scope = scope.outer
			}
		}
		if at == "" {
			return ""
		}
	}
}

// fullName returns the full name of a type that r writes as names, with dots
// between them. It refuses one that can come from any imported namespace.
func (c *csharpReader) fullName(r *sdkReader, line int, names []string) string {
	whole := strings.Join(names, ".")
	if full := c.lookup(r, line, names[0]); full != "" {
		return full + strings.TrimPrefix(whole, names[0])
	}
	if len(names) > 1 { // the start of a namespace can be left out
		for at := csharpParameters.ReplaceAllString(c.at, ""); at != ""; at = csharpOuter(at) {
			for i := 2; i <= len(names); i++ {
				if c.types[csharpInside(at, strings.Join(names[:i], "."))] {
					return csharpInside(at, whole)
				}
			}
		}
	}
	imported := false
	for scope := c.scope; scope != nil; scope = scope.outer {
		imported = imported || len(scope.used) > 0
		for _, used := range scope.used {
			if root, _, _ := strings.Cut(used, "."); len(names) > 1 && root == names[0] {
				return whole
			}
		}
	}
	if imported {
		sdkFail(r.file, line, "the guard cannot tell the namespace of %q: write it in full, or add the type to csharpKnown", whole)
	}
	return whole
}

// resolved returns the tokens of a type with the full name of each type in it.
func (c *csharpReader) resolved(r *sdkReader, tokens []sdkToken) []sdkToken {
	parameters := strings.FieldsFunc(strings.Join(csharpParameters.FindAllString(c.at, -1), ","), func(l rune) bool {
		return strings.ContainsRune("<>, ", l)
	})
	var out []sdkToken
	after := false // a type, so that a word is the name of an element of a tuple
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.quoted || !t.word() {
			after = slices.Contains([]string{">", "]", "?", ")"}, t.text)
			out = append(out, t)
			continue
		}
		start := i
		alias := i+2 < len(tokens) && tokens[i+1].text == "::"
		if alias {
			i += 2
		}
		names := []string{tokens[i].text}
		for i+2 < len(tokens) && tokens[i+1].text == "." && tokens[i+2].word() {
			i += 2
			names = append(names, tokens[i].text)
		}
		switch {
		case alias && t.text == "global":
			t.text = strings.Join(names, ".")
		case alias:
			t.text = c.fullName(r, t.line, append([]string{t.text}, names...))
		case slices.Contains(csharpAround, t.text):
			after = false
			out = append(out, tokens[start:i+1]...)
			continue
		case after, slices.Contains(csharpBuiltin, t.text), len(names) == 1 && slices.Contains(parameters, t.text):
			t.text = strings.Join(names, ".")
		default:
			t.text = c.fullName(r, t.line, names)
		}
		after = true
		out = append(out, t)
	}
	return out
}

// typeText writes a type of r with full names.
func (c *csharpReader) typeText(r *sdkReader, tokens []sdkToken) string {
	return typeText(c.resolved(r, tokens))
}

// typeofs returns the arguments of an attribute with the full name of each type
// in a typeof.
func (c *csharpReader) typeofs(r *sdkReader) []sdkToken {
	in := r.inside(r.tokens)
	var out []sdkToken
	for !in.done() {
		t := in.tokens[0]
		in.next()
		out = append(out, t)
		if t.text != "typeof" || in.peek() != "(" {
			continue
		}
		end := in.match(0, false)
		out = append(out, in.tokens[0])
		out = append(out, c.resolved(r, in.tokens[1:end])...)
		in.tokens = in.tokens[end:]
	}
	return out
}

// attribute refuses an attribute whose name stands for another one, and one for
// JSON that is not from csharpJSON: the name in the baseline would not say it.
func (c *csharpReader) attribute(a csharpAttribute) {
	const what = "the guard cannot tell which attribute [%s] is"
	for scope := c.scope; scope != nil; scope = scope.outer {
		for _, name := range []string{a.name, a.name + csharpAttributeSuffix} {
			if a.space == "" && scope.aliases[name] != nil {
				sdkFail(a.arguments.file, a.line, what, a.name)
			}
		}
	}
	if !strings.HasPrefix(a.name, "Json") {
		return
	}
	full := csharpInside(a.space, a.name)
	if a.space == "" {
		full = c.fullName(a.arguments, a.line, []string{a.name + csharpAttributeSuffix})
	}
	if space := csharpOuter(full); space != "" && space != csharpJSON {
		sdkFail(a.arguments.file, a.line, what, full)
	}
}

func (c *csharpReader) namespace(r *sdkReader, prefix string) {
	for !r.done() {
		if r.accept("global") { // declared has read it
			new(csharpScope).using(r)
			continue
		}
		if r.peek() == "using" {
			c.scope.using(r)
			continue
		}
		if r.accept("namespace") {
			name := prefix + typeText(r.until(false, ";", "{"))
			outer := c.scope
			c.scope = &csharpScope{outer: outer, namespace: name, aliases: map[string]*sdkReader{}}
			if r.accept(";") {
				prefix = name + "."
			} else {
				c.namespace(r.inside(r.group("a namespace")), name+".")
				c.scope = outer
			}
			continue
		}
		if r.peek() == "[" && len(r.tokens) > 1 && r.tokens[1].text == "assembly" {
			r.group("an attribute")
			continue
		}
		modifiers, attributes := csharpHead(r)
		if !c.typeItem(r, prefix, modifiers, attributes, modifiers[keywordPublic]) {
			r.fail("a declaration")
		}
	}
}

// typeItem reads a type when there is one at the start of r.
func (c *csharpReader) typeItem(r *sdkReader, prefix string, modifiers map[string]bool, attributes []csharpAttribute, public bool) bool {
	kind := r.peek()
	if !slices.Contains([]string{keywordClass, keywordStruct, keywordInterface, keywordEnum, "record", "delegate"}, kind) {
		return false
	}
	if !public {
		// A part of a public type can go without the modifier.
		if modifiers["partial"] && !modifiers["internal"] && !modifiers[keywordPrivate] && !modifiers["file"] {
			r.fail("a part of a type")
		}
		r.skip()
		return true
	}
	r.next()
	if kind == "record" || kind == "delegate" {
		r.fail("a type")
	}
	declared := kind
	simple := r.name("a type")
	name := prefix + simple
	generics := ""
	if r.peek() == "<" {
		generics = "<" + strings.ReplaceAll(typeText(r.group("a type")), " ", "") + ">"
		name += generics
	}
	c.at = strings.TrimSuffix(prefix, ".") + generics
	for _, m := range []string{"sealed", keywordAbstract, keywordStatic} {
		if modifiers[m] {
			kind = m + "-" + kind
		}
	}
	c.add(true, name, kind, "")
	c.json(name, attributes)
	if r.accept(":") {
		for _, base := range r.split(r.until(true, "{", "where"), ",") {
			c.add(true, name, "extends", c.typeText(base, base.tokens))
		}
	}
	if r.peek() == "where" {
		c.add(true, name, "constraint", c.typeText(r, r.until(true, "{")))
	}
	if r.peek() != "{" { // a constructor in the head of the type
		r.fail("a type")
	}
	body := r.group("a type")
	if strings.HasSuffix(kind, keywordEnum) {
		// A value without a number has the one of the value before it plus one,
		// so another order changes numbers that the source does not show.
		next := int64(0)
		for _, value := range r.split(body, ",") {
			_, attributes := csharpHead(value)
			label := value.name("a value")
			c.json(name+"."+label, attributes)
			if value.accept("=") {
				next = value.integer("the number of a value", csharpIntegerSuffix)
			} else if !value.done() {
				value.fail("a value")
			}
			c.add(true, name+"."+label, "value", strconv.FormatInt(next, 10))
			next++
		}
		return true
	}
	// Any part of a class can seal it.
	c.closed[name] = c.closed[name] || declared == keywordStruct || modifiers["sealed"]
	c.implicitConstructor(name, declared, modifiers)
	in := r.inside(body)
	for !in.done() {
		c.member(in, name, simple, strings.HasSuffix(kind, keywordInterface))
	}
	return true
}

// csharpIntegerSuffix is the type at the end of an integer.
var csharpIntegerSuffix = regexp.MustCompile(`(?i)(u|l|ul|lu)$`)

// implicitConstructor notes the constructor without parameters that C# gives a
// type. A struct always has it. A class has it when no part declares an
// instance constructor, so csharpAPI writes it after the last file.
func (c *csharpReader) implicitConstructor(name, kind string, modifiers map[string]bool) {
	switch {
	case kind == keywordStruct:
		c.add(true, name+".new()", kindConstructor, "")
	case kind != keywordClass:
	case modifiers[keywordStatic]:
		c.constructed[name] = true
	case modifiers[keywordAbstract]:
		c.implicit[name] = keywordProtected + "-" + kindConstructor
	case c.implicit[name] == "":
		c.implicit[name] = kindConstructor
	}
}

func (c *csharpReader) member(r *sdkReader, owner, simple string, inInterface bool) {
	modifiers, attributes := csharpHead(r)
	public := modifiers[keywordPublic] || modifiers[keywordProtected] && !modifiers[keywordPrivate] ||
		inInterface && !modifiers[keywordPrivate] && !modifiers["internal"]
	if c.typeItem(r, owner+".", modifiers, attributes, public) {
		return
	}
	prefix := ""
	if modifiers[keywordProtected] {
		prefix = "protected-"
	}
	for _, m := range []string{keywordStatic, keywordAbstract, keywordConst, keywordReadonly} {
		if modifiers[m] {
			prefix += m + "-"
		}
	}
	if r.accept("~") {
		r.skip()
		return
	}
	if r.peek() == "event" || slices.ContainsFunc(r.tokens[:min(2, len(r.tokens))], func(t sdkToken) bool {
		return t.text == "operator" || t.text == "this"
	}) {
		r.fail("a member")
	}
	var head []sdkToken
	if r.peek() == "(" { // a tuple
		n := r.match(0, false)
		head = append(head, r.tokens[:n+1]...)
		r.tokens = r.tokens[n+1:]
	}
	head = append(head, r.until(true, "(", "{", "=", "=>", ";")...)
	generics := ""
	if r.peek() == "(" && len(head) > 1 && head[len(head)-1].text == ">" {
		at := len(head) - 1
		for depth := 0; ; at-- {
			if head[at].text == ">" {
				depth++
			} else if head[at].text == "<" {
				if depth--; depth == 0 {
					break
				}
			}
		}
		generics = strings.ReplaceAll(typeText(head[at:]), " ", "")
		head = head[:at]
	}
	if len(head) == 0 || !head[len(head)-1].word() {
		r.fail("a member")
	}
	name := head[len(head)-1].text
	c.at = owner + generics
	typ := typeText(head[:len(head)-1])
	if public {
		typ = c.typeText(r, head[:len(head)-1])
	}
	symbol := owner + "." + name
	switch {
	case r.peek() == "(":
		kind := "method"
		if typ == "" {
			if name != simple {
				r.fail("a method without a type")
			}
			name, kind = "new", kindConstructor
			if !modifiers[keywordStatic] {
				c.constructed[owner] = true
			}
		}
		symbol = c.method(r, public, owner+"."+name+generics, prefix+kind, typ, inInterface)
		if slices.ContainsFunc(attributes, func(a csharpAttribute) bool { return a.name == "SetsRequiredMembers" }) {
			// Without it, a caller has to set each required member.
			c.add(public, symbol, "sets-required-members", "")
		}
	case typ == "":
		r.fail("a member")
	case r.accept("=>"):
		r.until(false, ";")
		r.expect(";", "a property")
		c.add(public, symbol, prefix+"property", typ)
		c.add(public, symbol, "get", "")
	case r.peek() == "{":
		c.add(public, symbol, requiredIf(modifiers["required"] || inInterface, prefix+"property"), typ)
		in := r.inside(r.group("a property"))
		for !in.done() {
			limits, _ := csharpHead(in)
			accessor := in.next()
			if !slices.Contains([]string{"get", "set", "init"}, accessor) {
				sdkFail(r.file, 0, "unknown accessor %q of %s.%s", accessor, owner, name)
			}
			// `protected` narrows the accessor to derived classes, also next to
			// `internal`; `private protected` leaves it to this assembly.
			protected := limits[keywordProtected] && !limits[keywordPrivate]
			visible := protected || !limits[keywordPrivate] && !limits["internal"]
			if protected {
				accessor = keywordProtected + "-" + accessor
			}
			c.add(public && visible, symbol, accessor, "")
			in.skip()
		}
		if r.accept("=") {
			value := r.inside(r.until(false, ";"))
			r.expect(";", "a property")
			c.initial(public, symbol, value)
		}
	default:
		value := r.inside(r.until(false, ";"))
		r.expect(";", "a field")
		c.add(public, symbol, requiredIf(modifiers["required"], prefix+"field"), typ)
		if public && modifiers[keywordConst] {
			value.expect("=", "a constant")
			c.add(true, symbol, "value", c.constant(value))
		} else if value.accept("=") {
			c.initial(public, symbol, value)
		}
	}
	c.json(symbol, attributes)
	// Every member of an interface that is not static can be implemented again,
	// also one with a body.
	open := modifiers["virtual"] || modifiers[keywordAbstract] || modifiers["override"] ||
		inInterface && !modifiers[keywordStatic]
	if public && open && !modifiers["sealed"] {
		c.open[symbol] = owner
	}
}

// csharpValue matches a word of the language that is a value.
var csharpValue = regexp.MustCompile(`^(default|null|true|false)$`)

// initial records the value that a property or a field has before a caller sets
// it. A name in place of a value has to be a public value of the SDK, because
// the baseline would not show a change of any other.
func (c *csharpReader) initial(public bool, symbol string, r *sdkReader) {
	if !public {
		return
	}
	if r.done() {
		r.fail("a first value")
	}
	name := r.peek() != "string" && !csharpValue.MatchString(r.peek())
	for i, t := range r.tokens {
		first, _ := utf8.DecodeRuneInString(t.text)
		name = name && !t.quoted && (i%2 == 1 && t.text == "." || i%2 == 0 && (first == '_' || unicode.IsLetter(first)))
	}
	if name {
		if len(r.tokens) > 1 {
			r.tokens = c.resolved(r, r.tokens)
		}
		c.named = append(c.named, r)
	}
	c.add(true, symbol, kindDefault, typeText(r.tokens))
}

// constant writes a value that the compiler copies into the code of a caller,
// as it does with the default of a parameter. So a changed one is incompatible.
func (c *csharpReader) constant(r *sdkReader) string {
	const what = "a default"
	if r.done() {
		r.fail(what)
	}
	if whole := *r; len(r.tokens) > 1 && r.accept("default") { // default(T) is default
		if r.peek() != "(" || r.match(0, false) != len(r.tokens)-1 {
			whole.refuse(what)
		}
		return whole.peek()
	}
	names := 0
	for i, t := range r.tokens {
		first, _ := utf8.DecodeRuneInString(t.text)
		switch {
		case t.quoted && strings.HasPrefix(strings.TrimLeft(t.text, "@"), "$"):
			r.refuse(what)
		case t.quoted, first != '_' && !unicode.IsLetter(first):
		case len(r.tokens) == 1 && csharpValue.MatchString(t.text):
		case i%2 != 0:
			r.refuse(what)
		default:
			names++
		}
	}
	if names > 0 {
		for i, t := range r.tokens { // a type and its value, with dots between them
			if len(r.tokens) < 3 || len(r.tokens)%2 == 0 || (i%2 == 1) != (t.text == ".") {
				r.refuse(what)
			}
		}
		r.tokens = c.resolved(r, r.tokens)
		c.named = append(c.named, r)
	}
	return typeText(r.tokens)
}

// method reads a method or a constructor and returns its symbol.
func (c *csharpReader) method(r *sdkReader, public bool, symbol, kind, result string, inInterface bool) string {
	var types, lines []string
	for i, param := range r.split(r.group("parameters"), ",") {
		for param.peek() == "[" {
			for _, attribute := range param.split(param.group("an attribute"), ",") {
				whole := *attribute
				a := readCSharpAttribute(attribute)
				c.attribute(a)
				if a.name == "Optional" || a.name == "DefaultParameterValue" {
					whole.refuse("a default")
				}
			}
		}
		tokens := param.until(true, "=")
		if len(tokens) < 2 {
			param.fail("a parameter")
		}
		typ := typeText(tokens[:len(tokens)-1])
		if public {
			typ = c.typeText(param, tokens[:len(tokens)-1])
		}
		types = append(types, strings.ReplaceAll(typ, " ", "_"))
		lines = append(lines, fmt.Sprintf(".%d %s %s", i+1, requiredIf(param.done(), "parameter"), tokens[len(tokens)-1].text))
		if public && param.accept("=") {
			lines = append(lines, fmt.Sprintf(".%d default %s", i+1, c.constant(param)))
		}
	}
	constraint := ""
	// Without a "where" it is the call of another constructor.
	if tokens := r.until(true, "{", ";", "=>"); public && len(tokens) > 0 && tokens[0].text != ":" {
		constraint = c.typeText(r, tokens)
	}
	body := !r.accept(";")
	if body {
		if r.accept("=>") {
			r.until(false, ";")
			r.expect(";", "a method")
		} else {
			r.group("a method")
		}
	}
	// A dot ends the symbol of the parent, so a type must not hold one.
	symbol += "(" + strings.ReplaceAll(strings.Join(types, ","), ".", ":") + ")"
	c.add(public, symbol, requiredIf(inInterface && !body, kind), strings.TrimSpace(result+" "+constraint))
	for _, l := range lines {
		if public {
			c.out = append(c.out, symbol+l)
		}
	}
	return symbol
}

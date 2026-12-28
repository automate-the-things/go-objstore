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

// Package wire records what a server reads from fixed requests and what it
// answers. The requests are written out in the tests of the servers and never
// go through an SDK, so a field that is renamed in the server and in its
// clients still changes the record.
package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	errRequest = errors.New("the request is not a JSON object")
	errReach   = errors.New("the request does not reach the storage")
	errTwice   = errors.New("the name is used by two requests")
)

// required starts the kind of a field the server refuses to miss. The guards of
// package surface know this prefix.
const required = "required-"

// Request is one fixed request.
type Request struct {
	// Name starts the symbol of every recorded line.
	Name string
	// Document is the request as a JSON object. The transport decides what its
	// members mean.
	Document string
	// Reaches names the storage calls the request is for. Their arguments are
	// recorded; other calls are the business of the server.
	Reaches []string
}

// Reply is the answer to one request.
type Reply struct {
	Document any
	Refused  bool
}

// Transport is how a server is asked.
type Transport struct {
	// Send sends a request document and returns the reply.
	Send func(document map[string]any) (Reply, error)
	// Fields names the members of the document that hold request fields. A
	// field is required when the server refuses the request without it.
	Fields []string
	// Varies names the reply fields whose value is no part of the contract,
	// such as the text of a message.
	Varies []string
}

// Record sends the requests and returns the sorted lines of the baseline.
func Record(storage *Storage, transport Transport, requests []Request) ([]string, error) {
	var lines []string
	names := map[string]bool{}
	for _, request := range requests {
		if names[request.Name] {
			return nil, fmt.Errorf("%s: %w", request.Name, errTwice)
		}
		names[request.Name] = true
		recorded, err := transport.record(storage, request)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", request.Name, err)
		}
		lines = append(lines, recorded...)
	}
	slices.Sort(lines)
	return slices.Compact(lines), nil
}

func (t Transport) record(storage *Storage, request Request) ([]string, error) {
	document, err := parse(request.Document)
	if err != nil {
		return nil, err
	}
	storage.take()
	reply, err := t.Send(document)
	if err != nil {
		return nil, err
	}
	calls := storage.take()

	lines, err := t.requestLines(request, document, reply.Refused)
	if err != nil {
		return nil, err
	}
	answer, err := plain(reply.Document)
	if err != nil {
		return nil, err
	}
	walk(nil, answer, func(path []string, value any) {
		detail := describe(value)
		if slices.Contains(t.Varies, strings.Join(path, ".")) {
			detail = typeOf(value) + " of any value"
		}
		lines = append(lines, symbol(request.Name, "response", path)+" "+detail)
	})
	reached, err := storageLines(request, calls)
	if err != nil {
		return nil, err
	}
	return append(lines, reached...), nil
}

// requestLines describes the request. It leaves out each field in turn to learn
// from the server which ones are required.
func (t Transport) requestLines(request Request, document map[string]any, refused bool) ([]string, error) {
	var lines []string
	var failed error
	walk(nil, document, func(path []string, value any) {
		detail := "fixed " + describe(value)
		if !refused && len(path) > 0 && slices.Contains(t.Fields, path[0]) {
			reply, err := t.sendWithout(request.Document, path)
			if err != nil {
				failed = errors.Join(failed, fmt.Errorf("without %s: %w", strings.Join(path, "."), err))
				return
			}
			detail = describe(value)
			if reply.Refused {
				detail = required + detail
			}
		}
		lines = append(lines, symbol(request.Name, "request", path)+" "+detail)
	})
	return lines, failed
}

func (t Transport) sendWithout(text string, path []string) (Reply, error) {
	document, err := parse(text)
	if err != nil {
		return Reply{}, err
	}
	parent := document
	for _, name := range path[:len(path)-1] {
		child, ok := parent[name].(map[string]any)
		if !ok {
			return Reply{}, fmt.Errorf("%s: %w", name, errRequest)
		}
		parent = child
	}
	delete(parent, path[len(path)-1])
	return t.Send(document)
}

// storageLines describes the calls the request is for.
func storageLines(request Request, calls []call) ([]string, error) {
	var lines []string
	reached := map[string]bool{}
	for _, c := range calls {
		if !slices.Contains(request.Reaches, c.name) {
			continue
		}
		reached[c.name] = true
		arguments, err := plain(c.arguments)
		if err != nil {
			return nil, err
		}
		walk([]string{c.name}, arguments, func(path []string, value any) {
			lines = append(lines, symbol(request.Name, "storage", path)+" "+describe(value))
		})
	}
	for _, name := range request.Reaches {
		if !reached[name] {
			return nil, fmt.Errorf("%s: %w", name, errReach)
		}
	}
	return lines, nil
}

func parse(text string) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	if document == nil {
		return nil, errRequest
	}
	return document, nil
}

// plain turns a value into the maps, lists and scalars of its JSON form.
func plain(value any) (any, error) {
	data, err := json.Marshal(exact(value))
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var document any
	err = decoder.Decode(&document)
	return document, err
}

// exact replaces each string that is no UTF-8 text by its bytes in base64. JSON
// writes the same character for all such bytes, which would hide a change.
func exact(value any) any {
	switch value := value.(type) {
	case string:
		if !utf8.ValidString(value) {
			return map[string]any{"base64": []byte(value)}
		}
	case map[string]any:
		members := maps.Clone(value)
		for name, member := range members {
			members[name] = exact(member)
		}
		return members
	case []any:
		elements := slices.Clone(value)
		for i, element := range elements {
			elements[i] = exact(element)
		}
		return elements
	}
	return value
}

// walk visits a value and everything in it, in a fixed order. The elements of a
// list share the path of the list with "[]" added.
func walk(path []string, value any, visit func(path []string, value any)) {
	visit(path, value)
	switch value := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(value)) {
			walk(append(slices.Clone(path), name), value[name], visit)
		}
	case []any:
		for _, element := range value {
			walk(append(slices.Clone(path), "[]"), element, visit)
		}
	}
}

func symbol(name, side string, path []string) string {
	return strings.Join(append([]string{name, side}, path...), ".")
}

func typeOf(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "list"
	case map[string]any:
		return "object"
	default:
		return "number"
	}
}

func describe(value any) string {
	switch value := value.(type) {
	case string:
		return fmt.Sprintf("string %q", value)
	case bool, json.Number:
		return fmt.Sprintf("%s %v", typeOf(value), value)
	default:
		return typeOf(value)
	}
}

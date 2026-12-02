// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/lusoris/SnatchArr/tools/upstreamspec/contract"
)

const (
	schemaPrefix    = "#/components/schemas/"
	parameterPrefix = "#/components/parameters/"
	// maxNodes bounds one example; the largest one built from the pinned specs has a few thousand.
	maxNodes = 200_000
	// maxHops bounds the chain of $ref, allOf, anyOf and oneOf that leads to one schema.
	maxHops = 32
)

// document is the part of an OpenAPI 3.0 document the tool reads. YAML decodes JSON too.
type document struct {
	Paths      map[string]pathItem `yaml:"paths"`
	Components struct {
		Schemas    map[string]*schema   `yaml:"schemas"`
		Parameters map[string]parameter `yaml:"parameters"`
	} `yaml:"components"`
}

type pathItem struct {
	Get        *operationItem `yaml:"get"`
	Post       *operationItem `yaml:"post"`
	Parameters []parameter    `yaml:"parameters"`
}

type operationItem struct {
	Parameters []parameter         `yaml:"parameters"`
	Responses  map[string]response `yaml:"responses"`
}

type parameter struct {
	Ref  string `yaml:"$ref"`
	Name string `yaml:"name"`
	In   string `yaml:"in"`
}

type response struct {
	Content map[string]struct {
		Schema *schema `yaml:"schema"`
	} `yaml:"content"`
}

// schema is one schema object. assertions holds the keywords of the assertions list the schema
// has. unsupported holds the keywords that change which values are valid and that the example
// builder does not read; a schema with one of them is refused when an example needs it.
type schema struct {
	Ref         string
	Type        string
	Format      string
	Enum        []any
	Properties  map[string]*schema
	Items       *schema
	Required    []string
	AllOf       []*schema
	AnyOf       []*schema
	OneOf       []*schema
	assertions  []string
	unsupported []string
}

// annotations are the keywords that neither narrow which values are valid nor change which
// properties an example has.
var annotations = []string{
	"default", "deprecated", "description", "example", "examples", "externalDocs", "nullable",
	"readOnly", "title", "writeOnly", "xml",
}

// assertions are the keywords that narrow which values are valid and that every example the
// builder emits satisfies: an object has the documented properties only, an array one element.
// The builder ignores them, but refuses an allOf beside one of them: taking the entry alone would
// drop the constraint. Every other assertion, such as maxLength or minimum, counts as unsupported:
// the builder makes no value to fit it.
var assertions = []string{"additionalProperties", "uniqueItems"}

// anyValue are the keywords whose value may be any value, null included.
var anyValue = []string{"const", "default", "example"}

// lists are the keywords whose value is a list with at least one entry. Decoded into a Go slice,
// a null or empty list would read like an absent keyword, so the decoder refuses both.
var lists = []string{"allOf", "anyOf", "enum", "oneOf"}

// UnmarshalYAML decodes the keywords the builder reads and records every other keyword that is no
// annotation.
func (s *schema) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: a schema must be a mapping", node.Line)
	}
	targets := map[string]any{
		"$ref": &s.Ref, "type": &s.Type, "format": &s.Format, "enum": &s.Enum,
		"properties": &s.Properties, "items": &s.Items, "required": &s.Required,
		"allOf": &s.AllOf, "anyOf": &s.AnyOf, "oneOf": &s.OneOf,
	}
	seen := make(map[string]int, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		if err := checkEntry(seen, node.Content[i], value); err != nil {
			return err
		}
		target, read := targets[key]
		switch {
		case read:
			if err := decodeKeyword(key, value, target); err != nil {
				return err
			}
		case strings.HasPrefix(key, "x-") || slices.Contains(annotations, key):
		case slices.Contains(assertions, key):
			s.assertions = append(s.assertions, key)
		default:
			s.unsupported = append(s.unsupported, key)
		}
	}
	return nil
}

// checkEntry refuses a keyword the schema already has, since decoding would keep the last value
// only, and a null value of a keyword other than an x- extension and those of anyValue: null is no
// valid value for them, and a decoded null would read like an absent keyword.
func checkEntry(seen map[string]int, key, value *yaml.Node) error {
	if first, twice := seen[key.Value]; twice {
		return fmt.Errorf("line %d: schema keyword %q is already defined at line %d", key.Line, key.Value, first)
	}
	seen[key.Value] = key.Line
	if value.ShortTag() == "!!null" && !strings.HasPrefix(key.Value, "x-") && !slices.Contains(anyValue, key.Value) {
		return fmt.Errorf("line %d: schema keyword %q is null", value.Line, key.Value)
	}
	return nil
}

// decodeKeyword decodes the value of one keyword the builder reads into target. For a list keyword
// anything but a list with entries is refused, after following a YAML alias to the node it names:
// decoded, it would read like an absent keyword.
func decodeKeyword(key string, value *yaml.Node, target any) error {
	listed := value
	if listed.Kind == yaml.AliasNode && listed.Alias != nil {
		listed = listed.Alias
	}
	if slices.Contains(lists, key) && (listed.Kind != yaml.SequenceNode || len(listed.Content) == 0) {
		return fmt.Errorf("line %d: schema keyword %q needs a list with at least one entry",
			value.Line, key)
	}
	if err := value.Decode(target); err != nil {
		return fmt.Errorf("line %d: schema keyword %q: %w", value.Line, key, err)
	}
	return nil
}

func parseDocument(data []byte) (*document, error) {
	var doc document
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if len(doc.Paths) == 0 {
		return nil, errors.New("the document has no paths")
	}
	return &doc, nil
}

// contractOf builds the contract of p from its spec: for each operation of the manifest the
// documented query parameters and an example of the documented response.
func (d *document) contractOf(p pin) (contract.File, error) {
	file := contract.File{Spec: p.Name, Tag: p.Tag, Branch: p.Branch, Commit: p.Commit, Operations: map[string]contract.Operation{}}
	for _, entry := range p.Operations {
		method, route, _ := strings.Cut(entry, " ")
		item, ok := d.Paths[strings.TrimPrefix(route, p.Prefix)]
		if !ok {
			return contract.File{}, fmt.Errorf("%s: the spec has no such path", entry)
		}
		described := item.Get
		if method == "POST" {
			described = item.Post
		}
		if described == nil {
			return contract.File{}, fmt.Errorf("%s: the spec has no such method on that path", entry)
		}
		built, err := d.describe(item, described)
		if err != nil {
			return contract.File{}, fmt.Errorf("%s: %w", entry, err)
		}
		file.Operations[entry] = built
	}
	return file, nil
}

func (d *document) describe(item pathItem, described *operationItem) (contract.Operation, error) {
	names, err := d.queryNames(slices.Concat(item.Parameters, described.Parameters))
	if err != nil {
		return contract.Operation{}, err
	}
	root, err := described.responseSchema()
	if err != nil {
		return contract.Operation{}, err
	}
	example, err := d.example(root)
	if err != nil {
		return contract.Operation{}, fmt.Errorf("response%w", err)
	}
	encoded, err := json.Marshal(example)
	if err != nil {
		return contract.Operation{}, fmt.Errorf("encode example: %w", err)
	}
	return contract.Operation{Parameters: names, Response: encoded}, nil
}

// queryNames returns the sorted names of the query parameters among parameters.
func (d *document) queryNames(parameters []parameter) ([]string, error) {
	names := []string{}
	for _, p := range parameters {
		if p.Ref != "" {
			name, ok := strings.CutPrefix(p.Ref, parameterPrefix)
			resolved, found := d.Components.Parameters[name]
			if !ok || !found || resolved.Ref != "" {
				return nil, fmt.Errorf("parameter reference %q does not name a parameter of the document", p.Ref)
			}
			p = resolved
		}
		if p.In == "query" {
			names = append(names, p.Name)
		}
	}
	sort.Strings(names)
	return slices.Compact(names), nil
}

// responseSchema returns the JSON schema of the successful response with the lowest status code.
func (o *operationItem) responseSchema() (*schema, error) {
	codes := make([]string, 0, len(o.Responses))
	for code := range o.Responses {
		if strings.HasPrefix(code, "2") {
			codes = append(codes, code)
		}
	}
	if len(codes) == 0 {
		return nil, errors.New("the spec documents no successful response")
	}
	sort.Strings(codes)
	content := o.Responses[codes[0]].Content
	for _, mediaType := range []string{"application/json", "text/json"} {
		if media, ok := content[mediaType]; ok && media.Schema != nil {
			return media.Schema, nil
		}
	}
	return nil, fmt.Errorf("response %s documents no JSON schema", codes[0])
}

// job is one schema still to be turned into a value. put stores the value in its parent, open
// lists the named schemas that are being built above it, at is its path for an error.
type job struct {
	schema *schema
	put    func(any)
	open   []string
	at     string
}

// example returns a value in which every property the schema documents is present: one element
// per array, the first value of an enumeration, the first alternative of anyOf and oneOf, the
// entry of an allOf with one entry. A named schema that contains itself is cut off with null at
// the inner occurrence.
func (d *document) example(root *schema) (any, error) {
	var result any
	queue := []job{{schema: root, put: func(value any) { result = value }}}
	for nodes := 0; len(queue) > 0; nodes++ {
		if nodes == maxNodes {
			return nil, fmt.Errorf(": the example needs more than %d values", maxNodes)
		}
		current := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		next, err := d.expand(current)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", current.at, err)
		}
		queue = append(queue, next...)
	}
	return result, nil
}

// expand stores the value of one job and returns the jobs for the values inside it.
func (d *document) expand(j job) ([]job, error) {
	s, open, err := d.resolve(j.schema, j.open)
	if err != nil {
		return nil, err
	}
	switch {
	case s == nil:
		j.put(nil)
	case len(s.Enum) > 0:
		j.put(s.Enum[0])
	case s.Type == "object" || len(s.Properties) > 0:
		object := make(map[string]any, len(s.Properties))
		j.put(object)
		next := make([]job, 0, len(s.Properties))
		for name, property := range s.Properties {
			next = append(next, job{schema: property, put: func(value any) { object[name] = value }, open: open, at: j.at + "." + name})
		}
		return next, nil
	case s.Type == "array":
		list := make([]any, 1)
		j.put(list)
		return []job{{schema: s.Items, put: func(value any) { list[0] = value }, open: open, at: j.at + "[]"}}, nil
	default:
		value, err := scalar(s)
		if err != nil {
			return nil, err
		}
		j.put(value)
	}
	return nil, nil
}

// resolve follows $ref, allOf, anyOf and oneOf to the schema that describes the value. It returns
// nil for a named schema that is already being built above.
func (d *document) resolve(s *schema, open []string) (*schema, []string, error) {
	for range maxHops {
		switch {
		case s == nil:
			return nil, nil, errors.New("a schema is missing (array without items, or an empty alternative)")
		case s.Ref != "":
			target, name, err := d.target(s)
			if err != nil {
				return nil, nil, err
			}
			if slices.Contains(open, name) {
				return nil, open, nil
			}
			s, open = target, append(slices.Clone(open), name)
		default:
			inner, err := alternative(s)
			if err == nil {
				err = s.buildable()
			}
			switch {
			case err != nil:
				return nil, nil, err
			case inner == s:
				return s, open, nil
			}
			s = inner
		}
	}
	return nil, nil, fmt.Errorf("the chain of $ref, allOf, anyOf and oneOf steps to one schema"+
		" reaches the limit of %d", maxHops)
}

// target returns the named schema the $ref of s points to, and its name. The builder follows the
// $ref alone, so a $ref beside allOf, anyOf or oneOf is refused: one of the two would be dropped.
func (d *document) target(s *schema) (*schema, string, error) {
	if len(s.AllOf) > 0 || len(s.AnyOf) > 0 || len(s.OneOf) > 0 {
		return nil, "", errors.New(`schema keyword "$ref" is supported only without allOf, anyOf` +
			` or oneOf beside it`)
	}
	name, ok := strings.CutPrefix(s.Ref, schemaPrefix)
	target := d.Components.Schemas[name]
	if !ok || target == nil {
		return nil, "", fmt.Errorf("reference %q does not name a schema of the document", s.Ref)
	}
	return target, name, nil
}

// alternative returns the schema s stands for: the entry of an allOf with one entry, the first
// alternative of anyOf or oneOf, or s itself when it has none of them. The builder takes one entry
// alone and does not merge schemas, so it refuses an allOf with more entries, anyOf beside oneOf,
// and a keyword beside the list that changes or narrows the value: taking the entry would drop it.
func alternative(s *schema) (*schema, error) {
	switch {
	case len(s.AllOf) == 1 && s.wrapper():
		return s.AllOf[0], nil
	case len(s.AllOf) > 0:
		return nil, errors.New(`schema keyword "allOf" is supported only with one entry` +
			` and no keyword beside it but annotations`)
	case len(s.AnyOf) > 0 && len(s.OneOf) > 0:
		return nil, errors.New(`schema keywords "anyOf" and "oneOf" are supported only one at a time`)
	case len(s.AnyOf) > 0:
		return first("anyOf", s, s.AnyOf)
	case len(s.OneOf) > 0:
		return first("oneOf", s, s.OneOf)
	default:
		return s, nil
	}
}

// first returns the first entry of the anyOf or oneOf list of s, unless a keyword beside the list
// narrows the value. A keyword the builder does not read and a required name without a property
// of s pass here: buildable, which resolve asks next, refuses them.
func first(keyword string, s *schema, entries []*schema) (*schema, error) {
	if s.narrows() {
		return nil, fmt.Errorf("schema keyword %q is supported only with no keyword beside it but"+
			" annotations", keyword)
	}
	return entries[0], nil
}

// wrapper reports whether s holds no keyword beside allOf that changes or narrows the value. It
// needs no $ref check: resolve follows a $ref before it asks alternative, and target refuses a
// $ref beside allOf.
func (s *schema) wrapper() bool {
	beside := []bool{
		s.narrows(), len(s.Required) > 0, len(s.AnyOf) > 0, len(s.OneOf) > 0, len(s.unsupported) > 0,
	}
	return !slices.Contains(beside, true)
}

// narrows reports whether s has type, format, enum, properties, items or an assertion: the
// keywords that change or narrow the value and that buildable lets through.
func (s *schema) narrows() bool {
	beside := []bool{
		s.Type != "", s.Format != "", len(s.Enum) > 0, len(s.Properties) > 0, s.Items != nil,
		len(s.assertions) > 0,
	}
	return slices.Contains(beside, true)
}

// buildable refuses a schema whose example would not be valid against it: one with a keyword the
// builder does not read, one whose required names a property it does not document, which its
// example lacks, or one with an enum the builder cannot check. resolve asks it of every schema on
// the way to the value, so a keyword beside anyOf or oneOf is not dropped either.
func (s *schema) buildable() error {
	if len(s.unsupported) > 0 {
		return fmt.Errorf("schema keyword %q is not supported", s.unsupported[0])
	}
	for _, name := range s.Required {
		if _, documented := s.Properties[name]; !documented {
			return fmt.Errorf(`schema keyword "required" names %q, which the schema documents`+
				" no property for", name)
		}
	}
	return s.enumerable()
}

// kinds lists, per schema type, the kinds of value the type accepts.
var kinds = map[string][]string{
	"array": {"array"}, "boolean": {"boolean"}, "integer": {"integer"},
	"number": {"integer", "number"}, "object": {"object"}, "string": {"string"},
}

// enumerable refuses an enum whose first value, which expand emits as it stands, the builder does
// not check against the schema: an enum is supported beside type and annotations only, and its
// first value must be of the type. A required beside an enum needs properties, so it is refused
// too.
func (s *schema) enumerable() error {
	if len(s.Enum) == 0 {
		return nil
	}
	beside := []bool{s.Format != "", len(s.Properties) > 0, s.Items != nil, len(s.assertions) > 0}
	if slices.Contains(beside, true) {
		return errors.New(`schema keyword "enum" is supported only with no keyword beside it but` +
			` type and annotations`)
	}
	if got := kind(s.Enum[0]); s.Type != "" && !slices.Contains(kinds[s.Type], got) {
		return fmt.Errorf(`schema keyword "enum" starts with a value of kind %q, which type %q`+
			" does not accept", got, s.Type)
	}
	return nil
}

// kind returns the JSON kind of a value YAML decoded into an interface.
func kind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case int, int64, uint64:
		return "integer"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any, map[any]any:
		return "object"
	default:
		return "unknown"
	}
}

// scalar returns the example of a schema that is neither object nor array. A schema without a
// type accepts any value and yields null.
func scalar(s *schema) (any, error) {
	switch s.Type {
	case "":
		return nil, nil //nolint:nilnil // null is the example of a schema that accepts any value
	case "boolean":
		return true, nil
	case "integer", "number":
		return 1, nil
	case "string":
		formats := map[string]string{
			"date-time": "2020-01-02T03:04:05Z",
			"date":      "2020-01-02",
			"date-span": "00:00:00",
			"uuid":      "00000000-0000-4000-8000-000000000000",
		}
		if value, ok := formats[s.Format]; ok {
			return value, nil
		}
		return "string", nil
	default:
		return nil, fmt.Errorf("schema type %q is not supported", s.Type)
	}
}

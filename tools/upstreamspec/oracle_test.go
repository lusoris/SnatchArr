// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"
)

// maxOracleNodes bounds the schema mappings toJSONSchema visits.
const maxOracleNodes = 1 << 14

// draft202012 is the dialect the oracle states; jsonschema-go validates it and draft-07 only.
const draft202012 = "https://json-schema.org/draft/2020-12/schema"

// responsePath is where schemaDocument puts the response schema of GET /x.
var responsePath = []string{"paths", "/x", "get", "responses", "200", "content", "application/json", "schema"}

// errNoSchema reports a spec without a mapping at responsePath.
var errNoSchema = errors.New("no response schema mapping at " + strings.Join(responsePath, "."))

// exampleSchema reads the response schema of a schemaDocument spec as a resolved JSON Schema
// 2020-12 document whose $defs hold the named schemas of components.schemas. It reads the spec
// with a plain YAML decoder, apart from the builder's parser, so the two never share a mistake.
func exampleSchema(spec string) (*jsonschema.Resolved, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(spec), &doc); err != nil {
		return nil, fmt.Errorf("decode spec: %w", err)
	}
	response, ok := mappingAt(doc, responsePath)
	if !ok {
		return nil, errNoSchema
	}
	defs, ok := mappingAt(doc, []string{"components", "schemas"})
	if !ok {
		defs = map[string]any{}
	}
	roots := []map[string]any{response}
	for _, named := range defs {
		inner, isMapping := named.(map[string]any)
		if !isMapping {
			return nil, fmt.Errorf("convert: a named schema is a %T, not a mapping", named)
		}
		roots = append(roots, inner)
	}
	if err := toJSONSchema(roots); err != nil {
		return nil, fmt.Errorf("convert: %w", err)
	}
	response["$schema"] = draft202012
	response["$defs"] = defs
	data, err := json.Marshal(response)
	if err != nil {
		return nil, fmt.Errorf("encode schema: %w", err)
	}
	var root jsonschema.Schema
	if err = json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode schema: %w", err)
	}
	resolved, err := root.Resolve(&jsonschema.ResolveOptions{})
	if err != nil {
		return nil, fmt.Errorf("resolve schema: %w", err)
	}
	return resolved, nil
}

// mappingAt returns the mapping that keys select in doc, and whether every step is a mapping.
func mappingAt(doc map[string]any, keys []string) (map[string]any, bool) {
	current := doc
	for _, key := range keys {
		next, ok := current[key].(map[string]any)
		if !ok {
			return nil, false
		}
		current = next
	}
	return current, true
}

// toJSONSchema rewrites OpenAPI schema mappings in place into JSON Schema 2020-12: a reference
// "#/components/schemas/Name" becomes "#/$defs/Name", and the mapping that holds it becomes
// anyOf [the reference with its siblings, null]. That null option is the one place the oracle is
// weaker than the schema: the builder cuts a named schema that contains itself with null at the
// inner reference, and that null would otherwise fail every cycle. A reference that does not start
// with schemaPrefix is left as it is, so a "#/$defs/" reference is never wrapped twice. It walks
// an explicit queue, with no recursion, and visits at most maxOracleNodes mappings.
func toJSONSchema(roots []map[string]any) error {
	queue := append([]map[string]any(nil), roots...)
	for visited := 0; len(queue) > 0; visited++ {
		if visited == maxOracleNodes {
			return fmt.Errorf("schema has more than %d mappings", maxOracleNodes)
		}
		m := queue[0]
		queue = queue[1:]
		ref, isString := m["$ref"].(string)
		if isString && strings.HasPrefix(ref, schemaPrefix) {
			inner := make(map[string]any, len(m))
			for key, value := range m {
				inner[key] = value
				delete(m, key)
			}
			inner["$ref"] = "#/$defs/" + strings.TrimPrefix(ref, schemaPrefix)
			m["anyOf"] = []any{inner, map[string]any{"type": "null"}}
			m = inner
		}
		queue = append(queue, schemaChildren(m)...)
	}
	return nil
}

// schemaChildren returns the schema mappings directly below m: the values of properties, items,
// additionalProperties and not when they are mappings, and the mapping entries of allOf, anyOf and
// oneOf. enum, const, default and example values are data, never schemas, and are not visited.
func schemaChildren(m map[string]any) []map[string]any {
	var children []map[string]any
	if properties, ok := m["properties"].(map[string]any); ok {
		for _, value := range properties {
			if child, isMapping := value.(map[string]any); isMapping {
				children = append(children, child)
			}
		}
	}
	for _, key := range []string{"items", "additionalProperties", "not"} {
		if child, ok := m[key].(map[string]any); ok {
			children = append(children, child)
		}
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		entries, _ := m[key].([]any)
		for _, entry := range entries {
			if child, ok := entry.(map[string]any); ok {
				children = append(children, child)
			}
		}
	}
	return children
}

// validateExample decodes example as json.Unmarshal does into an any, numbers as float64: jsonschema-go
// decodes enum and const values of a schema the same way, so a large integer compares equal on both
// sides. Its exact digits are held by the example string that checkExamples compares.
func validateExample(resolved *jsonschema.Resolved, example []byte) error {
	var instance any
	if err := json.Unmarshal(example, &instance); err != nil {
		return fmt.Errorf("decode example: %w", err)
	}
	if err := resolved.Validate(instance); err != nil {
		return fmt.Errorf("validate: %w", err)
	}
	return nil
}

// checkExampleValid fails the test when example does not satisfy the response schema of spec.
func checkExampleValid(t *testing.T, spec string, example []byte) {
	t.Helper()
	resolved, err := exampleSchema(spec)
	if err != nil {
		t.Fatalf("oracle cannot read the schema: %v", err)
	}
	if err := validateExample(resolved, example); err != nil {
		t.Errorf("example %s does not satisfy its schema: %v", example, err)
	}
}

func TestExampleOracle(t *testing.T) {
	t.Parallel()
	required := "{type: object, properties: {a: {type: string}}, required: [a]}"
	tests := []struct {
		name, response, schemas, example string
		valid                            bool
	}{
		{"positive required property present", required, "{}", `{"a":"x"}`, true},
		{"negative required property missing", required, "{}", `{}`, false},
		{"negative duplicate items", "{type: array, uniqueItems: true}", "{}", `[1,1]`, false},
		{
			"negative reference and allOf both apply",
			"{$ref: '#/components/schemas/A', allOf: [{$ref: '#/components/schemas/B'}]}",
			"{A: {type: object, properties: {a: {type: string}}}, " +
				"B: {type: object, properties: {b: {type: string}}, required: [b]}}",
			`{"a":"string"}`, false,
		},
		{
			"boundary null at a reference",
			"{type: object, properties: {self: {$ref: '#/components/schemas/A'}}}",
			"{A: {type: integer}}", `{"self":null}`, true,
		},
		{"boundary null where no reference is", "{type: object, properties: {n: {type: integer}}}", "{}", `{"n":null}`, false},
		{"boundary nullable is ignored", "{type: string, nullable: true}", "{}", `null`, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			resolved, err := exampleSchema(fmt.Sprintf(schemaDocument(test.response, test.schemas), ""))
			if err != nil {
				t.Fatalf("exampleSchema: %v", err)
			}
			err = validateExample(resolved, []byte(test.example))
			if got := err == nil; got != test.valid {
				t.Errorf("valid = %t, want %t (%v)", got, test.valid, err)
			}
		})
	}
	t.Run("negative spec without a response schema", func(t *testing.T) {
		t.Parallel()
		if _, err := exampleSchema("paths: {}"); !errors.Is(err, errNoSchema) {
			t.Errorf("exampleSchema error = %v, want %v", err, errNoSchema)
		}
	})
}

// FuzzExampleValid holds every example the builder emits to the oracle. Seeds S1-S3 are the three
// review cases of PR 1379 (threads r4739351913, r4741441951, r4741441964): S1 a reference beside
// allOf, S2 uniqueItems with an enumeration of a repeated array, S3 required beside anyOf. The
// builder refuses all three today, so the oracle runs on them only once a builder change stops
// refusing them; the other seeds are shapes it builds: a nullable owner, a cycle, a null enum value.
func FuzzExampleValid(f *testing.F) {
	seeds := [][2]string{
		{
			"{$ref: '#/components/schemas/A', allOf: [{$ref: '#/components/schemas/B'}]}",
			"{A: {type: object, properties: {a: {type: string}}}, " +
				"B: {type: object, properties: {b: {type: string}}, required: [b]}}",
		},
		{"{type: array, uniqueItems: true, enum: [[1, 1]]}", "{}"},
		{"{required: [a], anyOf: [{type: object, properties: {b: {type: string}}}]}", "{}"},
		{
			"{type: object, properties: {owner: {allOf: [{$ref: '#/components/schemas/O'}], nullable: true}}}",
			"{O: {type: object, properties: {name: {type: string}}}}",
		},
		{
			"{$ref: '#/components/schemas/A'}",
			"{A: {type: object, properties: {self: {allOf: [{$ref: '#/components/schemas/A'}]}, n: {type: integer}}}}",
		},
		{"{enum: [~, x]}", "{}"},
	}
	for _, seed := range seeds {
		f.Add(fmt.Sprintf(schemaDocument(seed[0], seed[1]), ""))
	}
	f.Fuzz(func(t *testing.T, spec string) {
		doc, err := parseDocument([]byte(spec))
		if err != nil {
			return
		}
		file, err := doc.contractOf(pin{Name: "sample", Operations: []string{"GET /x"}})
		if err != nil {
			return // a refused schema is the builder's correct answer
		}
		checkExampleValid(t, spec, file.Operations["GET /x"].Response)
	})
}

// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// sampleSpec is a small document with every construct the builder reads: references, a schema
// that contains itself, enumerations, alternatives, arrays, formats and path-level parameters.
const sampleSpec = `
openapi: 3.0.1
paths:
  /status:
    get:
      parameters:
        - {name: verbose, in: query}
        - {name: X-Trace, in: header}
      responses:
        '200':
          content:
            application/json:
              schema:
                type: object
                properties:
                  version: {type: string, description: the version, nullable: true}
                  started: {type: string, format: date-time}
                  uptime: {type: string, format: date-span}
                  instance: {type: string, format: uuid}
                  day: {type: string, format: date}
  /items:
    parameters:
      - {$ref: '#/components/parameters/Page'}
    get:
      parameters:
        - {name: sortKey, in: query}
        - {name: page, in: query}
      responses:
        '404': {description: none}
        '201':
          content:
            text/json:
              schema: {$ref: '#/components/schemas/ItemPage'}
        '200':
          content:
            text/json:
              schema: {$ref: '#/components/schemas/ItemPage'}
    post:
      responses:
        '200':
          content:
            text/plain:
              schema: {type: string}
  /items/{id}:
    get:
      parameters:
        - {name: id, in: path}
      responses:
        '200':
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Item'}
  /tagged:
    get:
      responses:
        '200':
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Tagged'}
  /negated:
    get:
      responses:
        '200':
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Negated'}
  /silent:
    get:
      responses:
        '500': {description: broken}
components:
  parameters:
    Page: {name: page, in: query}
  schemas:
    ItemPage:
      type: object
      properties:
        totalRecords: {type: integer, format: int32}
        records:
          type: array
          items: {$ref: '#/components/schemas/Item'}
    Item:
      x-internal: true
      properties:
        id: {type: number}
        monitored: {type: boolean}
        status: {$ref: '#/components/schemas/Status'}
        parent: {$ref: '#/components/schemas/Item'}
        release:
          anyOf:
            - {type: string, format: date-time}
            - {type: integer}
        owner:
          oneOf:
            - {$ref: '#/components/schemas/Owner'}
        anything: {description: any value}
    Status:
      type: string
      enum: [queued, done]
    Owner:
      type: object
      properties:
        name: {type: string}
    Tagged:
      allOf:
        - {$ref: '#/components/schemas/Owner'}
    Negated:
      not: {type: string}
`

func parse(t *testing.T, spec string) *document {
	t.Helper()
	doc, err := parseDocument([]byte(spec))
	if err != nil {
		t.Fatalf("parseDocument: %v", err)
	}
	return doc
}

func samplePin(operations ...string) pin {
	return pin{Name: "sample", Tag: "v1", Commit: someCommit, Prefix: "/api/v1", Operations: operations}
}

func TestContractOf(t *testing.T) {
	t.Parallel()
	file, err := parse(t, sampleSpec).contractOf(samplePin(
		"GET /api/v1/status", "GET /api/v1/items", "GET /api/v1/items/{id}", "GET /api/v1/tagged"))
	if err != nil {
		t.Fatalf("contractOf: %v", err)
	}
	if file.Spec != "sample" || file.Tag != "v1" || file.Commit != someCommit {
		t.Errorf("contract header = %q %q %q", file.Spec, file.Tag, file.Commit)
	}
	item := `{"anything":null,"id":1,"monitored":true,"owner":{"name":"string"},` +
		`"parent":null,"release":"2020-01-02T03:04:05Z","status":"queued"}`
	want := map[string]struct {
		parameters []string
		response   string
	}{
		"GET /api/v1/status": {[]string{"verbose"}, `{"day":"2020-01-02","instance":"00000000-0000-4000-8000-000000000000",` +
			`"started":"2020-01-02T03:04:05Z","uptime":"00:00:00","version":"string"}`},
		// Path-level and operation-level parameters, once each; the response with the lowest 2xx code.
		"GET /api/v1/items":      {[]string{"page", "sortKey"}, `{"records":[` + item + `],"totalRecords":1}`},
		"GET /api/v1/items/{id}": {[]string{}, item},
		// A one-entry allOf stands for its entry.
		"GET /api/v1/tagged": {[]string{}, `{"name":"string"}`},
	}
	if len(file.Operations) != len(want) {
		t.Fatalf("contract has %d operation(s), want %d", len(file.Operations), len(want))
	}
	for key, expected := range want {
		got := file.Operations[key]
		if !slices.Equal(got.Parameters, expected.parameters) {
			t.Errorf("%s: parameters = %q, want %q", key, got.Parameters, expected.parameters)
		}
		if string(got.Response) != expected.response {
			t.Errorf("%s: response = %s, want %s", key, got.Response, expected.response)
		}
	}
	// A contract must encode parameters as a list, never as null: the Rust side reads a sequence.
	encoded, err := json.Marshal(file)
	if err != nil || strings.Contains(string(encoded), `"parameters":null`) {
		t.Errorf("encoded contract has a null parameter list (%v): %s", err, encoded)
	}
}

func TestContractOfRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		operation string
		want      string
	}{
		{"a path the spec lacks", "GET /api/v1/absent", "GET /api/v1/absent: the spec has no such path"},
		{"a path outside the prefix of the spec", "GET /api/v1/api/v1/status", "the spec has no such path"},
		{"a method the path lacks", "POST /api/v1/status", "the spec has no such method on that path"},
		{"an operation without a successful response", "GET /api/v1/silent", "the spec documents no successful response"},
		{"a response that is no JSON", "POST /api/v1/items", "response 200 documents no JSON schema"},
		{
			"a keyword the builder does not read", "GET /api/v1/negated",
			`GET /api/v1/negated: response: schema keyword "not" is not supported`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, err := parse(t, sampleSpec).contractOf(samplePin(test.operation))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("contractOf = %v, want an error with %q", err, test.want)
			}
		})
	}
}

// document wraps one response schema and the named schemas it refers to.
func schemaDocument(response, schemas string) string {
	return fmt.Sprintf(`
paths:
  /x:
    get:
      parameters: [%s]
      responses:
        '200':
          content:
            application/json:
              schema: %s
components:
  parameters:
    Loop: {$ref: '#/components/parameters/Loop'}
  schemas: %s
`, "%s", response, schemas)
}

// refusal is a document the builder must refuse, and a part of the error it must return.
type refusal struct {
	name, parameters, response, schemas, want string
}

// checkRefusals builds the contract of GET /x for each document and wants its error.
func checkRefusals(t *testing.T, tests []refusal) {
	t.Helper()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			spec := fmt.Sprintf(schemaDocument(test.response, test.schemas), test.parameters)
			_, err := parse(t, spec).contractOf(pin{Name: "sample", Operations: []string{"GET /x"}})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("contractOf = %v, want an error with %q", err, test.want)
			}
		})
	}
}

// example is one response schema, the named schemas beside it and the example the builder
// should make of it.
type example struct {
	name, response, schemas, want string
}

// checkExamples builds the example of each response schema and compares it with the one wanted.
func checkExamples(t *testing.T, tests []example) {
	t.Helper()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			spec := fmt.Sprintf(schemaDocument(test.response, test.schemas), "")
			file, err := parse(t, spec).contractOf(pin{Name: "sample", Operations: []string{"GET /x"}})
			if err != nil {
				t.Fatalf("contractOf: %v", err)
			}
			if got := string(file.Operations["GET /x"].Response); got != test.want {
				t.Errorf("response = %s, want %s", got, test.want)
			}
			checkExampleValid(t, spec, file.Operations["GET /x"].Response)
		})
	}
}

func TestExampleRefusesAllOf(t *testing.T) {
	t.Parallel()
	wrappers := strings.Repeat("{allOf: [", maxHops) + "{type: string}" + strings.Repeat("]}", maxHops)
	oneEntry := `response: schema keyword "allOf" is supported only with one entry`
	refBeside := `response: schema keyword "$ref" is supported only without allOf, anyOf or oneOf beside it`
	checkRefusals(t, []refusal{
		{
			"allOf with two entries", "",
			"{allOf: [{$ref: '#/components/schemas/A'}, {$ref: '#/components/schemas/B'}]}",
			"{A: {type: string}, B: {type: integer}}", oneEntry,
		},
		{
			"allOf beside properties", "",
			"{allOf: [{$ref: '#/components/schemas/A'}], properties: {b: {type: string}}}",
			"{A: {type: object, properties: {a: {type: string}}}}", oneEntry,
		},
		{
			"allOf beside an unread keyword", "",
			"{type: object, properties: {a: {allOf: [{type: string}], not: {type: integer}}}}",
			"{}", `response.a: schema keyword "allOf" is supported only with one entry`,
		},
		{"a missing allOf entry", "", "{allOf: [~]}", "{}", "a schema is missing"},
		{
			"allOf beside an assertion", "",
			"{type: object, properties: {a: {allOf: [{type: string}], uniqueItems: true}}}",
			"{}", `response.a: schema keyword "allOf" is supported only with one entry`,
		},
		{
			"allOf beside required", "",
			"{allOf: [{$ref: '#/components/schemas/O'}], required: [name]}",
			"{O: {type: object, properties: {name: {type: string}}}}", oneEntry,
		},
		{
			"$ref beside allOf", "",
			"{$ref: '#/components/schemas/A', allOf: [{$ref: '#/components/schemas/B'}]}",
			"{A: {type: string}, B: {type: integer}}", refBeside,
		},
		{
			"$ref beside anyOf", "", "{$ref: '#/components/schemas/A', anyOf: [{type: integer}]}",
			"{A: {type: string}}", refBeside,
		},
		{
			"$ref beside oneOf below a property", "",
			"{type: object, properties: {a: {$ref: '#/components/schemas/A', oneOf: [{type: integer}]}}}",
			"{A: {type: string}}", `response.a: schema keyword "$ref" is supported only without`,
		},
		{"a chain of exactly maxHops allOf wrappers", "", wrappers, "{}", fmt.Sprintf("reaches the limit of %d", maxHops)},
	})
}

func TestExampleRefusesReferences(t *testing.T) {
	t.Parallel()
	chain := make([]string, 0, maxHops+1)
	for i := range maxHops + 1 {
		chain = append(chain, fmt.Sprintf("C%d: {$ref: '#/components/schemas/C%d'}", i, i+1))
	}
	hopLimit := fmt.Sprintf("the chain of $ref, allOf, anyOf and oneOf steps to one schema reaches the limit of %d", maxHops)
	checkRefusals(t, []refusal{
		{"a reference to a schema the document lacks", "", "{$ref: '#/components/schemas/Absent'}", "{}", `response: reference "#/components/schemas/Absent" does not name a schema`},
		{"a reference into another document", "", "{$ref: 'other.yaml#/Item'}", "{}", "does not name a schema"},
		{"an array without items", "", "{type: object, properties: {list: {type: array}}}", "{}", "response.list[]: a schema is missing"},
		{"an unknown type", "", "{type: object, properties: {a: {type: array, items: {type: file}}}}", "{}", `response.a[]: schema type "file" is not supported`},
		{"an unread keyword below a property", "", "{type: object, properties: {a: {not: {type: string}}}}", "{}", `response.a: schema keyword "not" is not supported`},
		{"a chain of references longer than the bound", "", "{$ref: '#/components/schemas/C0'}", "{" + strings.Join(chain, ", ") + "}", hopLimit},
		{"a parameter reference the document lacks", "{$ref: '#/components/parameters/Absent'}", "{type: string}", "{}", "does not name a parameter"},
		{"a parameter reference to a reference", "{$ref: '#/components/parameters/Loop'}", "{type: string}", "{}", "does not name a parameter"},
	})
}

// TestExampleRefusesConstraints covers the assertions an example would break: the builder makes
// no value to fit them, so a schema with one of them is refused wherever an example needs it.
func TestExampleRefusesConstraints(t *testing.T) {
	t.Parallel()
	checkRefusals(t, []refusal{
		{"minLength on a plain schema", "", "{type: string, minLength: 10}", "{}", `response: schema keyword "minLength" is not supported`},
		{"maximum below a property", "", "{type: object, properties: {n: {type: integer, maximum: 0}}}", "{}", `response.n: schema keyword "maximum" is not supported`},
		{"maxItems on an array", "", "{type: array, items: {type: string}, maxItems: 0}", "{}", `response: schema keyword "maxItems" is not supported`},
		{"pattern in a named schema", "", "{$ref: '#/components/schemas/A'}", "{A: {type: string, pattern: '^a$'}}", `response: schema keyword "pattern" is not supported`},
		{"maxLength inside the allOf entry", "", "{allOf: [{type: string, maxLength: 3}]}", "{}", `response: schema keyword "maxLength" is not supported`},
		{"maxLength beside anyOf", "", "{anyOf: [{type: string}], maxLength: 3}", "{}", `response: schema keyword "maxLength" is not supported`},
		{"an unread keyword beside oneOf", "", "{oneOf: [{type: string}], not: {type: string}}", "{}", `response: schema keyword "not" is not supported`},
		{
			"required names an undocumented property", "",
			"{type: object, properties: {a: {type: string}}, required: [a, b]}",
			"{}", `response: schema keyword "required" names "b", which the schema documents no property for`,
		},
		{
			"required beside anyOf", "", "{anyOf: [{type: object, properties: {a: {type: string}}}], required: [a]}",
			"{}", `schema keyword "required" names "a"`,
		},
	})
}

// TestExampleRefusesAlternatives covers a keyword beside anyOf or oneOf that changes or narrows
// the value: the builder takes the first entry alone, so its example would drop the keyword.
func TestExampleRefusesAlternatives(t *testing.T) {
	t.Parallel()
	anyOf := `response: schema keyword "anyOf" is supported only with no keyword beside it but annotations`
	oneOf := `response: schema keyword "oneOf" is supported only with no keyword beside it but annotations`
	checkRefusals(t, []refusal{
		{
			"a required property beside anyOf", "",
			"{allOf: [{type: object, properties: {a: {type: string}}, required: [a], " +
				"anyOf: [{type: object, properties: {b: {type: integer}}}]}]}", "{}", anyOf,
		},
		{"properties beside anyOf", "", "{properties: {b: {type: string}}, anyOf: [{type: object, properties: {b: {type: integer}}}]}", "{}", anyOf},
		{"type beside oneOf", "", "{type: object, oneOf: [{type: string}]}", "{}", oneOf},
		{"format beside anyOf", "", "{format: uuid, anyOf: [{type: string}]}", "{}", anyOf},
		{"enum beside anyOf", "", "{enum: [a], anyOf: [{type: integer}]}", "{}", anyOf},
		{
			"items beside anyOf below a property", "",
			"{type: object, properties: {l: {items: {type: string}, anyOf: [{type: array, items: {type: integer}}]}}}",
			"{}", `response.l: schema keyword "anyOf" is supported only with no keyword beside it`,
		},
		{"an assertion beside oneOf", "", "{additionalProperties: false, oneOf: [{type: object, properties: {b: {type: integer}}}]}", "{}", oneOf},
		{"anyOf beside oneOf", "", "{anyOf: [{type: string}], oneOf: [{type: integer}]}", "{}", `schema keywords "anyOf" and "oneOf" are supported only one at a time`},
	})
}

// TestExampleRefusesEnums covers an enum whose first value, the example, the builder does not
// check against the keywords beside it.
func TestExampleRefusesEnums(t *testing.T) {
	t.Parallel()
	beside := `response: schema keyword "enum" is supported only with no keyword beside it but type and annotations`
	checkRefusals(t, []refusal{
		{"a repeated first value beside uniqueItems", "", "{type: array, items: {type: integer}, enum: [[1, 1], [1]], uniqueItems: true}", "{}", beside},
		{"an enum beside uniqueItems alone", "", "{type: array, enum: [[1, 1]], uniqueItems: true}", "{}", beside},
		{"an enum beside additionalProperties", "", "{type: object, enum: [{a: 1}], additionalProperties: false}", "{}", beside},
		{"an enum beside format", "", "{type: string, format: uuid, enum: [abc]}", "{}", beside},
		{"an enum beside properties", "", "{type: object, properties: {a: {type: string}}, required: [a], enum: [{}]}", "{}", beside},
		{"an enum below a property", "", "{type: object, properties: {e: {enum: [x], items: {type: string}}}}", "{}", `response.e: schema keyword "enum" is supported only`},
		{"a string first value of an integer", "", "{type: integer, enum: [x, 1]}", "{}", `schema keyword "enum" starts with a value of kind "string", which type "integer" does not accept`},
		{"a fraction first value of an integer", "", "{type: integer, enum: [1.5]}", "{}", `a value of kind "number", which type "integer"`},
		{"an object first value of an array", "", "{type: array, enum: [{a: 1}]}", "{}", `a value of kind "object", which type "array"`},
		{"an array first value of an object", "", "{type: object, enum: [[1]]}", "{}", `a value of kind "array", which type "object"`},
		{"a number first value of a boolean", "", "{type: boolean, enum: [0]}", "{}", `a value of kind "integer", which type "boolean"`},
		{"a boolean first value of a string", "", "{type: string, enum: [true]}", "{}", `a value of kind "boolean", which type "string"`},
		{"a null first value of a string", "", "{type: string, enum: [~, a]}", "{}", `a value of kind "null", which type "string"`},
	})
}

// TestExampleAlternativesAndEnums covers the anyOf, oneOf and enum schemas the builder keeps
// supporting.
func TestExampleAlternativesAndEnums(t *testing.T) {
	t.Parallel()
	checkExamples(t, []example{
		{"the first of several alternatives", "{oneOf: [{type: string}, {type: integer}]}", "{}", `"string"`},
		// Boundary: annotations beside anyOf change no value.
		{"annotations beside anyOf", "{anyOf: [{type: integer}], nullable: true, description: a count}", "{}", `1`},
		{"a string enum", "{type: string, enum: [queued, done]}", "{}", `"queued"`},
		// Boundary: an integer is a number.
		{"an integer first value of a number", "{type: number, enum: [2, 2.5]}", "{}", `2`},
		{"a fraction first value of a number", "{type: number, enum: [2.5]}", "{}", `2.5`},
		{"a boolean enum", "{type: boolean, enum: [false]}", "{}", `false`},
		{"an integer enum", "{type: integer, enum: [7]}", "{}", `7`},
		// Boundary: without uniqueItems, a repeated element is valid.
		{"an array enum", "{type: array, enum: [[1, 1]]}", "{}", `[1,1]`},
		{"an object enum", "{type: object, enum: [{a: 1}]}", "{}", `{"a":1}`},
		{"an enum without type", "{enum: [{a: 1}, x]}", "{}", `{"a":1}`},
		{"a null first value without type", "{enum: [~, x]}", "{}", `null`},
	})
}

// TestExampleIntegerBeyondFloat64 checks that the builder keeps exact uint64 enum digits while the
// float64-backed oracle refuses them as outside its domain.
func TestExampleIntegerBeyondFloat64(t *testing.T) {
	t.Parallel()
	spec := fmt.Sprintf(schemaDocument("{type: integer, enum: [18446744073709551615]}", "{}"), "")
	file, err := parse(t, spec).contractOf(pin{Name: "sample", Operations: []string{"GET /x"}})
	if err != nil {
		t.Fatalf("contractOf: %v", err)
	}
	if got, want := string(file.Operations["GET /x"].Response), "18446744073709551615"; got != want {
		t.Errorf("response = %s, want %s", got, want)
	}
	if _, err = exampleSchema(spec); !errors.Is(err, errOutsideOracle) {
		t.Errorf("exampleSchema error = %v, want %v", err, errOutsideOracle)
	}
}

// TestExampleAllOf covers the one-entry allOf wrappers the Chaptarr v0.9.1000 spec uses.
func TestExampleAllOf(t *testing.T) {
	t.Parallel()
	tests := []example{
		{
			"a reference with annotations beside it",
			"{type: object, properties: {owner: {allOf: [{$ref: '#/components/schemas/O'}], " +
				"nullable: true, description: the owner, readOnly: true}}}",
			"{O: {type: object, properties: {name: {type: string}}}}", `{"owner":{"name":"string"}}`,
		},
		{
			"an inline schema", "{allOf: [{type: string, format: uuid}]}", "{}",
			`"00000000-0000-4000-8000-000000000000"`,
		},
		{"a wrapper inside an array", "{type: array, items: {allOf: [{type: boolean}]}}", "{}", `[true]`},
		{
			"a wrapper that closes a cycle", "{$ref: '#/components/schemas/A'}",
			"{A: {type: object, properties: {self: {allOf: [{$ref: '#/components/schemas/A'}]}, " +
				"n: {type: integer}}}}", `{"n":1,"self":null}`,
		},
		// Boundary: an assertion every example satisfies stays ignored inside the entry, as on any
		// schema; only one beside allOf is refused.
		{"an assertion inside the entry", "{allOf: [{type: array, items: {type: integer}, uniqueItems: true}]}", "{}", `[1]`},
		// Boundary: a $ref beside an annotation (the Seerr spec has one) follows the $ref.
		{
			"a reference beside an annotation",
			"{type: object, properties: {a: {$ref: '#/components/schemas/A', nullable: true}}}",
			"{A: {type: integer}}", `{"a":1}`,
		},
		// Boundary: every list keyword with exactly one entry.
		{
			"one-entry lists", "{allOf: [{oneOf: [{anyOf: [{type: string, enum: [only]}]}]}]}", "{}",
			`"only"`,
		},
		// Boundary: a chain of maxHops-1 wrappers still resolves.
		{
			"a chain of maxHops-1 allOf wrappers",
			strings.Repeat("{allOf: [", maxHops-1) + "{type: string}" + strings.Repeat("]}", maxHops-1),
			"{}", `"string"`,
		},
	}
	checkExamples(t, tests)
}

// TestExampleKeywords covers the keywords every example satisfies, the null values the parser
// takes and lists named by a YAML alias.
func TestExampleKeywords(t *testing.T) {
	t.Parallel()
	tests := []example{
		{
			"required names documented properties", "{type: object, properties: {a: {type: string}, b: {type: boolean}}, " +
				"required: [a, b], additionalProperties: false}", "{}", `{"a":"string","b":true}`,
		},
		{"uniqueItems on a one-element array", "{type: array, items: {type: integer}, uniqueItems: true}", "{}", `[1]`},
		// Boundary: null is a value of default, example, const and an extension, not an absent keyword;
		// const narrows the value, so only a schema no example needs may have it.
		{
			"null values that are values", "{type: string, nullable: true, default: null, example: ~, x-note: null}",
			"{Unused: {const: null}}", `"string"`,
		},
		// The alias of a list with entries counts as that list for every list keyword.
		{
			"lists named by an alias", "{type: object, x-alts: &alts [{type: string}], properties: " +
				"{a: {anyOf: *alts}, b: {oneOf: *alts}, c: {allOf: *alts}}}", "{}", `{"a":"string","b":"string","c":"string"}`,
		},
		{"an enum named by an alias", "{type: object, x-values: &values [first, second], properties: {e: {enum: *values}}}", "{}", `{"e":"first"}`},
	}
	checkExamples(t, tests)
}

func TestExampleBounds(t *testing.T) {
	t.Parallel()
	// Boundary: a chain of exactly maxHops-1 references still resolves.
	chain := make([]string, 0, maxHops-1)
	chain = append(chain, fmt.Sprintf("C%d: {type: boolean}", maxHops-2))
	for i := range maxHops - 2 {
		chain = append(chain, fmt.Sprintf("C%d: {$ref: '#/components/schemas/C%d'}", i, i+1))
	}
	spec := fmt.Sprintf(schemaDocument("{$ref: '#/components/schemas/C0'}", "{"+strings.Join(chain, ", ")+"}"), "")
	file, err := parse(t, spec).contractOf(pin{Name: "sample", Operations: []string{"GET /x"}})
	if err != nil {
		t.Fatalf("contractOf: %v", err)
	}
	if got := string(file.Operations["GET /x"].Response); got != "true" {
		t.Errorf("response = %s, want true", got)
	}
	// An unread keyword on a schema no example reaches does not stop the others.
	if _, err = parse(t, sampleSpec).contractOf(samplePin("GET /api/v1/status")); err != nil {
		t.Errorf("a spec with an unread keyword elsewhere was refused: %v", err)
	}
	// Two schemas that contain each other end with null where the cycle closes.
	cyclic := "{A: {type: object, properties: {b: {$ref: '#/components/schemas/B'}}}, B: {type: object, properties: {a: {$ref: '#/components/schemas/A'}, n: {type: integer}}}}"
	spec = fmt.Sprintf(schemaDocument("{type: array, items: {$ref: '#/components/schemas/A'}}", cyclic), "")
	file, err = parse(t, spec).contractOf(pin{Name: "sample", Operations: []string{"GET /x"}})
	if err != nil {
		t.Fatalf("contractOf: %v", err)
	}
	if got, want := string(file.Operations["GET /x"].Response), `[{"b":{"a":null,"n":1}}]`; got != want {
		t.Errorf("response = %s, want %s", got, want)
	}
}

func TestParseDocumentRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, spec, want string
	}{
		{"a document without paths", "openapi: 3.0.1\n", "the document has no paths"},
		{"text that is no YAML", "paths: [\n", "decode"},
		{"a schema that is no mapping", fmt.Sprintf(schemaDocument("[1, 2]", "{}"), ""), "a schema must be a mapping"},
		{"a keyword of the wrong kind", fmt.Sprintf(schemaDocument("{type: [string]}", "{}"), ""), `schema keyword "type"`},
		{"a null allOf", fmt.Sprintf(schemaDocument("{allOf: ~}", "{}"), ""), `schema keyword "allOf" is null`},
		{"a null $ref", fmt.Sprintf(schemaDocument("{$ref: null}", "{}"), ""), `schema keyword "$ref" is null`},
		{"null items", fmt.Sprintf(schemaDocument("{type: array, items: ~}", "{}"), ""), `schema keyword "items" is null`},
		{"an empty allOf", fmt.Sprintf(schemaDocument("{allOf: []}", "{}"), ""), `schema keyword "allOf" needs a list with at least one entry`},
		{"an empty anyOf", fmt.Sprintf(schemaDocument("{anyOf: []}", "{}"), ""), `schema keyword "anyOf" needs a list`},
		{"an empty oneOf", fmt.Sprintf(schemaDocument("{oneOf: []}", "{}"), ""), `schema keyword "oneOf" needs a list`},
		{"an empty enum", fmt.Sprintf(schemaDocument("{type: string, enum: []}", "{}"), ""), `schema keyword "enum" needs a list`},
		{"an allOf that is a mapping", fmt.Sprintf(schemaDocument("{allOf: {type: string}}", "{}"), ""), `schema keyword "allOf" needs a list`},
		{"an enum that is a scalar", fmt.Sprintf(schemaDocument("{type: string, enum: only}", "{}"), ""), `schema keyword "enum" needs a list`},
		{"an empty enum in a named schema", fmt.Sprintf(schemaDocument("{type: string}", "{A: {enum: []}}"), ""), `schema keyword "enum" needs a list`},
		{"a keyword twice in one schema", fmt.Sprintf(schemaDocument("{allOf: [{type: string}, {type: integer}], allOf: [{type: boolean}]}", "{}"), ""), `schema keyword "allOf" is already defined at line`},
		{"a keyword twice in a named schema", fmt.Sprintf(schemaDocument("{type: string}", "{A: {type: string, type: integer}}"), ""), `schema keyword "type" is already defined at line`},
		{"a null annotation", fmt.Sprintf(schemaDocument("{type: string, description: null}", "{}"), ""), `schema keyword "description" is null`},
		{"a null assertion", fmt.Sprintf(schemaDocument("{type: array, items: {type: string}, uniqueItems: ~}", "{}"), ""), `schema keyword "uniqueItems" is null`},
		{"a null required", fmt.Sprintf(schemaDocument("{type: object, required: ~}", "{}"), ""), `schema keyword "required" is null`},
		{"a null unread keyword in a named schema", fmt.Sprintf(schemaDocument("{type: string}", "{A: {not: null}}"), ""), `schema keyword "not" is null`},
		{"an alias of an empty list", fmt.Sprintf(schemaDocument("{type: object, x-empty: &empty [], properties: {a: {anyOf: *empty}}}", "{}"), ""), `schema keyword "anyOf" needs a list with at least one entry`},
		{"an alias of a mapping", fmt.Sprintf(schemaDocument("{type: object, x-one: &one {type: string}, properties: {a: {oneOf: *one}}}", "{}"), ""), `schema keyword "oneOf" needs a list`},
		{"an alias of null", fmt.Sprintf(schemaDocument("{type: object, x-none: &none ~, properties: {a: {allOf: *none}}}", "{}"), ""), `schema keyword "allOf" is null`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseDocument([]byte(test.spec)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("parseDocument = %v, want an error with %q", err, test.want)
			}
		})
	}
}

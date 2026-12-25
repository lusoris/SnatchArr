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
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// maxOracleNodes bounds both YAML nodes decoded and schema mappings converted by the oracle.
const maxOracleNodes = 1 << 14

// maxOracleVisits bounds schema visits one validation may make, apart from maxOracleNodes.
const maxOracleVisits = maxOracleNodes << 4

// draft202012 is the dialect the oracle states; jsonschema-go validates it and draft-07 only.
const draft202012 = "https://json-schema.org/draft/2020-12/schema"

// errNoSchema reports a spec whose GET /x operation documents no 2xx JSON response schema.
var errNoSchema = errors.New("no 2xx JSON response schema mapping on GET /x")

// errOutsideOracle reports a YAML feature or document size outside the domain of the oracle.
var errOutsideOracle = errors.New("spec uses YAML features or exceeds the bound of the oracle")

// errOracleCycle is the errOutsideOracle case of a schema that applies to one instance in a cycle.
var errOracleCycle = fmt.Errorf("in-place schema cycle: %w", errOutsideOracle)

// exampleSchema reads the response schema of GET /x as a resolved JSON Schema 2020-12 document.
// It decodes the YAML tree itself and builds path-sensitive $defs variants so the builder and the
// oracle never share a parser or accept null where openapi.go resolve does not cut a cycle;
// keywords pass through keywordRules, dropping annotations, converting OpenAPI 3.0 boolean bounds,
// and rejecting anything else as outside the oracle's domain.
func exampleSchema(spec string) (*jsonschema.Resolved, error) {
	doc, err := decodeSpec(spec)
	if err != nil {
		return nil, err
	}
	response, err := selectResponse(doc)
	if err != nil {
		return nil, err
	}
	components := componentSchemas(doc)
	converted, err := compileSchema(response, components)
	if err != nil {
		return nil, fmt.Errorf("convert: %w", err)
	}
	data, err := json.Marshal(converted)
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

// selectResponse picks the schema of the lowest 2xx status code on GET /x, preferring
// application/json over text/json when its schema is a mapping.
func selectResponse(doc map[string]any) (map[string]any, error) {
	responses, ok := mappingAt(doc, []string{"paths", "/x", "get", "responses"})
	if !ok {
		return nil, errNoSchema
	}
	codes := make([]string, 0, len(responses))
	for code := range responses {
		if strings.HasPrefix(code, "2") {
			codes = append(codes, code)
		}
	}
	if len(codes) == 0 {
		return nil, errNoSchema
	}
	sort.Strings(codes)
	content, ok := mappingAt(responses, []string{codes[0], "content"})
	if !ok {
		return nil, errNoSchema
	}
	for _, mediaType := range []string{"application/json", "text/json"} {
		if s, found := mappingAt(content, []string{mediaType, "schema"}); found {
			return s, nil
		}
	}
	return nil, errNoSchema
}

// componentSchemas extracts the mapping entries of components.schemas from doc.
func componentSchemas(doc map[string]any) map[string]map[string]any {
	raw, ok := mappingAt(doc, []string{"components", "schemas"})
	if !ok {
		return map[string]map[string]any{}
	}
	out := make(map[string]map[string]any, len(raw))
	for name, val := range raw {
		if m, isMapping := val.(map[string]any); isMapping {
			out[name] = m
		}
	}
	return out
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

// oracleCase is one schemaDocument validation check for TestExampleOracle.
type oracleCase struct {
	name, response, schemas, example string
	valid                            bool
}

// runOracleCases checks each oracleCase against exampleSchema and validateExample.
func runOracleCases(t *testing.T, tests []oracleCase) {
	t.Helper()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			resolved, err := exampleSchema(fmt.Sprintf(schemaDocument(test.response, test.schemas), ""))
			if err != nil {
				t.Fatalf("exampleSchema: %v", err)
			}
			err = validateExample(resolved, []byte(test.example))
			if (err == nil) != test.valid || errors.Is(err, errOutsideOracle) {
				t.Errorf("validateExample = %v, want valid=%t with a validation verdict", err, test.valid)
			}
		})
	}
}

// runRefusedOracleCases checks for an oracle refusal during schema compilation or validation.
func runRefusedOracleCases(t *testing.T, tests []oracleCase) {
	t.Helper()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			resolved, err := exampleSchema(fmt.Sprintf(schemaDocument(test.response, test.schemas), ""))
			if err == nil {
				err = validateExample(resolved, []byte(test.example))
			}
			if !errors.Is(err, errOutsideOracle) {
				t.Errorf("oracle error = %v, want %v", err, errOutsideOracle)
			}
		})
	}
}

// TestExampleOracleRefusals checks that either stage can decline to give a validation verdict.
func TestExampleOracleRefusals(t *testing.T) {
	t.Parallel()
	runRefusedOracleCases(t, []oracleCase{
		{"negative missing component refuses compilation", refASchema, "{}", `{}`, false},
		{"negative inexact example refuses validation", "{type: integer}", "{}", `9007199254740993`, false},
	})
}

// TestExampleOracleRefSiblings checks builder examples against ignored reference siblings.
func TestExampleOracleRefSiblings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, response, schemas string }{
		{"root contradictory type", "{$ref: '#/components/schemas/A', type: string}", "{A: {type: integer}}"},
		{"root contradictory enum", "{$ref: '#/components/schemas/A', enum: [9]}", "{A: {type: integer}}"},
		{"root contradictory minimum", "{$ref: '#/components/schemas/A', minimum: 9}", "{A: {type: integer}}"},
		{"root ignored items", "{$ref: '#/components/schemas/A', items: {type: string}}", "{A: {type: integer}}"},
		{"nested contradictory type", "{type: object, properties: {n: {$ref: '#/components/schemas/A', type: string}}}", "{A: {type: integer}}"},
		{"recursive contradictory type", "{$ref: '#/components/schemas/A'}", "{A: {type: object, properties: {self: {$ref: '#/components/schemas/A', type: string}}}}"},
		{"nested ignored properties", "{$ref: '#/components/schemas/A'}", "{A: {type: object, properties: {child: {$ref: '#/components/schemas/B', properties: {p: {type: string}}}}}, B: {type: object, properties: {p: {}}}}"},
		{"nested ignored additionalProperties", "{$ref: '#/components/schemas/A'}", "{A: {type: object, properties: {child: {$ref: '#/components/schemas/B', additionalProperties: {type: string}}}}, B: {type: object, properties: {p: {}}}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := fmt.Sprintf(schemaDocument(tc.response, tc.schemas), "")
			checkExampleValid(t, spec, buildGETXExample(t, spec))
		})
	}
}

// TestExampleOracle checks core constraints, non-cyclic and cyclic oneOf, and path-dependent cuts.
func TestExampleOracle(t *testing.T) {
	t.Parallel()
	required := "{type: object, properties: {a: {type: string}}, required: [a]}"
	oneOfNonCyclic := "{oneOf: [{enum: [~]}, {$ref: '#/components/schemas/A'}]}"
	recOneOf := "{A: {type: object, properties: {next: {oneOf: [{$ref: '#/components/schemas/A'}, {type: string}]}}}}"
	mutual := "{A: {type: object, properties: {b: {$ref: '#/components/schemas/B'}}}, " +
		"B: {type: object, properties: {a: {$ref: '#/components/schemas/A'}}}}"
	runOracleCases(t, []oracleCase{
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
		// T3: plain reference is not nullable.
		{
			"negative null at a noncyclic reference",
			"{type: object, properties: {self: {$ref: '#/components/schemas/A'}}}",
			"{A: {type: integer}}", `{"self":null}`, false,
		},
		{"boundary null where no reference is", "{type: object, properties: {n: {type: integer}}}", "{}", `{"n":null}`, false},
		{"boundary nullable is ignored", "{type: string, nullable: true}", "{}", `null`, false},
		// T1: non-cyclic oneOf with null enum and integer reference.
		{"positive noncyclic oneOf null", oneOfNonCyclic, "{A: {type: integer}}", `null`, true},
		{"positive noncyclic oneOf integer", oneOfNonCyclic, "{A: {type: integer}}", `1`, true},
		{"negative noncyclic oneOf string", oneOfNonCyclic, "{A: {type: integer}}", `"x"`, false},
		// T2: recursive oneOf cutting A at any depth.
		{"positive recursive oneOf cut", "{$ref: '#/components/schemas/A'}", recOneOf, `{"next":null}`, true},
		{"positive recursive oneOf string", "{$ref: '#/components/schemas/A'}", recOneOf, `{"next":"s"}`, true},
		{"positive recursive oneOf nested cut", "{$ref: '#/components/schemas/A'}", recOneOf, `{"next":{"next":null}}`, true},
		{"negative recursive oneOf integer", "{$ref: '#/components/schemas/A'}", recOneOf, `{"next":1}`, false},
		// T4: path-dependent cycle cut across A and B.
		{"positive path cut A then B", "{$ref: '#/components/schemas/A'}", mutual, `{"b":{"a":null}}`, true},
		{"negative path cut A rejects null B", "{$ref: '#/components/schemas/A'}", mutual, `{"b":null}`, false},
		{"positive path cut B then A", "{$ref: '#/components/schemas/B'}", mutual, `{"a":{"b":null}}`, true},
		{"negative path cut B rejects null A", "{$ref: '#/components/schemas/B'}", mutual, `{"a":null}`, false},
		// T7: component name holding JSON Pointer special characters.
		{"positive pointer unsafe component name", "{$ref: '#/components/schemas/a/b~c d'}", "{'a/b~c d': {type: integer}}", `1`, true},
		{"negative pointer unsafe component name wrong type", "{$ref: '#/components/schemas/a/b~c d'}", "{'a/b~c d': {type: integer}}", `"x"`, false},
	})
}

// responseSelectionCase is one response block table row for TestExampleOracleResponseSelection.
type responseSelectionCase struct {
	name, responses, example string
	wantErr                  error
	valid                    bool
}

// runResponseSelectionCases executes response selection table cases against exampleSchema.
func runResponseSelectionCases(t *testing.T, tests []responseSelectionCase) {
	t.Helper()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			spec := "paths:\n  /x:\n    get:\n      responses:\n" + test.responses
			resolved, err := exampleSchema(spec)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("exampleSchema error = %v, want %v", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("exampleSchema: %v", err)
			}
			if got := validateExample(resolved, []byte(test.example)) == nil; got != test.valid {
				t.Errorf("valid = %t, want %t", got, test.valid)
			}
		})
	}
}

// TestExampleOracleResponseSelection covers F1 status-code sorting and media-type precedence.
func TestExampleOracleResponseSelection(t *testing.T) {
	t.Parallel()
	twoCodes := "        '201': {content: {application/json: {schema: {type: integer}}}}\n" +
		"        '200': {content: {application/json: {schema: {type: string}}}}\n"
	bothMedia := "        '200': {content: {text/json: {schema: {type: integer}}, application/json: {schema: {type: string}}}}\n"
	wildcard := "        '2XX': {content: {application/json: {schema: {type: string}}}}\n" +
		"        '201': {content: {application/json: {schema: {type: integer}}}}\n"
	runResponseSelectionCases(t, []responseSelectionCase{
		{"positive only 201", "        '201': {content: {application/json: {schema: {type: integer}}}}\n", `1`, nil, true},
		{"positive 200 chosen over 201", twoCodes, `"s"`, nil, true},
		{"negative 201 example rejected when 200 present", twoCodes, `1`, nil, false},
		{"positive text/json only", "        '200': {content: {text/json: {schema: {type: boolean}}}}\n", `true`, nil, true},
		{"positive application/json chosen over text/json", bothMedia, `"s"`, nil, true},
		{"negative text/json example rejected when application/json present", bothMedia, `1`, nil, false},
		{"boundary application/json without schema falls back to text/json", "        '200': {content: {application/json: {}, text/json: {schema: {type: integer}}}}\n", `1`, nil, true},
		{"boundary 201 sorts before 2XX", wildcard, `1`, nil, true},
		{"negative 2XX example rejected when 201 sorts first", wildcard, `"s"`, nil, false},
		{"negative first 2xx lacks JSON schema", "        '200': {content: {text/plain: {schema: {type: string}}}}\n        '201': {content: {application/json: {schema: {type: integer}}}}\n", ``, errNoSchema, false},
		{"negative no 2xx status code", "        '404': {content: {application/json: {schema: {type: integer}}}}\n", ``, errNoSchema, false},
	})
}

// buildGETXExample parses spec and builds the GET /x response example via contractOf.
func buildGETXExample(t *testing.T, spec string) []byte {
	t.Helper()
	file, err := parse(t, spec).contractOf(pin{Name: "sample", Operations: []string{"GET /x"}})
	if err != nil {
		t.Fatalf("contractOf: %v", err)
	}
	return file.Operations["GET /x"].Response
}

// refASchema is a component $ref to schema A used by unselected-branch oracle tests.
const refASchema = "{$ref: '#/components/schemas/A'}"

// oneOfCutSchemas is component A with null in oneOf[0] and a self-reference in oneOf[1].
const oneOfCutSchemas = "{A: {type: object, properties: {next: {oneOf: [{enum: [~]}, " + refASchema + "]}}}}"

// oneOfThreeSchemas is component A with null in oneOf[0], string in oneOf[1], and a self-reference in oneOf[2].
const oneOfThreeSchemas = "{A: {type: object, properties: {next: {oneOf: [{enum: [~]}, {type: string}, " + refASchema + "]}}}}"

// oneOfDeepLaterSchemas is component A with null in oneOf[0] and a nested required self-reference in oneOf[1].
const oneOfDeepLaterSchemas = "{A: {type: object, properties: {next: {oneOf: [{enum: [~]}, {type: object, properties: {a: " + refASchema + "}, required: [a]}]}}}}"

// laterAnyOfNestedSchemas is component A with null in oneOf[0] and anyOf[0] referencing A in oneOf[1].
const laterAnyOfNestedSchemas = "{A: {type: object, properties: {next: {oneOf: [{enum: [~]}, {anyOf: [" + refASchema + "]}]}}}}"

// laterAllOfNestedSchemas is component A with null in oneOf[0] and allOf[0] referencing A in oneOf[1].
const laterAllOfNestedSchemas = "{A: {type: object, properties: {next: {oneOf: [{enum: [~]}, {allOf: [" + refASchema + "]}]}}}}"

// laterOneOfNestedSchemas is component A with null in oneOf[0] and oneOf with A then string in oneOf[1].
const laterOneOfNestedSchemas = "{A: {type: object, properties: {next: {oneOf: [{enum: [~]}, {oneOf: [" + refASchema + ", {type: string}]}]}}}}"

// TestExampleOracleUnselectedBranches checks that entries after the first of anyOf and oneOf keep
// component references exact while entry 0 and single-entry allOf still accept recursive cycle cuts.
func TestExampleOracleUnselectedBranches(t *testing.T) {
	t.Parallel()
	anyOfLater := "{A: {type: object, properties: {next: {anyOf: [{type: string}, " + refASchema + "]}}}}"
	oneOfLater := "{A: {type: object, properties: {next: {oneOf: [{type: string}, " + refASchema + "]}}}}"
	anyOfFirst := "{A: {type: object, properties: {next: {anyOf: [" + refASchema + ", {type: string}]}}}}"
	allOfSingle := "{A: {type: object, properties: {next: {allOf: [" + refASchema + "]}}}}"
	runOracleCases(t, []oracleCase{
		{"positive oneOf later entry keeps its reference exact", refASchema, oneOfCutSchemas, `{"next":null}`, true},
		{"positive oneOf later entry nested cut", refASchema, oneOfCutSchemas, `{"next":{"next":null}}`, true},
		{"negative oneOf later entry integer", refASchema, oneOfCutSchemas, `{"next":1}`, false},
		{"positive oneOf third entry keeps its reference exact", refASchema, oneOfThreeSchemas, `{"next":null}`, true},
		{"negative anyOf later entry rejects null", refASchema, anyOfLater, `{"next":null}`, false},
		{"negative anyOf later entry rejects nested null", refASchema, anyOfLater, `{"next":{"next":null}}`, false},
		{"positive anyOf later entry nested string", refASchema, anyOfLater, `{"next":{"next":"s"}}`, true},
		{"negative oneOf later entry rejects null", refASchema, oneOfLater, `{"next":null}`, false},
		{"negative oneOf later nested reference rejects null", refASchema, oneOfDeepLaterSchemas, `{"next":{"a":null}}`, false},
		{"boundary oneOf later nested reference empty object", refASchema, oneOfDeepLaterSchemas, `{"next":{"a":{}}}`, true},
		{"positive anyOf first entry cut", refASchema, anyOfFirst, `{"next":null}`, true},
		{"positive allOf single entry cut", refASchema, allOfSingle, `{"next":null}`, true},
	})
}

// TestExampleOracleUnselectedBranchRoundTrip builds GET /x examples for cyclic oneOf schemas whose
// unselected branches reference A and checks that the oracle accepts the built {"next":null} value.
func TestExampleOracleUnselectedBranchRoundTrip(t *testing.T) {
	t.Parallel()
	want := []byte(`{"next":null}`)
	cases := []struct {
		name, schemas string
	}{
		{"oneOfCut", oneOfCutSchemas},
		{"oneOfThree", oneOfThreeSchemas},
		{"oneOfDeepLater", oneOfDeepLaterSchemas},
		{"laterAnyOfNested", laterAnyOfNestedSchemas},
		{"laterAllOfNested", laterAllOfNestedSchemas},
		{"laterOneOfNested", laterOneOfNestedSchemas},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := fmt.Sprintf(schemaDocument(refASchema, tc.schemas), "")
			got := buildGETXExample(t, spec)
			if !slices.Equal(got, want) {
				t.Fatalf("buildGETXExample = %s, want %s", got, want)
			}
			checkExampleValid(t, spec, got)
		})
	}
}

// TestExampleOracleEntryModes checks that exact mode propagates into nested anyOf, allOf, and oneOf
// entries of unselected branches while non-exact allOf and prefixItems entries keep cycle cuts.
func TestExampleOracleEntryModes(t *testing.T) {
	t.Parallel()
	allOfTwo := "{A: {type: object, properties: {next: {allOf: [" + refASchema + ", " + refASchema + "]}}}}"
	allOfLaterOnly := "{A: {type: object, properties: {next: {allOf: [{}, " + refASchema + "]}}}}"
	prefixTwo := "{A: {type: object, properties: {next: {type: array, prefixItems: [" + refASchema + ", " + refASchema + "]}}}}"
	runOracleCases(t, []oracleCase{
		{"positive later oneOf entry keeps nested anyOf entry 0 exact", refASchema, laterAnyOfNestedSchemas, `{"next":null}`, true},
		{"positive later oneOf entry nested anyOf cut one level down", refASchema, laterAnyOfNestedSchemas, `{"next":{"next":null}}`, true},
		{"negative later oneOf entry nested anyOf integer", refASchema, laterAnyOfNestedSchemas, `{"next":1}`, false},
		{"positive later oneOf entry keeps nested allOf entry exact", refASchema, laterAllOfNestedSchemas, `{"next":null}`, true},
		{"positive later oneOf entry keeps nested oneOf entry 0 exact", refASchema, laterOneOfNestedSchemas, `{"next":null}`, true},
		{"boundary later oneOf entry nested oneOf string", refASchema, laterOneOfNestedSchemas, `{"next":"s"}`, true},
		{"positive allOf later entry keeps the cut", refASchema, allOfTwo, `{"next":null}`, true},
		{"positive allOf reference only in a later entry keeps the cut", refASchema, allOfLaterOnly, `{"next":null}`, true},
		{"negative allOf later entry integer", refASchema, allOfTwo, `{"next":1}`, false},
		{"positive prefixItems later entry keeps the cut", refASchema, prefixTwo, `{"next":[null,null]}`, true},
		{"positive prefixItems later entry cut after an object", refASchema, prefixTwo, `{"next":[{},null]}`, true},
		{"boundary prefixItems shorter array", refASchema, prefixTwo, `{"next":[null]}`, true},
		{"negative prefixItems first entry integer", refASchema, prefixTwo, `{"next":[1]}`, false},
	})
}

// TestExampleOracleKeyReading checks unquoted numeric keys and schema aliases.
func TestExampleOracleKeyReading(t *testing.T) {
	t.Parallel()
	t.Run("positive unquoted 200 and numeric property", func(t *testing.T) {
		t.Parallel()
		spec := "paths:\n  /x:\n    get:\n      responses:\n        200:\n          content:\n" +
			"            application/json:\n              schema:\n                type: object\n" +
			"                required: ['1']\n                properties:\n                  1: {type: integer}\n"
		checkExampleValid(t, spec, buildGETXExample(t, spec))
		resolved, err := exampleSchema(spec)
		if err != nil || validateExample(resolved, []byte(`{"1":"bad"}`)) == nil {
			t.Errorf("expected string property 1 to fail integer schema (err=%v)", err)
		}
	})
	t.Run("positive alias to schema", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(schemaDocument(
			"{type: object, x-int: &int {type: integer}, required: [n], properties: {n: *int}}", "{}"), "")
		checkExampleValid(t, spec, buildGETXExample(t, spec))
		resolved, err := exampleSchema(spec)
		if err != nil || validateExample(resolved, []byte(`{"n":"bad"}`)) == nil {
			t.Errorf("expected string property n to fail aliased integer schema (err=%v)", err)
		}
	})
}

// TestExampleOracleKeyReadingOutsideDomain checks YAML keys, floats, unknown keywords, invalid
// $ref targets, and synthetic $defs collisions that fall outside the oracle's domain.
func TestExampleOracleKeyReadingOutsideDomain(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, spec string
	}{
		{"negative merge key", "x-base: &base {type: integer}\n" + fmt.Sprintf(schemaDocument("{<<: *base}", "{}"), "")},
		{"negative merge key in an enum value", fmt.Sprintf(schemaDocument("{enum: [{<<: {a: 1}}]}", "{}"), "")},
		{"negative sequence key", "x-bad: {[a]: 1}\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative null-tagged keyword name in oneOf", fmt.Sprintf(schemaDocument("{oneOf: [{enum: [~]}, {!!null type: integer}]}", "{}"), "")},
		{"negative null-tagged key in an ignored field", "x-bad: {!!null type: 1}\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative binary-tagged keyword name in oneOf", fmt.Sprintf(schemaDocument("{oneOf: [{enum: [~]}, {!!binary dHlwZQ==: integer}]}", "{}"), "")},
		{"negative binary-tagged key in an ignored field", "x-bad: {!!binary dHlwZQ==: 1}\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative repeated keyword", fmt.Sprintf(schemaDocument("{type: string, type: integer}", "{}"), "")},
		{"negative repeated key in another spelling", fmt.Sprintf(schemaDocument("{enum: [{1: a, '1': b}]}", "{}"), "")},
		{"negative null key in a const", fmt.Sprintf(schemaDocument("{const: {~: 1}}", "{}"), "")},
		{"negative null property name", fmt.Sprintf(schemaDocument("{type: object, properties: {null: {type: integer}}}", "{}"), "")},
		{"negative null keyword", fmt.Sprintf(schemaDocument("{type: integer, null: 1}", "{}"), "")},
		{"negative boolean key in an enum value", fmt.Sprintf(schemaDocument("{enum: [{true: a}]}", "{}"), "")},
		{"negative octal key in an enum value", fmt.Sprintf(schemaDocument("{enum: [{010: a}]}", "{}"), "")},
		{"negative number key in an enum value", fmt.Sprintf(schemaDocument("{enum: [{1.0: a}]}", "{}"), "")},
		{"negative custom tag on a key", fmt.Sprintf(schemaDocument("{!name type: integer}", "{}"), "")},
		{"negative alias key", "x-a: &k foo\nx-bad: {*k : 1}\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative custom tag on a schema", fmt.Sprintf(schemaDocument("!!set {type: integer}", "{}"), "")},
		{"negative custom tag on a list", fmt.Sprintf(schemaDocument("{enum: !!omap [a]}", "{}"), "")},
		{"negative non-specific tag on a number", fmt.Sprintf(schemaDocument("{enum: [! 12]}", "{}"), "")},
		{"negative nan scalar", "x-nan: .nan\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative unknown keyword", fmt.Sprintf(schemaDocument("{type: string, foo: 1}", "{}"), "")},
		{"negative nested unknown keyword", fmt.Sprintf(schemaDocument("{type: object, properties: {a: {type: string, foo: 1}}}", "{}"), "")},
		{"negative unknown component ref", fmt.Sprintf(schemaDocument("{$ref: '#/components/schemas/Missing'}", "{A: {type: integer}}"), "")},
		{"negative nested unknown component ref", fmt.Sprintf(schemaDocument("{type: object, properties: {a: {$ref: '#/components/schemas/Missing'}}}", "{A: {type: integer}}"), "")},
		{"negative non-component ref", fmt.Sprintf(schemaDocument("{$ref: '#/definitions/A'}", "{A: {type: integer}}"), "")},
		{"negative root defs collide with e0", fmt.Sprintf(schemaDocument("{type: object, $defs: {e0: {type: string}}, properties: {a: {$ref: '#/components/schemas/A'}}}", "{A: {type: integer}}"), "")},
		{"negative root defs collide with v0", fmt.Sprintf(schemaDocument("{type: object, $defs: {v0: {type: string}}, properties: {a: {$ref: '#/components/schemas/A'}}}", "{A: {type: integer}}"), "")},
		{"negative tagged scalar that does not decode", "x-unused: !!int nope\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative tagged key that does not decode", "x-bad: {!!int nope: 1}\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative infinite scalar", "x-inf: .inf\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative cyclic alias in an ignored field", "x-unused: &loop [" + strings.Join(slices.Repeat([]string{"*loop"}, 64), ", ") + "]\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := exampleSchema(tc.spec); !errors.Is(err, errOutsideOracle) {
				t.Errorf("exampleSchema error = %v, want %v", err, errOutsideOracle)
			}
		})
	}
}

// outsideSpecCase is a named OpenAPI document that exampleSchema must reject with errOutsideOracle.
type outsideSpecCase struct {
	name, spec string
}

// runOutsideOracleCases checks that exampleSchema rejects each spec with errOutsideOracle.
func runOutsideOracleCases(t *testing.T, cases []outsideSpecCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := exampleSchema(tc.spec); !errors.Is(err, errOutsideOracle) {
				t.Errorf("exampleSchema error = %v, want %v", err, errOutsideOracle)
			}
		})
	}
}

// checkNumberExampleExactness checks validateExample on a resolved {type: number} schema for
// exact and inexact JSON number literals.
func checkNumberExampleExactness(t *testing.T) {
	t.Helper()
	resolved, err := exampleSchema(fmt.Sprintf(schemaDocument("{type: number}", "{}"), ""))
	if err != nil {
		t.Fatalf("exampleSchema: %v", err)
	}
	cases := []struct {
		name, example string
		wantErr       error
	}{
		{"negative example decimal fraction 0.1", `0.1`, errOutsideOracle},
		{"negative example integer above 2^53", `9007199254740993`, errOutsideOracle},
		{"negative example exponent overflow 1e400", `1e400`, errOutsideOracle},
		{"negative example lone surrogates", `["\ud800","\ud801"]`, errOutsideOracle},
		{"negative example repeated name", `{"a":1,"a":2}`, errOutsideOracle},
		{"positive example exact binary fraction 0.5", `0.5`, nil},
		{"boundary example integer at 2^53", `9007199254740992`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if gotErr := validateExample(resolved, []byte(tc.example)); !errors.Is(gotErr, tc.wantErr) {
				t.Errorf("validateExample(%s) error = %v, want %v", tc.example, gotErr, tc.wantErr)
			}
		})
	}
}

// TestExampleOracleNumericExactness checks that inexact schema and example numbers return
// errOutsideOracle while float64-exact integers and fractions validate without collision.
func TestExampleOracleNumericExactness(t *testing.T) {
	t.Parallel()
	intDoc := fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")
	runOutsideOracleCases(t, []outsideSpecCase{
		{"negative oneOf with colliding 2^53+1 enum", fmt.Sprintf(schemaDocument("{oneOf: [{enum: [9007199254740992]}, {enum: [9007199254740993]}]}", "{}"), "")},
		{"negative inexact decimal enum 0.1", fmt.Sprintf(schemaDocument("{enum: [0.1]}", "{}"), "")},
		{"negative inexact integer const 2^53+1", fmt.Sprintf(schemaDocument("{const: 9007199254740993}", "{}"), "")},
		{"negative inexact integer in x-unused", "x-unused: 9007199254740993\n" + intDoc},
	})
	runOutsideOracleCases(t, scalarOutsideCases())
	evenPair := "{oneOf: [{enum: [9007199254740992]}, {enum: [9007199254740994]}]}"
	runOracleCases(t, []oracleCase{
		{"positive control oneOf first enum", "{oneOf: [{enum: [1]}, {enum: [2]}]}", "{}", `1`, true},
		{"positive control oneOf second enum", "{oneOf: [{enum: [1]}, {enum: [2]}]}", "{}", `2`, true},
		{"negative control oneOf non-matching integer", "{oneOf: [{enum: [1]}, {enum: [2]}]}", "{}", `3`, false},
		{"boundary exact 2^53 in oneOf", evenPair, "{}", `9007199254740992`, true},
		{"boundary exact 2^53+2 in oneOf", evenPair, "{}", `9007199254740994`, true},
		{"boundary exact 2^64 integer enum", "{type: integer, enum: [18446744073709551616]}", "{}", `18446744073709551616`, true},
		{"positive quoted date", "{enum: ['2020-01-01']}", "{}", `"2020-01-01"`, true},
		{"positive exponent number enum", "{enum: [-1.5e3]}", "{}", `-1500`, true},
		{"positive exact binary fraction enum", "{type: number, enum: [0.5]}", "{}", `0.5`, true},
	})
	checkNumberExampleExactness(t)
}

// scalarOutsideCases lists scalars that yaml.v3 may read differently from YAML 1.2 or that JSON has no
// type for.
func scalarOutsideCases() []outsideSpecCase {
	scalars := []string{"2020-01-01", "2020-01-01T00:00:00Z", "010", "0o10", "0x10", "0b10", "1_000", "1_000.5", "+1", "!!binary YQ==", "!custom a"}
	cases := make([]outsideSpecCase, 0, len(scalars)+1)
	cases = append(cases, outsideSpecCase{"negative unquoted date in an ignored field", "x-date: 2020-01-01\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")})
	for _, scalar := range scalars {
		cases = append(cases, outsideSpecCase{"negative scalar " + scalar, fmt.Sprintf(schemaDocument("{enum: ["+scalar+"]}", "{}"), "")})
	}
	return cases
}

// compilerChainLinks is the longest component chain C0 -> ... -> C<n> the compiler accepts: each
// extra link adds one exact and one variant copy of every earlier open path, so a chain costs
// (n+2)(n+3)/2 jobs: n = 178 stays within maxOracleNodes jobs, n = 179 exceeds it, and the text of
// both stays near 8 KB, far inside the YAML budget.
const compilerChainLinks = 178

// chainSchemas builds the component schemas of a reference chain C0 -> C1 -> ... -> C<length>
// whose last entry is an integer.
func chainSchemas(length int) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := range length {
		b.WriteString("C" + strconv.Itoa(i) + ": {$ref: '#/components/schemas/C" + strconv.Itoa(i+1) + "'}, ")
	}
	b.WriteString("C" + strconv.Itoa(length) + ": {type: integer}}")
	return b.String()
}

// chainSpec returns a spec whose response references the head of a chain of length components.
func chainSpec(length int) string {
	return fmt.Sprintf(schemaDocument("{$ref: '#/components/schemas/C0'}", chainSchemas(length)), "")
}

// dagSchemasPastBound builds a small schema DAG whose path variants exceed maxOracleNodes.
func dagSchemasPastBound() string {
	const depth = 22
	parts := make([]string, 0, depth+1)
	for i := range depth {
		next1 := "D" + strconv.Itoa(i+1)
		next2 := "D" + strconv.Itoa(min(i+2, depth))
		parts = append(parts, fmt.Sprintf(
			"D%d: {type: object, properties: {l: {$ref: '#/components/schemas/%s'}, r: {$ref: '#/components/schemas/%s'}}}",
			i, next1, next2))
	}
	parts = append(parts, fmt.Sprintf("D%d: {type: integer}", depth))
	return "{" + strings.Join(parts, ", ") + "}"
}

// TestExampleOracleBounds checks errNoSchema and errOutsideOracle on node, variant, and cycle bounds.
func TestExampleOracleBounds(t *testing.T) {
	t.Parallel()
	t.Run("negative spec without a response schema", func(t *testing.T) {
		t.Parallel()
		if _, err := exampleSchema("paths: {}"); !errors.Is(err, errNoSchema) {
			t.Errorf("exampleSchema error = %v, want %v", err, errNoSchema)
		}
	})
	t.Run("negative YAML decoder refuses chain text past maxOracleNodes", func(t *testing.T) {
		t.Parallel()
		if _, err := decodeSpec(chainSpec(maxOracleNodes)); !errors.Is(err, errOutsideOracle) {
			t.Errorf("decodeSpec chain text error = %v, want %v", err, errOutsideOracle)
		}
	})
	t.Run("boundary chain at the compiler job bound", func(t *testing.T) {
		t.Parallel()
		spec := chainSpec(compilerChainLinks)
		if _, err := decodeSpec(spec); err != nil {
			t.Fatalf("decodeSpec error = %v, want nil", err)
		}
		if _, err := exampleSchema(spec); err != nil {
			t.Errorf("chain at the compiler bound error = %v, want nil", err)
		}
	})
	t.Run("negative chain past the compiler job bound", func(t *testing.T) {
		t.Parallel()
		spec := chainSpec(compilerChainLinks + 1)
		if _, err := decodeSpec(spec); err != nil {
			t.Fatalf("decodeSpec within the YAML budget error = %v, want nil", err)
		}
		if _, err := exampleSchema(spec); !errors.Is(err, errOutsideOracle) {
			t.Errorf("compiler chain past the job bound error = %v, want %v", err, errOutsideOracle)
		}
	})
	t.Run("boundary variant explosion past maxOracleNodes", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(schemaDocument("{$ref: '#/components/schemas/D0'}", dagSchemasPastBound()), "")
		if _, err := decodeSpec(spec); err != nil {
			t.Fatalf("decodeSpec within the YAML budget error = %v, want nil", err)
		}
		if _, err := exampleSchema(spec); !errors.Is(err, errOutsideOracle) {
			t.Errorf("variant bound error = %v, want %v", err, errOutsideOracle)
		}
	})
	t.Run("negative unguarded reference cycle", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(schemaDocument(
			"{$ref: '#/components/schemas/A'}",
			"{A: {oneOf: [{type: string}, {$ref: '#/components/schemas/A'}]}}"), "")
		if _, err := exampleSchema(spec); !errors.Is(err, errOutsideOracle) {
			t.Errorf("unguarded cycle error = %v, want %v", err, errOutsideOracle)
		}
	})
	t.Run("boundary unused broken component ignored", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(schemaDocument("{type: integer}", "{Unused: {$ref: '#/components/schemas/Absent'}}"), "")
		checkExampleValid(t, spec, []byte(`1`))
	})
}

// fuzzSeeds returns the seed corpus documents for FuzzExampleValid, including PR 1379 review
// shapes and PR 1416 F1/F2 shapes (201, text/json, non-cyclic oneOf, and recursive oneOf).
func fuzzSeeds() []string {
	pairs := [][2]string{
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
		{"{oneOf: [{enum: [~]}, {$ref: '#/components/schemas/A'}]}", "{A: {type: integer}}"},
		{
			"{$ref: '#/components/schemas/A'}",
			"{A: {type: object, properties: {next: {oneOf: [{$ref: '#/components/schemas/A'}, {type: string}]}}}}",
		},
	}
	docs := make([]string, 0, len(pairs)+5)
	for _, pair := range pairs {
		docs = append(docs, fmt.Sprintf(schemaDocument(pair[0], pair[1]), ""))
	}
	docs = append(docs,
		"paths:\n  /x:\n    get:\n      responses:\n        '201':\n          content:\n            application/json:\n              schema: {type: integer}\n",
		"paths:\n  /x:\n    get:\n      responses:\n        '200':\n          content:\n            text/json:\n              schema: {type: string}\n",
		fmt.Sprintf(schemaDocument("{anyOf: [{type: string}, {type: number, minimum: 0, exclusiveMinimum: true}]}", "{}"), ""),
		fmt.Sprintf(schemaDocument("{type: integer, description: 7}", "{}"), ""),
		fmt.Sprintf(schemaDocument("{type: object, properties: {a: {type: integer, title: 7, deprecated: x, readOnly: x, examples: x, format: 7}}, required: [a]}", "{}"), ""),
	)
	return docs
}

// TestExampleOracleFuzzSeeds verifies that every buildable FuzzExampleValid seed builds, stays
// inside the oracle's domain (errOutsideOracle fails rather than skips), and validates.
func TestExampleOracleFuzzSeeds(t *testing.T) {
	t.Parallel()
	op := pin{Name: "sample", Operations: []string{"GET /x"}}
	for i, seed := range fuzzSeeds() {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			file, err := parse(t, seed).contractOf(op)
			if i < 3 {
				if err == nil {
					t.Fatalf("seed %d unexpectedly built %s", i, file.Operations["GET /x"].Response)
				}
				return
			}
			if err != nil {
				t.Fatalf("seed %d contractOf: %v", i, err)
			}
			checkExampleValid(t, seed, file.Operations["GET /x"].Response)
		})
	}
}

// FuzzExampleValid holds every example the builder emits to the oracle, skipping only documents
// outside the domain of the oracle (errOutsideOracle).
func FuzzExampleValid(f *testing.F) {
	for _, seed := range fuzzSeeds() {
		f.Add(seed)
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
		resolved, err := exampleSchema(spec)
		if errors.Is(err, errOutsideOracle) {
			t.Skip(err.Error())
		}
		if err != nil {
			t.Fatalf("oracle cannot read the schema: %v", err)
		}
		if err := validateExample(resolved, file.Operations["GET /x"].Response); err != nil {
			if errors.Is(err, errOutsideOracle) {
				t.Skip(err.Error())
			}
			t.Errorf("example %s does not satisfy its schema: %v", file.Operations["GET /x"].Response, err)
		}
	})
}

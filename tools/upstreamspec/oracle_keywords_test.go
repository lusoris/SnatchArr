// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// keywordClass names how copyKeywords handles one schema keyword.
type keywordClass uint8

const (
	classDropped keywordClass = iota
	classAsserting
	classBound
	classSchema
	classRefused
)

// keywordRule classifies one JSON Schema or OpenAPI keyword and copies or converts it into dst.
type keywordRule struct {
	class keywordClass
	apply func(dst, src map[string]any, key string, val any) error
}

// keywordRules is the oracle allow-list of JSON Schema 2020-12 and OpenAPI schema keywords.
// Every key read by jsonschema.Schema plus the four OpenAPI-only annotations is classified here;
// copyKeywords drops annotations and x- extensions, converts OpenAPI 3.0 boolean bounds, and
// rejects any other or mistyped keyword with errOutsideOracle.
var keywordRules = map[string]keywordRule{
	// Dropped annotations (not copied).
	"$comment":         droppedRule(),
	"contentEncoding":  droppedRule(),
	"contentMediaType": droppedRule(),
	"default":          droppedRule(),
	"deprecated":       droppedRule(),
	"description":      droppedRule(),
	"example":          droppedRule(),
	"examples":         droppedRule(),
	"externalDocs":     droppedRule(),
	"format":           droppedRule(),
	"nullable":         droppedRule(),
	"readOnly":         droppedRule(),
	"title":            droppedRule(),
	"writeOnly":        droppedRule(),
	"xml":              droppedRule(),

	// Asserting keywords (copied after a type and domain check).
	"const":             assertRule(isAny),
	"dependentRequired": assertRule(isDependentRequired),
	"enum":              assertRule(isSlice),
	"maxContains":       assertRule(isNonNegativeInt),
	"maxItems":          assertRule(isNonNegativeInt),
	"maxLength":         assertRule(isNonNegativeInt),
	"maxProperties":     assertRule(isNonNegativeInt),
	"maximum":           inclusiveBoundRule("exclusiveMaximum"),
	"minContains":       assertRule(isNonNegativeInt),
	"minItems":          assertRule(isNonNegativeInt),
	"minLength":         assertRule(isNonNegativeInt),
	"minProperties":     assertRule(isNonNegativeInt),
	"minimum":           inclusiveBoundRule("exclusiveMinimum"),
	"multipleOf":        assertRule(isPositiveNumber),
	"pattern":           assertRule(isValidPattern),
	"required":          assertRule(isStringSlice),
	"type":              assertRule(isValidTypeKeyword),
	"uniqueItems":       assertRule(isBool),

	// Exclusive bounds (numeric JSON Schema 2020-12 or boolean OpenAPI 3.0).
	"exclusiveMaximum": exclusiveBoundRule("maximum"),
	"exclusiveMinimum": exclusiveBoundRule("minimum"),

	// Schema-holding keywords (copied after a shape check; enqueueChildren rewrites subschemas).
	"$defs":                 schemaRule(isSchemaMap),
	"$ref":                  schemaRule(isString),
	"additionalProperties":  schemaRule(isSchemaOrBool),
	"allOf":                 schemaRule(isSchemaSlice),
	"anyOf":                 schemaRule(isSchemaSlice),
	"contains":              schemaRule(isSchemaOrBool),
	"contentSchema":         schemaRule(isSchemaOrBool),
	"definitions":           schemaRule(isSchemaMap),
	"dependentSchemas":      schemaRule(isSchemaMap),
	"else":                  schemaRule(isSchemaOrBool),
	"if":                    schemaRule(isSchemaOrBool),
	"items":                 schemaRule(isSchemaOrBool),
	"not":                   schemaRule(isSchemaOrBool),
	"oneOf":                 schemaRule(isSchemaSlice),
	"patternProperties":     schemaRule(isPatternSchemaMap),
	"prefixItems":           schemaRule(isSchemaSlice),
	"properties":            schemaRule(isSchemaMap),
	"propertyNames":         schemaRule(isSchemaOrBool),
	"then":                  schemaRule(isSchemaOrBool),
	"unevaluatedItems":      schemaRule(isSchemaOrBool),
	"unevaluatedProperties": schemaRule(isSchemaOrBool),

	// Dialect, identifier, anchor, and vocabulary keywords outside the oracle's domain.
	"$anchor":        refusedRule(),
	"$dynamicAnchor": refusedRule(),
	"$dynamicRef":    refusedRule(),
	"$id":            refusedRule(),
	"$schema":        refusedRule(),
	"$vocabulary":    refusedRule(),
	// Draft-07 forms jsonschema-go v0.4.3 checks only in draft-07 mode.
	"additionalItems": refusedRule(),
	"dependencies":    refusedRule(),
}

// copyKeywords copies or converts supported keywords from src into dst through keywordRules,
// dropping annotations and x- extensions and returning errOutsideOracle for anything else.
func copyKeywords(dst, src map[string]any) error {
	if _, hasDefs := src["$defs"]; hasDefs {
		if _, hasLegacy := src["definitions"]; hasLegacy {
			return errOutsideOracle
		}
	}
	for key, val := range src {
		if strings.HasPrefix(key, "x-") {
			continue
		}
		rule, ok := keywordRules[key]
		if !ok {
			return errOutsideOracle
		}
		if err := rule.apply(dst, src, key, val); err != nil {
			return err
		}
	}
	return nil
}

// droppedRule builds a keywordRule for an annotation that copyKeywords omits from dst.
func droppedRule() keywordRule {
	return keywordRule{
		class: classDropped,
		apply: func(_, _ map[string]any, _ string, _ any) error { return nil },
	}
}

// refusedRule builds a keywordRule for a keyword outside the oracle's domain.
func refusedRule() keywordRule {
	return keywordRule{
		class: classRefused,
		apply: func(_, _ map[string]any, _ string, _ any) error { return errOutsideOracle },
	}
}

// assertRule builds a keywordRule for an asserting keyword validated by valid.
func assertRule(valid func(any) bool) keywordRule {
	return keywordRule{
		class: classAsserting,
		apply: func(dst, _ map[string]any, key string, val any) error {
			if !valid(val) {
				return errOutsideOracle
			}
			dst[key] = val
			return nil
		},
	}
}

// schemaRule builds a keywordRule for a subschema-bearing keyword validated by valid.
func schemaRule(valid func(any) bool) keywordRule {
	return keywordRule{
		class: classSchema,
		apply: func(dst, _ map[string]any, key string, val any) error {
			if !valid(val) {
				return errOutsideOracle
			}
			dst[key] = val
			return nil
		},
	}
}

// inclusiveBoundRule builds the asserting rule for minimum or maximum, omitting the inclusive
// bound when its OpenAPI 3.0 boolean sibling (exclusiveMinimum or exclusiveMaximum) is true.
func inclusiveBoundRule(exclusiveKey string) keywordRule {
	return keywordRule{
		class: classAsserting,
		apply: func(dst, src map[string]any, key string, val any) error {
			if !isJSONNumber(val) {
				return errOutsideOracle
			}
			if excl, isBool := src[exclusiveKey].(bool); isBool && excl {
				return nil
			}
			dst[key] = val
			return nil
		},
	}
}

// exclusiveBoundRule builds the bound rule for exclusiveMinimum or exclusiveMaximum, converting
// OpenAPI 3.0 boolean bounds beside a numeric inclusive sibling into JSON Schema 2020-12 numbers.
func exclusiveBoundRule(inclusiveKey string) keywordRule {
	return keywordRule{
		class: classBound,
		apply: func(dst, src map[string]any, key string, val any) error {
			if isJSONNumber(val) {
				dst[key] = val
				return nil
			}
			flag, isBool := val.(bool)
			if !isBool {
				return errOutsideOracle
			}
			if !flag {
				return nil
			}
			bound, exists := src[inclusiveKey]
			if !exists || !isJSONNumber(bound) {
				return errOutsideOracle
			}
			dst[key] = bound
			return nil
		},
	}
}

// isAny accepts every YAML-decoded value, null included, for const.
func isAny(_ any) bool { return true }

// isString reports whether val is a string.
func isString(val any) bool {
	_, ok := val.(string)
	return ok
}

// Parts of sharedPattern: an escape of one character, an escape of a character set, and the
// characters that stand for themselves outside and inside a bracketed class.
const (
	patternEscape    = `\\[fnrtv^$\\.*+?()\[\]{}|/]`
	patternSetEscape = `\\[dDwW]`
	patternLiteral   = " !\"#%&',/0-9:;<=>@A-Z_`a-z~"
	patternMember    = `(?:[` + patternLiteral + `$()*+.?{|}]|` + patternEscape + `|\\-)`
	patternClass     = `\[\^?(?:-|-?(?:` + patternMember + `(?:-` + patternMember + `)?|` + patternSetEscape + `)+-?)\]`
	patternRepeat    = `(?:[*+?]|\{(?:0|[1-9][0-9]*)(?:,(?:0|[1-9][0-9]*)?)?\})\??`
)

// sharedPattern matches the expressions that Go and ECMA-262 (flag u, the dialect of JSON Schema)
// read the same way. It is an allow-list: `.`, `\s` and `\b` stand for other characters in Go, inline
// flags and POSIX classes exist only in Go, and lookaround exists only in ECMA-262.
var sharedPattern = regexp.MustCompile(`^(?:[\^$|]|\((?:\?:)?|(?:[` + patternLiteral + `-]|` +
	patternEscape + `|` + patternSetEscape + `|` + patternClass + `|\))(?:` + patternRepeat + `)?)*$`)

// isSharedPattern reports whether pattern compiles in Go and means the same in ECMA-262.
func isSharedPattern(pattern string) bool {
	if !sharedPattern.MatchString(pattern) {
		return false
	}
	_, err := regexp.Compile(pattern)
	return err == nil
}

// isValidPattern reports whether val is a string holding a pattern of the shared dialect.
func isValidPattern(val any) bool {
	s, ok := val.(string)
	return ok && isSharedPattern(s)
}

// isBool reports whether val is a boolean.
func isBool(val any) bool {
	_, ok := val.(bool)
	return ok
}

// isSlice reports whether val is a decoded YAML sequence.
func isSlice(val any) bool {
	_, ok := val.([]any)
	return ok
}

// isSchemaTypeName reports whether name is one of the seven JSON Schema 2020-12 primitive types.
func isSchemaTypeName(name string) bool {
	return slices.Contains([]string{
		"null", "boolean", "object", "array", "number", "string", "integer",
	}, name)
}

// isValidTypeKeyword reports whether val is a JSON Schema type name or a non-empty unique list of them.
func isValidTypeKeyword(val any) bool {
	if s, ok := val.(string); ok {
		return isSchemaTypeName(s)
	}
	items, ok := val.([]any)
	if !ok || len(items) == 0 {
		return false
	}
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		s, isStr := item.(string)
		if !isStr || !isSchemaTypeName(s) {
			return false
		}
		if _, dup := seen[s]; dup {
			return false
		}
		seen[s] = struct{}{}
	}
	return true
}

// isJSONNumber reports whether val is a finite numeric value.
func isJSONNumber(val any) bool {
	switch v := val.(type) {
	case int, int64, uint64:
		return true
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0)
	default:
		return false
	}
}

// isPositiveNumber reports whether val is a finite number strictly greater than zero.
func isPositiveNumber(val any) bool {
	switch v := val.(type) {
	case int:
		return v > 0
	case int64:
		return v > 0
	case uint64:
		return v > 0
	case float64:
		return v > 0 && !math.IsInf(v, 0)
	default:
		return false
	}
}

// isNonNegativeInt reports whether val is a non-negative integer within jsonschema.Schema's int32
// range, accepting a zero-fraction YAML float64 when the decoder accepts it.
func isNonNegativeInt(val any) bool {
	const limit = math.MaxInt32
	switch v := val.(type) {
	case int:
		return v >= 0 && v <= limit
	case int64:
		return v >= 0 && v <= limit
	case uint64:
		return v <= limit
	case float64:
		return isNonNegativeIntFloat(v)
	default:
		return false
	}
}

// isNonNegativeIntFloat reports whether f is an exact integer in [0, MaxInt32].
func isNonNegativeIntFloat(f float64) bool {
	return f >= 0 && f <= math.MaxInt32 && math.Trunc(f) == f
}

// isStringSlice reports whether val is a YAML sequence whose elements are all strings.
func isStringSlice(val any) bool {
	items, ok := val.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		if _, isStr := item.(string); !isStr {
			return false
		}
	}
	return true
}

// isDependentRequired reports whether val is a mapping from property names to string lists.
func isDependentRequired(val any) bool {
	m, ok := val.(map[string]any)
	if !ok {
		return false
	}
	for _, list := range m {
		if !isStringSlice(list) {
			return false
		}
	}
	return true
}

// isSchemaOrBool reports whether val is a schema mapping or a boolean schema.
func isSchemaOrBool(val any) bool {
	switch val.(type) {
	case map[string]any, bool:
		return true
	default:
		return false
	}
}

// isSchemaSlice reports whether val is a YAML sequence of schema mappings or boolean schemas.
func isSchemaSlice(val any) bool {
	items, ok := val.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		if !isSchemaOrBool(item) {
			return false
		}
	}
	return true
}

// isSchemaMap reports whether val is a mapping whose values are schema mappings or boolean schemas.
func isSchemaMap(val any) bool {
	m, ok := val.(map[string]any)
	if !ok {
		return false
	}
	for _, entry := range m {
		if !isSchemaOrBool(entry) {
			return false
		}
	}
	return true
}

// isPatternSchemaMap reports whether val is a schema map whose keys are patterns of the shared dialect.
func isPatternSchemaMap(val any) bool {
	m, ok := val.(map[string]any)
	if !ok {
		return false
	}
	for pat, entry := range m {
		if !isSchemaOrBool(entry) || !isSharedPattern(pat) {
			return false
		}
	}
	return true
}

// decoderField pairs a JSON keyword decoded by jsonschema.Schema with its target Go field type.
type decoderField struct {
	key string
	typ reflect.Type
}

// collectDecoderFields reflects over jsonschema.Schema for tagged fields and adds the json:"-"
// keywords decoded by jsonschema.Schema.UnmarshalJSON (type, items, dependencies).
func collectDecoderFields(t *testing.T) []decoderField {
	t.Helper()
	schemaType := reflect.TypeFor[jsonschema.Schema]()
	visible := reflect.VisibleFields(schemaType)
	fields := make([]decoderField, 0, len(visible))
	for _, sf := range visible {
		name, _, _ := strings.Cut(sf.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		fields = append(fields, decoderField{key: name, typ: sf.Type})
	}
	custom := [][2]string{
		{"type", "Type"},
		{"items", "Items"},
		{"dependencies", "DependencySchemas"},
	}
	for _, pair := range custom {
		sf, ok := schemaType.FieldByName(pair[1])
		if !ok || sf.Tag.Get("json") != "-" {
			t.Fatalf("jsonschema.Schema custom field %s (%s) changed layout", pair[1], pair[0])
		}
		fields = append(fields, decoderField{key: pair[0], typ: sf.Type})
	}
	slices.SortFunc(fields, func(a, b decoderField) int {
		return strings.Compare(a.key, b.key)
	})
	return fields
}

// keywordTableProblems returns every mismatch between rules and the collected decoder fields plus
// the OpenAPI-only dropped annotations (example, externalDocs, nullable, xml).
func keywordTableProblems(rules map[string]keywordRule, fields []decoderField) []string {
	openAPIOnlyDropped := []string{"example", "externalDocs", "nullable", "xml"}
	collected := make(map[string]struct{}, len(fields))
	var problems []string
	for _, f := range fields {
		collected[f.key] = struct{}{}
		if _, ok := rules[f.key]; !ok {
			problems = append(problems, "missing decoder keyword "+f.key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(rules)) {
		if _, ok := collected[key]; ok {
			continue
		}
		if slices.Contains(openAPIOnlyDropped, key) && rules[key].class == classDropped {
			continue
		}
		problems = append(problems, "unclassified keywordRules entry "+key)
	}
	return problems
}

// TestOracleKeywordTableCoversDecoder verifies that keywordRules classifies every field decoded by
// jsonschema.Schema plus only the four OpenAPI-only dropped annotations, and replays planted gaps.
func TestOracleKeywordTableCoversDecoder(t *testing.T) {
	t.Parallel()
	fields := collectDecoderFields(t)
	if problems := keywordTableProblems(keywordRules, fields); len(problems) > 0 {
		t.Fatalf("keywordRules mismatch: %v", problems)
	}
	missing := maps.Clone(keywordRules)
	delete(missing, "minimum")
	if problems := keywordTableProblems(missing, fields); len(problems) != 1 || !strings.Contains(problems[0], "minimum") {
		t.Errorf("planted missing decoder keyword not caught: %v", problems)
	}
	extra := maps.Clone(keywordRules)
	extra["unclassified"] = droppedRule()
	if problems := keywordTableProblems(extra, fields); len(problems) != 1 || !strings.Contains(problems[0], "unclassified") {
		t.Errorf("planted extra keywordRules entry not caught: %v", problems)
	}
}

// wrongValueForFieldType returns a wrong-typed YAML scalar for typ, or skip=true for any and RawMessage.
func wrongValueForFieldType(t *testing.T, key string, typ reflect.Type) (string, bool) {
	t.Helper()
	switch {
	case typ == reflect.TypeFor[*any]() || typ.Kind() == reflect.Interface || typ == reflect.TypeFor[json.RawMessage]():
		return "", true
	case typ == reflect.TypeFor[*jsonschema.Schema]() || typ == reflect.TypeFor[[]*jsonschema.Schema]():
		return "7", false
	case typ == reflect.TypeFor[*float64]() || typ == reflect.TypeFor[*int]():
		return "x", false
	case typ.Kind() == reflect.String || typ.Kind() == reflect.Map:
		return "7", false
	case typ.Kind() == reflect.Bool || typ.Kind() == reflect.Slice:
		return "x", false
	default:
		t.Fatalf("unhandled Go type %s for keyword %s", typ, key)
		return "", false
	}
}

// checkWrongTypedKeyword checks one planted wrong-typed keyword spec against exampleSchema.
func checkWrongTypedKeyword(t *testing.T, key, spec string) {
	t.Helper()
	resolved, err := exampleSchema(spec)
	if keywordRules[key].class == classDropped {
		if err != nil {
			t.Errorf("%s: exampleSchema error = %v, want nil", key, err)
			return
		}
		if valErr := validateExample(resolved, []byte(`"string"`)); valErr != nil {
			t.Errorf("%s: validateExample error = %v, want nil", key, valErr)
		}
		return
	}
	if !errors.Is(err, errOutsideOracle) {
		t.Errorf("%s: exampleSchema error = %v, want errOutsideOracle", key, err)
	}
}

// TestOracleWrongTypedKeywords plants a wrong-typed value for every collected decoder keyword
// except const (*any) and default (json.RawMessage), which accept any JSON value.
func TestOracleWrongTypedKeywords(t *testing.T) {
	t.Parallel()
	var skipped []string
	for _, f := range collectDecoderFields(t) {
		wrong, skip := wrongValueForFieldType(t, f.key, f.typ)
		if skip {
			skipped = append(skipped, f.key)
			continue
		}
		response := "{anyOf: [{type: string}, {type: integer, " + f.key + ": " + wrong + "}]}"
		spec := fmt.Sprintf(schemaDocument(response, "{}"), "")
		checkWrongTypedKeyword(t, f.key, spec)
	}
	wantSkipped := []string{"const", "default"}
	if !slices.Equal(skipped, wantSkipped) {
		t.Errorf("skipped any/RawMessage keywords = %v, want %v", skipped, wantSkipped)
	}
}

// assertingCheck pairs one asserting keyword schema with a matching and a failing JSON example.
type assertingCheck struct {
	key, schema, good, bad string
}

// assertingKeywordChecks returns one positive and negative check pair per asserting keyword.
func assertingKeywordChecks() []assertingCheck {
	return []assertingCheck{
		{"const", "{const: 7}", `7`, `8`},
		{"dependentRequired", "{type: object, dependentRequired: {a: [b]}}", `{"a":1,"b":2}`, `{"a":1}`},
		{"enum", "{enum: [a, b]}", `"a"`, `"c"`},
		{"maxContains", "{type: array, contains: {type: integer}, maxContains: 1}", `[1]`, `[1,2]`},
		{"maxItems", "{type: array, maxItems: 1}", `[1]`, `[1,2]`},
		{"maxLength", "{type: string, maxLength: 2}", `"ab"`, `"abc"`},
		{"maxProperties", "{type: object, maxProperties: 1}", `{"a":1}`, `{"a":1,"b":2}`},
		{"maximum", "{type: number, maximum: 5}", `5`, `6`},
		{"minContains", "{type: array, contains: {type: integer}, minContains: 2}", `[1,2]`, `[1]`},
		{"minItems", "{type: array, minItems: 2}", `[1,2]`, `[1]`},
		{"minLength", "{type: string, minLength: 3}", `"abc"`, `"ab"`},
		{"minProperties", "{type: object, minProperties: 2}", `{"a":1,"b":2}`, `{"a":1}`},
		{"minimum", "{type: number, minimum: 5}", `5`, `4`},
		{"multipleOf", "{type: number, multipleOf: 3}", `6`, `5`},
		{"pattern", "{type: string, pattern: '^a+$'}", `"aa"`, `"ab"`},
		{"required", "{type: object, required: [a]}", `{"a":1}`, `{}`},
		{"type", "{type: integer}", `1`, `"x"`},
		{"uniqueItems", "{type: array, uniqueItems: true}", `[1,2]`, `[1,1]`},
	}
}

// TestOracleAssertingKeywordsKept verifies that every asserting keyword in keywordRules narrows
// validation as expected, so dropping one from keywordRules fails its negative case.
func TestOracleAssertingKeywordsKept(t *testing.T) {
	t.Parallel()
	checks := assertingKeywordChecks()
	gotKeys := make([]string, 0, len(checks))
	var wantKeys []string
	for _, c := range checks {
		gotKeys = append(gotKeys, c.key)
	}
	for key, rule := range keywordRules {
		if rule.class == classAsserting {
			wantKeys = append(wantKeys, key)
		}
	}
	slices.Sort(gotKeys)
	slices.Sort(wantKeys)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("asserting check keys = %v, want %v", gotKeys, wantKeys)
	}
	cases := make([]oracleCase, 0, len(checks)*2)
	for _, c := range checks {
		cases = append(cases,
			oracleCase{"positive " + c.key, c.schema, "{}", c.good, true},
			oracleCase{"negative " + c.key, c.schema, "{}", c.bad, false},
		)
	}
	runOracleCases(t, cases)
}

// TestOracleBoundConversion covers OpenAPI 3.0 boolean exclusive bounds, numeric JSON Schema
// bounds, zero-fraction float integer keywords, and orphan boolean bounds outside the domain.
func TestOracleBoundConversion(t *testing.T) {
	t.Parallel()
	runOracleCases(t, []oracleCase{
		{"negative exclusiveMinimum true rejects boundary", "{type: number, minimum: 0, exclusiveMinimum: true}", "{}", `0`, false},
		{"positive exclusiveMinimum true accepts above", "{type: number, minimum: 0, exclusiveMinimum: true}", "{}", `0.5`, true},
		{"positive exclusiveMinimum false keeps inclusive", "{type: number, minimum: 0, exclusiveMinimum: false}", "{}", `0`, true},
		{"negative exclusiveMinimum false enforces minimum", "{type: number, minimum: 0, exclusiveMinimum: false}", "{}", `-1`, false},
		{"negative exclusiveMaximum true rejects boundary", "{type: number, maximum: 9, exclusiveMaximum: true}", "{}", `9`, false},
		{"positive exclusiveMaximum true accepts below", "{type: number, maximum: 9, exclusiveMaximum: true}", "{}", `8.5`, true},
		{"positive exclusiveMaximum false keeps inclusive", "{type: number, maximum: 9, exclusiveMaximum: false}", "{}", `9`, true},
		{"negative numeric exclusiveMinimum rejects boundary", "{type: number, exclusiveMinimum: 0}", "{}", `0`, false},
		{"negative numeric exclusiveMaximum rejects boundary", "{type: number, exclusiveMaximum: 9}", "{}", `9`, false},
		{"positive zero fraction float integer keyword", "{type: string, minLength: 2.0}", "{}", `"ab"`, true},
		{"negative zero fraction float integer keyword enforced", "{type: string, minLength: 2.0}", "{}", `"a"`, false},
		{"positive dropped OpenAPI annotations", "{type: integer, example: x, externalDocs: 7, nullable: x, xml: 7, x-ext: 7}", "{}", `1`, true},
	})
	outside := []struct {
		name, response string
	}{
		{"exclusiveMinimum true without minimum", "{type: number, exclusiveMinimum: true}"},
		{"exclusiveMaximum true without maximum", "{type: number, exclusiveMaximum: true}"},
		{"fractional float on integer keyword", "{type: string, minLength: 2.5}"},
	}
	for _, tc := range outside {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := fmt.Sprintf(schemaDocument(tc.response, "{}"), "")
			if _, err := exampleSchema(spec); !errors.Is(err, errOutsideOracle) {
				t.Errorf("exampleSchema(%s) error = %v, want %v", tc.response, err, errOutsideOracle)
			}
		})
	}
}

// TestExampleOracleConversionInsideDomain checks that x- extensions, non-colliding root $defs, and
// known component references stay inside the oracle's domain and keep their schema constraints.
func TestExampleOracleConversionInsideDomain(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, response, schemas, good, bad string
	}{
		{
			"positive extension keyword skipped",
			"{type: string, x-foo: 1}", "{}",
			`"s"`, `7`,
		},
		{
			"positive root defs without collision",
			"{type: object, $defs: {mine: {type: string}}, properties: {a: {$ref: '#/components/schemas/A'}}}",
			"{A: {type: integer}}",
			`{"a":1}`, `{"a":"s"}`,
		},
		{
			"positive known component ref",
			"{$ref: '#/components/schemas/A'}", "{A: {type: integer}}",
			`1`, `"s"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := fmt.Sprintf(schemaDocument(tc.response, tc.schemas), "")
			resolved, err := exampleSchema(spec)
			if err != nil {
				t.Fatalf("exampleSchema(%s) error = %v, want nil", tc.response, err)
			}
			if err = validateExample(resolved, []byte(tc.good)); err != nil {
				t.Errorf("validateExample(%s) error = %v, want nil", tc.good, err)
			}
			if err = validateExample(resolved, []byte(tc.bad)); err == nil {
				t.Errorf("validateExample(%s) = nil, want error", tc.bad)
			}
		})
	}
}

// TestOracleDraft07Keywords checks that Draft-07 dependencies, tuple items, and additionalItems
// are refused while JSON Schema 2020-12 mapping and boolean items keep validating.
func TestOracleDraft07Keywords(t *testing.T) {
	t.Parallel()
	runOutsideOracleCases(t, []outsideSpecCase{
		{"negative dependencies property list", fmt.Sprintf(schemaDocument("{type: object, dependencies: {a: [b]}}", "{}"), "")},
		{"negative dependencies subschema", fmt.Sprintf(schemaDocument("{type: object, dependencies: {a: {required: [b]}}}", "{}"), "")},
		{"negative tuple items list", fmt.Sprintf(schemaDocument("{type: array, items: [{type: string}]}", "{}"), "")},
		{"negative additionalItems boolean", fmt.Sprintf(schemaDocument("{type: array, items: {type: string}, additionalItems: false}", "{}"), "")},
	})
	runOracleCases(t, []oracleCase{
		{"positive schema items valid element", "{type: array, items: {type: string}}", "{}", `["a"]`, true},
		{"negative schema items invalid element", "{type: array, items: {type: string}}", "{}", `[1]`, false},
		{"boundary false items empty array", "{type: array, items: false}", "{}", `[]`, true},
		{"negative false items non-empty array", "{type: array, items: false}", "{}", `[1]`, false},
	})
}

// patternSpec builds a sample document whose response is a string with the given pattern.
func patternSpec(pattern string) string {
	return fmt.Sprintf(schemaDocument("{type: string, pattern: '"+strings.ReplaceAll(pattern, "'", "''")+"'}", "{}"), "")
}

// TestOraclePatternDialect checks that patterns read the same by Go and ECMA-262 keep validating and
// that every other pattern falls outside the oracle's domain, as a property key too.
func TestOraclePatternDialect(t *testing.T) {
	t.Parallel()
	shared := []struct{ pattern, good, bad string }{
		{`^[a-z0-9_-]{2,4}$`, `"a-1"`, `"A-1"`},
		{`^\d+\.\d+$`, `"1.2"`, `"1x2"`},
		{`^(?:ab|c)*?\/$`, `"abc/"`, `"abd/"`},
		{`^[^-a]$`, `"\r"`, `"-"`},
		{`^[$.\-\]]\W$`, `"]\u00a0"`, `"]a"`},
		{`^(a|){0,2}[-]$`, `"aa-"`, `"aaa-"`},
	}
	for _, tc := range shared {
		t.Run("positive "+tc.pattern, func(t *testing.T) {
			t.Parallel()
			resolved, err := exampleSchema(patternSpec(tc.pattern))
			if err != nil {
				t.Fatalf("exampleSchema: %v", err)
			}
			if err = validateExample(resolved, []byte(tc.good)); err != nil {
				t.Errorf("validateExample(%s) = %v, want nil", tc.good, err)
			}
			if err = validateExample(resolved, []byte(tc.bad)); err == nil {
				t.Errorf("validateExample(%s) = nil, want error", tc.bad)
			}
		})
	}
	outside := []string{
		`^\s$`, `^\S$`, `^.$`, `\ba`, `\Aa`, `a\z`, `(?i)^a$`, `(?i:a)`, `(?P<n>a)`, `(?=a)`, `(a)\1`, `\101`, `\pL`, `\x41`,
		`[[:alpha:]]`, `[[:alpha:][b]`, `[]a]`, `[]a[b]`, `[^]`, `[\s]`, `[\w-a]`, `[+--]`, `^*`, `a{,2}`, `a{01}`, `a{`, `a}`, `a]`, `a**`,
		`\-`, `\Qa\E`, `a{1001}`, `(a`, "\u00e9",
	}
	cases := make([]outsideSpecCase, 0, len(outside)+1)
	for _, pattern := range outside {
		// The YAML text check refuses some of these before the pattern check reads them.
		if isSharedPattern(pattern) {
			t.Errorf("isSharedPattern(%s) = true, want false", pattern)
		}
		cases = append(cases, outsideSpecCase{"negative " + pattern, patternSpec(pattern)})
	}
	cases = append(cases, outsideSpecCase{
		"negative patternProperties key",
		fmt.Sprintf(schemaDocument(`{type: object, patternProperties: {'^\s$': {type: string}}}`, "{}"), ""),
	})
	runOutsideOracleCases(t, cases)
}

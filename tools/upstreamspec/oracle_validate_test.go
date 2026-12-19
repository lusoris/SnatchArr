// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// exactExampleNumbers checks that every JSON number token in example parses as a rational whose
// exact value fits in float64, returning errOutsideOracle otherwise.
func exactExampleNumbers(example []byte) error {
	dec := json.NewDecoder(bytes.NewReader(example))
	dec.UseNumber()
	for range len(example) + 1 {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decode example: %w", err)
		}
		num, isNum := tok.(json.Number)
		if !isNum {
			continue
		}
		var exact bool
		if r, ok := new(big.Rat).SetString(string(num)); ok {
			_, exact = r.Float64()
		}
		if !exact {
			return fmt.Errorf("example number %s: %w", num, errOutsideOracle)
		}
	}
	return errOutsideOracle
}

// oracleSchemaChildren lists subschemas that can apply to an instance without a reference.
func oracleSchemaChildren(s *jsonschema.Schema) []*jsonschema.Schema {
	children := []*jsonschema.Schema{
		s.Items, s.AdditionalItems, s.Contains, s.UnevaluatedItems,
		s.AdditionalProperties, s.PropertyNames, s.UnevaluatedProperties, s.Not, s.If, s.Then,
		s.Else, s.ContentSchema,
	}
	for _, group := range [][]*jsonschema.Schema{s.PrefixItems, s.ItemsArray, s.AllOf, s.AnyOf, s.OneOf} {
		children = append(children, group...)
	}
	for _, group := range []map[string]*jsonschema.Schema{
		s.DependencySchemas, s.Properties, s.PatternProperties, s.DependentSchemas,
	} {
		for _, child := range group {
			children = append(children, child)
		}
	}
	return children
}

// oracleRefTarget resolves a compiler-generated reference through the root definitions.
func oracleRefTarget(ref string, defs map[string]*jsonschema.Schema) (*jsonschema.Schema, error) {
	key, ok := strings.CutPrefix(ref, "#/$defs/")
	if !ok || defs[key] == nil {
		return nil, errOutsideOracle
	}
	return defs[key], nil
}

// oracleMultiples collects multipleOf once from each schema reachable through validation keywords
// or a reference to a root definition.
func oracleMultiples(root *jsonschema.Schema) ([]float64, error) {
	var multiples []float64
	seen := make(map[*jsonschema.Schema]bool)
	stack := []*jsonschema.Schema{root}
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if s == nil || seen[s] {
			continue
		}
		seen[s] = true
		if s.MultipleOf != nil {
			multiples = append(multiples, *s.MultipleOf)
		}
		stack = append(stack, oracleSchemaChildren(s)...)
		if s.Ref != "" {
			target, err := oracleRefTarget(s.Ref, root.Defs)
			if err != nil {
				return nil, err
			}
			stack = append(stack, target)
		}
	}
	return multiples, nil
}

// oracleNumbers collects float64 values without scheduling more than maxOracleNodes child nodes.
func oracleNumbers(instance any) ([]float64, error) {
	var numbers []float64
	stack := []any{instance}
	scheduled := 1
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch value := v.(type) {
		case float64:
			numbers = append(numbers, value)
		case []any:
			if len(value) > maxOracleNodes+1-scheduled {
				return nil, errOutsideOracle
			}
			scheduled += len(value)
			stack = append(stack, value...)
		case map[string]any:
			if len(value) > (maxOracleNodes+1-scheduled)/2 {
				return nil, errOutsideOracle
			}
			scheduled += 2 * len(value)
			for _, child := range value {
				stack = append(stack, child)
			}
		}
	}
	return numbers, nil
}

// exactOracleMultiples refuses rounded divisibility verdicts and more than maxOracleNodes pairs.
func exactOracleMultiples(root *jsonschema.Schema, instance any) error {
	multiples, err := oracleMultiples(root)
	if err != nil {
		return err
	}
	if len(multiples) == 0 {
		return nil
	}
	numbers, err := oracleNumbers(instance)
	if err != nil {
		return err
	}
	if len(numbers) > maxOracleNodes/len(multiples) {
		return errOutsideOracle
	}
	for _, x := range numbers {
		for _, m := range multiples {
			_, fraction := math.Modf(x / m)
			quotient := new(big.Rat).Quo(new(big.Rat).SetFloat64(x), new(big.Rat).SetFloat64(m))
			if (fraction == 0) != quotient.IsInt() {
				return errOutsideOracle
			}
		}
	}
	return nil
}

// oracleInstance gives each instance value and property name a stable identity for memoization.
// Children are expanded once, only when a schema visits this node.
type oracleInstance struct {
	value      any
	expanded   bool
	properties map[string]*oracleInstance
	names      map[string]*oracleInstance
	items      []*oracleInstance
}

// expand reserves immediate children before allocating their memoized values or property names.
func (n *oracleInstance) expand(remaining *int) error {
	if n.expanded {
		return nil
	}
	switch value := n.value.(type) {
	case map[string]any:
		if len(value) > *remaining/2 {
			return errOutsideOracle
		}
		*remaining -= 2 * len(value)
		n.properties = make(map[string]*oracleInstance, len(value))
		n.names = make(map[string]*oracleInstance, len(value))
		for key, child := range value {
			n.properties[key] = &oracleInstance{value: child}
			n.names[key] = &oracleInstance{value: key}
		}
	case []any:
		if len(value) > *remaining {
			return errOutsideOracle
		}
		*remaining -= len(value)
		n.items = make([]*oracleInstance, len(value))
		for i, child := range value {
			n.items[i] = &oracleInstance{value: child}
		}
	}
	n.expanded = true
	return nil
}

// oracleVisit identifies a schema application to one instance node, including string property names.
type oracleVisit struct {
	schema   *jsonschema.Schema
	instance *oracleInstance
}

// oracleVisitFrame retains child visits until their memoized counts can be summed on exit.
type oracleVisitFrame struct {
	visit    oracleVisit
	children []oracleVisit
	exit     bool
}

// pushOracleVisitFrames schedules the children above their parent's exit frame.
func pushOracleVisitFrames(stack []oracleVisitFrame, parent oracleVisit, children []oracleVisit) []oracleVisitFrame {
	stack = append(stack, oracleVisitFrame{visit: parent, children: children, exit: true})
	for _, child := range children {
		stack = append(stack, oracleVisitFrame{visit: child})
	}
	return stack
}

// appendOracleVisits appends the non-nil schema applications at a single instance node.
func appendOracleVisits(dst []oracleVisit, instance *oracleInstance, schemas ...*jsonschema.Schema) []oracleVisit {
	for _, schema := range schemas {
		if schema != nil {
			dst = append(dst, oracleVisit{schema, instance})
		}
	}
	return dst
}

// oraclePropertyVisits charges the entire property fan-out before appending any visits.
// It counts patterns and additional/unevaluated properties at every key and visits property names
// as string instances.
func oraclePropertyVisits(dst []oracleVisit, s *jsonschema.Schema, n *oracleInstance, remaining int) ([]oracleVisit, error) {
	if !oraclePropertyVisitsFit(s, n, remaining) {
		return dst, errOutsideOracle
	}
	for key, child := range n.properties {
		dst = appendOracleVisits(dst, child, s.Properties[key], s.AdditionalProperties, s.UnevaluatedProperties)
		dst = appendOracleVisits(dst, n.names[key], s.PropertyNames)
		for _, pattern := range s.PatternProperties {
			dst = appendOracleVisits(dst, child, pattern)
		}
	}
	return dst, nil
}

// oraclePropertyVisitsFit checks the fixed visits per key plus the named property visits.
func oraclePropertyVisitsFit(s *jsonschema.Schema, n *oracleInstance, remaining int) bool {
	fixed := 0
	for _, schema := range []*jsonschema.Schema{s.AdditionalProperties, s.UnevaluatedProperties, s.PropertyNames} {
		if schema != nil {
			fixed++
		}
	}
	for _, pattern := range s.PatternProperties {
		if pattern != nil {
			fixed++
		}
	}
	if fixed > 0 && len(n.properties) > remaining/fixed {
		return false
	}
	remaining -= len(n.properties) * fixed
	for key := range n.properties {
		if s.Properties[key] != nil {
			remaining--
		}
	}
	return remaining >= 0
}

// oracleItemVisits checks the full item fan-out before appending schema visits.
func oracleItemVisits(dst []oracleVisit, s *jsonschema.Schema, n *oracleInstance, remaining int) ([]oracleVisit, error) {
	fixed := 0
	for _, schema := range []*jsonschema.Schema{s.Items, s.Contains, s.UnevaluatedItems} {
		if schema != nil {
			fixed++
		}
	}
	if fixed > 0 && len(n.items) > remaining/fixed {
		return dst, errOutsideOracle
	}
	remaining -= fixed * len(n.items)
	for _, schema := range s.PrefixItems[:min(len(s.PrefixItems), len(n.items))] {
		if schema != nil {
			remaining--
		}
	}
	if remaining < 0 {
		return dst, errOutsideOracle
	}
	for i, child := range n.items {
		dst = appendOracleVisits(dst, child, s.Items, s.Contains, s.UnevaluatedItems)
		if i < len(s.PrefixItems) {
			dst = appendOracleVisits(dst, child, s.PrefixItems[i])
		}
	}
	return dst, nil
}

// oracleInPlaceVisits counts all same-instance branches before allocating their visit list.
func oracleInPlaceVisits(s *jsonschema.Schema, n *oracleInstance, defs map[string]*jsonschema.Schema, remaining int) ([]oracleVisit, error) {
	groups := [][]*jsonschema.Schema{{s.Not, s.If, s.Then, s.Else}, s.AllOf, s.AnyOf, s.OneOf}
	if s.Ref != "" {
		target, err := oracleRefTarget(s.Ref, defs)
		if err != nil {
			return nil, err
		}
		groups = append(groups, []*jsonschema.Schema{target})
	}
	count := 0
	for _, group := range groups {
		for _, child := range group {
			if child != nil {
				count++
				if count > remaining {
					return nil, errOutsideOracle
				}
			}
		}
	}
	for _, child := range s.DependentSchemas {
		if child != nil {
			count++
			if count > remaining {
				return nil, errOutsideOracle
			}
		}
	}
	children := make([]oracleVisit, 0, count)
	for _, group := range groups {
		children = appendOracleVisits(children, n, group...)
	}
	for _, child := range s.DependentSchemas {
		children = appendOracleVisits(children, n, child)
	}
	return children, nil
}

// oracleVisitChildren bounds schema applications and instance expansion under shared allowances.
func oracleVisitChildren(v oracleVisit, defs map[string]*jsonschema.Schema, remaining int, nodes *int) ([]oracleVisit, error) {
	s, n := v.schema, v.instance
	children, err := oracleInPlaceVisits(s, n, defs, remaining)
	if err != nil {
		return nil, err
	}
	if err := n.expand(nodes); err != nil {
		return nil, err
	}
	if len(n.properties) > 0 {
		return oraclePropertyVisits(children, s, n, remaining-len(children))
	}
	return oracleItemVisits(children, s, n, remaining-len(children))
}

// sumOracleVisits adds completed child counts, saturating at budget + 1 before addition overflows.
func sumOracleVisits(children []oracleVisit, memo map[oracleVisit]int, budget int) int {
	total := 1
	for _, child := range children {
		if memo[child] > budget-total {
			return budget + 1
		}
		total += memo[child]
	}
	return total
}

// countOracleVisits memoizes (schema, instance) visit counts with an explicit postorder stack.
// An active pair is an in-place cycle; descending recursion uses a distinct instance node.
// Entry frames are charged before pushing. Counts saturate at budget + 1; cycles, unknown
// references and excess visits refuse validation.
func countOracleVisits(root *jsonschema.Schema, instance any, budget int) (int, error) {
	if budget < 1 {
		return budget + 1, errOutsideOracle
	}
	first := oracleVisit{root, &oracleInstance{value: instance}}
	memo, active := make(map[oracleVisit]int), make(map[oracleVisit]bool)
	stack := []oracleVisitFrame{{visit: first}}
	pushed := 1
	nodes := maxOracleNodes
	for len(stack) > 0 {
		frame := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if frame.exit {
			count := sumOracleVisits(frame.children, memo, budget)
			if count > budget {
				return count, errOutsideOracle
			}
			memo[frame.visit] = count
			delete(active, frame.visit)
			continue
		}
		if _, ok := memo[frame.visit]; ok {
			continue
		}
		if active[frame.visit] {
			return 0, errOutsideOracle
		}
		children, err := oracleVisitChildren(frame.visit, root.Defs, budget-pushed, &nodes)
		if err != nil {
			return 0, err
		}
		if len(children) > budget-pushed {
			return budget + 1, errOutsideOracle
		}
		pushed += len(children)
		active[frame.visit] = true
		stack = pushOracleVisitFrames(stack, frame.visit, children)
	}
	return memo[first], nil
}

// validateExample checks example against resolved, refusing oversized input or inexact numbers,
// rounded multipleOf verdicts that disagree with exact divisibility, and more than maxOracleNodes
// number/divisor pairs with errOutsideOracle. decodeSpec applies the same exact-number domain to
// the schema, keeping equal values equal and distinct values distinct. Validation also refuses
// in-place cycles, unknown references and visit counts above maxOracleVisits.
func validateExample(resolved *jsonschema.Resolved, example []byte) error {
	if len(example) > maxOracleBytes {
		return errOutsideOracle
	}
	if err := exactExampleNumbers(example); err != nil {
		return err
	}
	var instance any
	if err := json.Unmarshal(example, &instance); err != nil {
		return fmt.Errorf("decode example: %w", err)
	}
	if err := exactOracleMultiples(resolved.Schema(), instance); err != nil {
		return err
	}
	if _, err := countOracleVisits(resolved.Schema(), instance, maxOracleVisits); err != nil {
		return err
	}
	if err := resolved.Validate(instance); err != nil {
		return fmt.Errorf("validate: %w", err)
	}
	return nil
}

// TestExampleOracleMultipleOfExactness checks floating-point divisibility against exact arithmetic.
func TestExampleOracleMultipleOfExactness(t *testing.T) {
	t.Parallel()
	checkOracleMultiplePairs(t)
	cases := []struct {
		name, schema, example, schemas string
		outside, valid, build          bool
	}{
		{"negative oneOf branch undecidable at 2^55", "{oneOf: [{enum: [36028797018963968]}, {multipleOf: 3}]}", "36028797018963968", "", true, false, true},
		{"negative plain multipleOf undecidable at 2^54", "{type: integer, multipleOf: 3}", "18014398509481984", "", true, false, false},
		{"boundary 2^53 decided by both", "{type: integer, multipleOf: 3}", "9007199254740992", "", false, false, false},
		{"positive control 6", "{type: number, multipleOf: 3}", "6", "", false, true, false},
		{"negative control 5", "{type: number, multipleOf: 3}", "5", "", false, false, false},
		{
			"negative unused definition divisor reaches validation",
			"{oneOf: [{enum: [36028797018963968]}, {type: integer, $defs: {unused: {multipleOf: 3}}}]}",
			"36028797018963968", "", false, false, true,
		},
		{
			"negative referenced divisor still refuses",
			"{oneOf: [{enum: [36028797018963968]}, {$ref: '#/components/schemas/D'}]}",
			"36028797018963968", "{D: {type: integer, multipleOf: 3}}", true, false, false,
		},
	}
	for _, tc := range cases {
		if tc.schemas == "" {
			tc.schemas = "{}"
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := fmt.Sprintf(schemaDocument(tc.schema, tc.schemas), "")
			resolved, err := exampleSchema(spec)
			if err != nil {
				t.Fatalf("exampleSchema: %v", err)
			}
			if tc.build {
				if got := string(buildGETXExample(t, spec)); got != tc.example {
					t.Fatalf("builder example = %s, want %s", got, tc.example)
				}
			}
			err = validateExample(resolved, []byte(tc.example))
			if errors.Is(err, errOutsideOracle) != tc.outside || (err == nil) != tc.valid {
				t.Errorf("validateExample = %v, want outside=%t valid=%t", err, tc.outside, tc.valid)
			}
		})
	}
}

// oracleFanoutChain builds fifteen anyOf levels, sharing the next component across alternatives.
func oracleFanoutChain(width int) string {
	parts := make([]string, 0, 16)
	for i := range 15 {
		ref := "{$ref: '#/components/schemas/C" + strconv.Itoa(i+1) + "'}"
		parts = append(parts, fmt.Sprintf("C%d: {anyOf: [%s]}", i, strings.Join(slices.Repeat([]string{ref}, width), ", ")))
	}
	parts = append(parts, "C15: {type: integer}")
	return fmt.Sprintf(schemaDocument("{$ref: '#/components/schemas/C0'}", "{"+strings.Join(parts, ", ")+"}"), "")
}

// TestExampleOracleValidationBudget checks shared-reference fan-out and exact visit boundaries.
func TestExampleOracleValidationBudget(t *testing.T) {
	t.Parallel()
	checkOracleVisitCases(t)
	for _, tc := range []struct {
		name  string
		width int
		want  error
	}{
		{"negative anyOf fan-out chain past the visit budget", 4, errOutsideOracle},
		{"positive single-alternative chain validates", 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolved, err := exampleSchema(oracleFanoutChain(tc.width))
			if err != nil {
				t.Fatalf("exampleSchema: %v", err)
			}
			if err := validateExample(resolved, []byte("1")); !errors.Is(err, tc.want) {
				t.Errorf("validateExample = %v, want %v", err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		budget int
		want   error
	}{
		{"boundary count at the budget passes", 4, nil},
		{"boundary count past the budget refuses before allocation", 3, errOutsideOracle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// One root plus three integer alternatives makes exactly four visits.
			spec := fmt.Sprintf(schemaDocument("{anyOf: [{type: integer}, {type: integer}, {type: integer}]}", "{}"), "")
			resolved, err := exampleSchema(spec)
			if err != nil {
				t.Fatalf("exampleSchema: %v", err)
			}
			count, err := countOracleVisits(resolved.Schema(), float64(1), tc.budget)
			wantCount := 4
			if tc.want != nil {
				wantCount = 0
			}
			if count != wantCount || !errors.Is(err, tc.want) {
				t.Errorf("countOracleVisits = (%d, %v), want (%d, %v)", count, err, wantCount, tc.want)
			}
		})
	}
}

// TestExampleOracleVisitAllocation checks that property products fit before visits are appended.
func TestExampleOracleVisitAllocation(t *testing.T) {
	t.Parallel()
	t.Run("negative property-pattern product refused before append", func(t *testing.T) {
		t.Parallel()
		schema, instance := oraclePatternProduct(t, 3000, 3000)
		visits, err := oraclePropertyVisits(nil, schema, instance, maxOracleVisits)
		if !errors.Is(err, errOutsideOracle) || len(visits) != 0 || cap(visits) != 0 {
			t.Errorf("property visits = (len %d, cap %d, %v), want (0, 0, %v)", len(visits), cap(visits), err, errOutsideOracle)
		}
	})
	t.Run("negative countOracleVisits refuses the product", func(t *testing.T) {
		t.Parallel()
		schema, instance := oraclePatternProduct(t, 3000, 3000)
		root := &jsonschema.Schema{AnyOf: []*jsonschema.Schema{schema}}
		if _, err := countOracleVisits(root, instance.value, maxOracleVisits); !errors.Is(err, errOutsideOracle) {
			t.Errorf("countOracleVisits: %v, want %v", err, errOutsideOracle)
		}
	})
	t.Run("boundary product at the allowance passes", func(t *testing.T) {
		t.Parallel()
		// Three properties times two patterns require six visits.
		schema, instance := oraclePatternProduct(t, 3, 2)
		visits, err := oraclePropertyVisits(nil, schema, instance, 6)
		if err != nil || len(visits) != 6 {
			t.Errorf("property visits = (len %d, %v), want (6, nil)", len(visits), err)
		}
		visits, err = oraclePropertyVisits(nil, schema, instance, 5)
		if !errors.Is(err, errOutsideOracle) || len(visits) != 0 {
			t.Errorf("property visits = (len %d, %v), want (0, %v)", len(visits), err, errOutsideOracle)
		}
	})
}

// TestOracleInstanceNodeBudget refuses children before traversal or expansion exceeds the allowance.
func TestOracleInstanceNodeBudget(t *testing.T) {
	t.Parallel()
	multiple := float64(1)
	array := slices.Repeat([]any{nil}, maxOracleNodes+1)
	if err := exactOracleMultiples(&jsonschema.Schema{MultipleOf: &multiple}, array); !errors.Is(err, errOutsideOracle) {
		t.Errorf("exactOracleMultiples oversized array = %v, want %v", err, errOutsideOracle)
	}
	if _, err := countOracleVisits(&jsonschema.Schema{}, array, maxOracleVisits); !errors.Is(err, errOutsideOracle) {
		t.Errorf("countOracleVisits oversized array = %v, want %v", err, errOutsideOracle)
	}
	object := make(map[string]any, maxOracleNodes/2+1)
	for i := range maxOracleNodes/2 + 1 {
		object[strconv.Itoa(i)] = nil
	}
	if _, err := countOracleVisits(&jsonschema.Schema{}, object, maxOracleVisits); !errors.Is(err, errOutsideOracle) {
		t.Errorf("countOracleVisits oversized object = %v, want %v", err, errOutsideOracle)
	}
	if err := validateExample(&jsonschema.Resolved{}, []byte(strings.Repeat(" ", maxOracleBytes+1))); !errors.Is(err, errOutsideOracle) {
		t.Errorf("validateExample oversized bytes = %v, want %v", err, errOutsideOracle)
	}
}

// TestOracleBranchVisitAllocation checks visit fan-out before any child list is allocated.
func TestOracleBranchVisitAllocation(t *testing.T) {
	t.Parallel()
	child := &jsonschema.Schema{}
	instance := &oracleInstance{value: slices.Repeat([]any{nil}, 100)}
	remaining := maxOracleNodes
	if err := instance.expand(&remaining); err != nil {
		t.Fatalf("expand instance: %v", err)
	}
	schema := &jsonschema.Schema{Items: child}
	visits, err := oracleItemVisits(nil, schema, instance, 99)
	if !errors.Is(err, errOutsideOracle) || len(visits) != 0 || cap(visits) != 0 {
		t.Errorf("item visits below allowance = (len %d, cap %d, %v)", len(visits), cap(visits), err)
	}
	visits, err = oracleItemVisits(nil, schema, instance, 100)
	if err != nil || len(visits) != 100 {
		t.Errorf("item visits at allowance = (len %d, %v), want (100, nil)", len(visits), err)
	}
	schema = &jsonschema.Schema{AnyOf: slices.Repeat([]*jsonschema.Schema{child}, 100)}
	visits, err = oracleInPlaceVisits(schema, instance, nil, 99)
	if !errors.Is(err, errOutsideOracle) || len(visits) != 0 || cap(visits) != 0 {
		t.Errorf("branch visits below allowance = (len %d, cap %d, %v)", len(visits), cap(visits), err)
	}
}

// oraclePatternProduct builds a decoded patternProperties schema and an expanded object instance.
func oraclePatternProduct(t *testing.T, properties, patterns int) (*jsonschema.Schema, *oracleInstance) {
	t.Helper()
	entries := make([]string, patterns)
	for i := range entries {
		entries[i] = fmt.Sprintf(`"^p%d$":{}`, i)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal([]byte(`{"patternProperties":{`+strings.Join(entries, ",")+`}}`), &schema); err != nil {
		t.Fatalf("decode patternProperties: %v", err)
	}
	object := make(map[string]any, properties)
	for i := range properties {
		object["p"+strconv.Itoa(i)] = nil
	}
	instance := &oracleInstance{value: object}
	remaining := maxOracleNodes
	if err := instance.expand(&remaining); err != nil {
		t.Fatalf("expand instance: %v", err)
	}
	return &schema, instance
}

// checkOracleMultiplePairs checks the number/divisor product on both sides of maxOracleNodes.
func checkOracleMultiplePairs(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		pairs int
		want  error
	}{
		{"boundary multipleOf pairs at the bound", maxOracleNodes, nil},
		{"negative multipleOf pairs past the bound", maxOracleNodes + 1, errOutsideOracle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			multiple := float64(3)
			root := &jsonschema.Schema{MultipleOf: &multiple}
			instance := slices.Repeat([]any{float64(6)}, tc.pairs)
			if err := exactOracleMultiples(root, instance); !errors.Is(err, tc.want) {
				t.Errorf("exactOracleMultiples = %v, want %v", err, tc.want)
			}
		})
	}
}

// checkOracleVisitCases covers in-place keywords, descending keywords, references and cycles.
func checkOracleVisitCases(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name, schema, instance string
		count                  int
		want                   error
	}{
		{"positive all in-place keywords counted", `{"allOf":[{},{}],"anyOf":[{},{}],"oneOf":[{},{}],"not":{},"if":{},"then":{},"else":{},"dependentSchemas":{"a":{}}}`, `{"a":1}`, 12, nil},
		{"positive object keywords and string names counted", `{"properties":{"a":{},"absent":{}},"patternProperties":{"x":{},"y":{}},"additionalProperties":{},"unevaluatedProperties":{},"propertyNames":{"properties":{"x":{}}}}`, `{"a":{"x":1},"b":2}`, 12, nil},
		{"positive array keywords and prefix indices counted", `{"prefixItems":[{},{},{}],"items":{},"contains":{},"unevaluatedItems":{}}`, `[1,2]`, 9, nil},
		{"positive descending reference cycle terminates", `{"$ref":"#/$defs/A","$defs":{"A":{"properties":{"next":{"$ref":"#/$defs/A"}}}}}`, `{"next":{"next":null}}`, 6, nil},
		{"negative in-place reference cycle", `{"$ref":"#/$defs/A","$defs":{"A":{"$ref":"#/$defs/A"}}}`, `1`, 0, errOutsideOracle},
		{"negative reference outside defs", `{"$ref":"#/else/A"}`, `1`, 0, errOutsideOracle},
		{"negative missing reference target", `{"$ref":"#/$defs/absent"}`, `1`, 0, errOutsideOracle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var root jsonschema.Schema
			if err := json.Unmarshal([]byte(tc.schema), &root); err != nil {
				t.Fatalf("decode schema: %v", err)
			}
			var instance any
			if err := json.Unmarshal([]byte(tc.instance), &instance); err != nil {
				t.Fatalf("decode instance: %v", err)
			}
			count, err := countOracleVisits(&root, instance, maxOracleVisits)
			if count != tc.count || !errors.Is(err, tc.want) {
				t.Errorf("countOracleVisits = (%d, %v), want (%d, %v)", count, err, tc.count, tc.want)
			}
		})
	}
}

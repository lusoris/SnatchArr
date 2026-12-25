// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// yamlStep is one YAML node waiting on the explicit decode stack to store its Go value.
type yamlStep struct {
	node *yaml.Node
	put  func(any)
}

// maxOracleBytes bounds YAML and JSON source allocation before their parsers build value trees.
const maxOracleBytes = 1 << 20

// decodeSpec parses spec into a yaml.Node and converts the document mapping with decodeYAMLNode.
func decodeSpec(spec string) (map[string]any, error) {
	if len(spec) > maxOracleBytes {
		return nil, errOutsideOracle
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(spec), &doc); err != nil {
		return nil, fmt.Errorf("decode spec: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, errNoSchema
	}
	root, err := decodeYAMLNode(doc.Content[0])
	if err != nil {
		return nil, err
	}
	mapping, ok := root.(map[string]any)
	if !ok {
		return nil, errNoSchema
	}
	return mapping, nil
}

// yamlDecoder converts a yaml.Node tree without recursion. scheduled counts every node reserved
// before it is pushed or allocated, so the explicit stack and every slice and map it builds stay
// within maxOracleNodes, even for a cyclic alias such as &loop [*loop, *loop].
type yamlDecoder struct {
	scheduled int
}

// reserve claims n more nodes against maxOracleNodes before they are pushed or allocated.
func (d *yamlDecoder) reserve(n int) error {
	if n > maxOracleNodes-d.scheduled {
		return errOutsideOracle
	}
	d.scheduled += n
	return nil
}

// decodeYAMLNode converts a YAML subtree without recursion within the yamlDecoder budget.
func decodeYAMLNode(root *yaml.Node) (any, error) {
	return new(yamlDecoder).decode(root)
}

// decode reserves root and runs the explicit stack loop; every pushed step was reserved, so the
// loop pops at most maxOracleNodes steps.
func (d *yamlDecoder) decode(root *yaml.Node) (any, error) {
	if err := d.reserve(1); err != nil {
		return nil, err
	}
	var out any
	stack := []yamlStep{{node: root, put: func(v any) { out = v }}}
	for len(stack) > 0 {
		step := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		next, err := d.expand(step)
		if err != nil {
			return nil, err
		}
		stack = append(stack, next...)
	}
	return out, nil
}

// expand converts one YAML node and returns the child steps to push onto the stack.
func (d *yamlDecoder) expand(step yamlStep) ([]yamlStep, error) {
	n := step.node
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) != 1 {
			return nil, errOutsideOracle
		}
		return d.expandSingle(n.Content[0], step.put)
	case yaml.AliasNode:
		if n.Alias == nil {
			return nil, errOutsideOracle
		}
		return d.expandSingle(n.Alias, step.put)
	case yaml.ScalarNode:
		return nil, decodeYAMLScalar(n, step.put)
	case yaml.SequenceNode:
		return d.expandSequence(n, step.put)
	case yaml.MappingNode:
		return d.expandMapping(n, step.put)
	default:
		return nil, errOutsideOracle
	}
}

// expandSingle reserves one target node and returns it as the sole child step.
func (d *yamlDecoder) expandSingle(target *yaml.Node, put func(any)) ([]yamlStep, error) {
	if err := d.reserve(1); err != nil {
		return nil, err
	}
	return []yamlStep{{node: target, put: put}}, nil
}

// jsonNumber matches the JSON number spellings, which YAML 1.2 and yaml.v3 read as the same value.
// They differ on others: yaml.v3 reads 010 as 8 and 1_000 as a number, YAML 1.2 as 10 and a string.
var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)

// decodeYAMLScalar decodes a YAML scalar node into any. It accepts only null, booleans, strings and
// numbers in a JSON spelling whose exact value float64 holds. Everything else, such as an unquoted
// date that yaml.v3 turns into a timestamp, returns errOutsideOracle.
func decodeYAMLScalar(n *yaml.Node, put func(any)) error {
	var val any
	if err := n.Decode(&val); err != nil {
		return fmt.Errorf("decode scalar: %w: %w", errOutsideOracle, err)
	}
	if !jsonYAMLScalar(n, val) {
		return errOutsideOracle
	}
	put(val)
	return nil
}

// jsonYAMLScalar reports whether a decoded scalar has a JSON type and a tag and spelling that
// YAML 1.2 and yaml.v3 read alike.
func jsonYAMLScalar(n *yaml.Node, val any) bool {
	switch val.(type) {
	case nil:
		return n.ShortTag() == "!!null"
	case bool:
		return n.ShortTag() == "!!bool"
	case string:
		return n.ShortTag() == "!!str"
	case int, int64, uint64, float64:
		return jsonNumber.MatchString(n.Value) && exactYAMLNumber(n, val)
	default:
		return false
	}
}

// exactYAMLNumber reports whether a YAML number passes: only when float64, the form jsonschema-go
// decodes enum, const and bound values into, holds its exact value, so two distinct numbers never
// compare equal inside the oracle.
func exactYAMLNumber(n *yaml.Node, val any) bool {
	var r *big.Rat
	switch v := val.(type) {
	case int:
		r = new(big.Rat).SetInt64(int64(v))
	case int64:
		r = new(big.Rat).SetInt64(v)
	case uint64:
		r = new(big.Rat).SetInt(new(big.Int).SetUint64(v))
	case float64:
		parsed, ok := new(big.Rat).SetString(n.Value)
		if !ok {
			return false
		}
		f, exact := parsed.Float64()
		return exact && f == v
	default:
		return false
	}
	_, exact := r.Float64()
	return exact
}

// expandSequence reserves n's elements, allocates its slice, and schedules elements in forward order.
func (d *yamlDecoder) expandSequence(n *yaml.Node, put func(any)) ([]yamlStep, error) {
	if err := d.reserve(len(n.Content)); err != nil {
		return nil, err
	}
	seq := make([]any, len(n.Content))
	put(seq)
	steps := make([]yamlStep, 0, len(n.Content))
	for i, child := range slices.Backward(n.Content) {
		idx := i
		steps = append(steps, yamlStep{
			node: child,
			put:  func(v any) { seq[idx] = v },
		})
	}
	return steps, nil
}

// yamlKey is a decoded mapping key; null marks a plain null key, which yaml.v3 drops.
type yamlKey struct {
	name string
	null bool
}

// decodeYAMLKey decodes a scalar key via yaml.Node.Decode and rejects merge, non-scalar and explicitly
// null-tagged keys, and keys whose decoded spelling differs from Value.
func decodeYAMLKey(n *yaml.Node) (yamlKey, error) {
	if n.Kind != yaml.ScalarNode || isMergeKey(n) {
		return yamlKey{}, errOutsideOracle
	}
	if n.ShortTag() == "!!null" {
		// yaml.v3 decode.go drops plain null keys from map[string]T, but the builder
		// reads explicitly tagged schema keyword names from Value, so refuse those.
		if n.Style&yaml.TaggedStyle != 0 {
			return yamlKey{}, errOutsideOracle
		}
		return yamlKey{null: true}, nil
	}
	var name string
	if err := n.Decode(&name); err != nil {
		return yamlKey{}, fmt.Errorf("decode key: %w: %w", errOutsideOracle, err)
	}
	// The builder reads keyword names from Value; yaml.v3 decodes a !!binary key from base64.
	if name != n.Value {
		return yamlKey{}, errOutsideOracle
	}
	return yamlKey{name: name}, nil
}

// expandMapping reserves keys and values, drops plain null keys, and rejects repeated keys, which are
// invalid YAML and would let the last value win.
func (d *yamlDecoder) expandMapping(n *yaml.Node, put func(any)) ([]yamlStep, error) {
	if err := d.reserve(len(n.Content)); err != nil {
		return nil, err
	}
	pairs := len(n.Content) / 2
	type entry struct {
		key string
		val *yaml.Node
	}
	entries := make([]entry, 0, pairs)
	seen := make(map[yamlKey]bool, pairs)
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, err := decodeYAMLKey(n.Content[i])
		if err != nil {
			return nil, err
		}
		if seen[key] {
			return nil, errOutsideOracle
		}
		seen[key] = true
		if !key.null {
			entries = append(entries, entry{key: key.name, val: n.Content[i+1]})
		}
	}
	out := make(map[string]any, len(entries))
	put(out)
	steps := make([]yamlStep, 0, len(entries))
	for _, e := range slices.Backward(entries) {
		steps = append(steps, yamlStep{
			node: e.val,
			put:  func(v any) { out[e.key] = v },
		})
	}
	return steps, nil
}

// isMergeKey reports whether n is a YAML merge key (<<), matching gopkg.in/yaml.v3 isMerge.
func isMergeKey(n *yaml.Node) bool {
	return n.Value == "<<" && (n.Tag == "" || n.Tag == "!" || n.ShortTag() == "!!merge")
}

// decodeRootYAML parses src with yaml.Unmarshal and runs decodeYAMLNode on the document content node.
func decodeRootYAML(t *testing.T, src string) error {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	if len(doc.Content) != 1 {
		t.Fatalf("doc.Content len = %d, want 1", len(doc.Content))
	}
	_, err := decodeYAMLNode(doc.Content[0])
	return err
}

// yamlMappingOfPairs builds a flow YAML mapping with count scalar key-value pairs k0: 0, k1: 0, ...
func yamlMappingOfPairs(count int) string {
	parts := make([]string, 0, count)
	for i := range count {
		parts = append(parts, "k"+strconv.Itoa(i)+": 0")
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// TestYAMLDecoderBudget checks exact reservation boundaries and cyclic alias bounds in yamlDecoder.
func TestYAMLDecoderBudget(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		src     string
		wantErr error
	}{
		{"boundary flat sequence at the budget", "[" + strings.Join(slices.Repeat([]string{"0"}, maxOracleNodes-1), ", ") + "]", nil},
		{"negative flat sequence past the budget", "[" + strings.Join(slices.Repeat([]string{"0"}, maxOracleNodes), ", ") + "]", errOutsideOracle},
		{"boundary largest mapping inside the budget", yamlMappingOfPairs(8191), nil},
		{"negative mapping past the budget", yamlMappingOfPairs(8192), errOutsideOracle},
		{"boundary aliases at the budget", "[&s x" + strings.Repeat(", *s", 8191) + "]", nil},
		{"negative aliases past the budget", "[&s x" + strings.Repeat(", *s", 8192) + "]", errOutsideOracle},
		{"negative cyclic alias fan-out", "&loop [" + strings.Join(slices.Repeat([]string{"*loop"}, 4096), ", ") + "]", errOutsideOracle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := decodeRootYAML(t, tc.src); !errors.Is(err, tc.wantErr) {
				t.Errorf("decodeYAMLNode error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestOracleYAMLInputBytes refuses oversized source before YAML parsing.
func TestOracleYAMLInputBytes(t *testing.T) {
	t.Parallel()
	if _, err := decodeSpec(strings.Repeat("x", maxOracleBytes+1)); !errors.Is(err, errOutsideOracle) {
		t.Errorf("decodeSpec oversized source = %v, want %v", err, errOutsideOracle)
	}
	spec := fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")
	if _, err := decodeSpec(spec + strings.Repeat(" ", maxOracleBytes-len(spec))); err != nil {
		t.Errorf("decodeSpec at byte boundary = %v, want nil", err)
	}
}

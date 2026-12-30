// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// yamlStep is one YAML node waiting on the explicit decode stack to store its Go value.
type yamlStep struct {
	node *yaml.Node
	put  func(any)
}

// maxOracleBytes bounds YAML and JSON source allocation before their parsers build value trees.
const maxOracleBytes = 1 << 20

// readableBang matches each "!" that both YAML versions read alike: inside a word, or at the start of
// a named tag such as !!int, which the node keeps. Any other "!" can be the non-specific tag. It makes
// a string of ! 12 in YAML 1.2, but yaml.v3 reads the number 12 and keeps no trace of the tag.
var readableBang = regexp.MustCompile(`[A-Za-z0-9]!|!!?[A-Za-z]`)

// gluedMark matches punctuation of flow collections that lacks the space YAML 1.2 asks for. yaml.v3
// reads [?a] and [!!str :a] as mappings and [a:] as a string, YAML 1.2 the other way round. It also
// accepts a lone - entry and {#x, which are invalid in YAML 1.2, and ends the anchor &a:b before the colon.
var gluedMark = regexp.MustCompile(
	`(?:^|[\s\[{,:])[?:]\S|[\s,]-[,\[\]{}]|:[,\]}]|[^"'\s]:[\[{]|[\[\]{},:]#|[&*][\w-]+[:?%@\x60]`)

// lineBreaks11 are the characters that yaml.v3 treats as line breaks or skips and YAML 1.2 does not.
const lineBreaks11 = "\u0085\u2028\u2029\ufeff"

// isSharedYAMLText reports whether the source has only characters that both YAML versions read alike.
func isSharedYAMLText(spec string) bool {
	return utf8.ValidString(spec) && !strings.ContainsAny(spec, lineBreaks11) && !gluedMark.MatchString(spec) &&
		!strings.Contains(readableBang.ReplaceAllString(spec, ""), "!")
}

// decodeSpec parses spec into a yaml.Node and converts the document mapping with decodeYAMLNode.
func decodeSpec(spec string) (map[string]any, error) {
	if len(spec) > maxOracleBytes || !isSharedYAMLText(spec) {
		return nil, errOutsideOracle
	}
	var doc, rest yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(spec))
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode spec: %w", err)
	}
	if err := dec.Decode(&rest); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("decode spec: text after the first document: %w", errOutsideOracle)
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
		if n.ShortTag() != "!!seq" {
			return nil, errOutsideOracle
		}
		return d.expandSequence(n, step.put)
	case yaml.MappingNode:
		if n.ShortTag() != "!!map" {
			return nil, errOutsideOracle
		}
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

// coreNumber matches the numbers of the YAML 1.2 core schema. yaml.v3 reads some of them, such as
// 1e400, as strings.
var coreNumber = regexp.MustCompile(
	`^([-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?|0o[0-7]+|0x[0-9a-fA-F]+)$`)

// isSharedString reports whether both YAML versions read n as a string.
func isSharedString(n *yaml.Node) bool {
	return n.ShortTag() == "!!str" && (n.Style != 0 || !coreNumber.MatchString(n.Value))
}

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
		return isSharedString(n)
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

// decodeYAMLKey returns the name of a mapping key. JSON names are strings, so it accepts a string or
// an integer in decimal spelling, such as an unquoted 200. Any other key, for example null, a
// merge key, a boolean or 010, has no single reading as a name and returns errOutsideOracle.
func decodeYAMLKey(n *yaml.Node) (string, error) {
	if n.Kind != yaml.ScalarNode {
		return "", errOutsideOracle
	}
	if isSharedString(n) {
		return n.Value, nil
	}
	if n.ShortTag() == "!!int" {
		if num, err := strconv.Atoi(n.Value); err == nil && strconv.Itoa(num) == n.Value {
			return n.Value, nil
		}
	}
	return "", errOutsideOracle
}

// expandMapping reserves keys and values and rejects repeated keys, which are invalid YAML and would
// let the last value win.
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
	seen := make(map[string]bool, pairs)
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, err := decodeYAMLKey(n.Content[i])
		if err != nil {
			return nil, err
		}
		if seen[key] {
			return nil, errOutsideOracle
		}
		seen[key] = true
		entries = append(entries, entry{key: key, val: n.Content[i+1]})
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

// TestOracleYAMLText checks which source text both YAML versions read alike.
func TestOracleYAMLText(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, src string
		wantErr   error
	}{
		{"positive bang inside a word", `{a: "Stop! Now", b: yes!}`, nil},
		{"positive named tag", `{a: !!int 12, b: [!!str 12]}`, nil},
		{"positive quoted number", `{a: "1e400", '1e400': b}`, nil},
		{"positive tagged text number", `{a: !!str 1e400}`, nil},
		{"positive text that starts like a number", `{a: 1e400x, b: 1.2.3, c: 0x}`, nil},
		{"negative bare tag after a colon", `{"a":! 12}`, errOutsideOracle},
		{"negative bare tag before a tab", "{\"a\":!\t12}", errOutsideOracle},
		{"negative bare tag after a brace", "{! 1: a}", errOutsideOracle},
		{"negative bare tag after a comma", "{a: [1,! 12]}", errOutsideOracle},
		{"negative bare tag at the start", "! {a: 1}", errOutsideOracle},
		{"negative bare tag at a line end", "a: !\n  12", errOutsideOracle},
		{"negative bare tag at the end", "a: !", errOutsideOracle},
		{"negative verbatim bare tag", "a: !<!> 12", errOutsideOracle},
		{"negative escaped verbatim bare tag", "a: !<%21> 12", errOutsideOracle},
		{"negative bare tag before an anchor", "a: ! &x 12", errOutsideOracle},
		{"positive question mark inside a word", "? b\n: \"^(?:x)?$\"\nc: d?e", nil},
		{"positive JSON punctuation", `{"a":[1,{"b":[-1]}],"c":{"d":"#e"}}`, nil},
		{"negative list entry that ends in a colon", "a: [b:]", errOutsideOracle},
		{"negative name that ends in two colons", "{a::}", errOutsideOracle},
		{"negative name that ends in a colon before a brace", "a: {b:}", errOutsideOracle},
		{"negative name that ends in a colon before a comma", "a: [b:, c]", errOutsideOracle},
		{"negative list glued to a plain name", "{a:[1]}", errOutsideOracle},
		{"negative mapping glued to a plain name", "{a:{}}", errOutsideOracle},
		{"negative lone dash after a comma", "a: [1,-]", errOutsideOracle},
		{"negative lone dash before a comma", "a: [1, -, 2]", errOutsideOracle},
		{"negative comment glued to a brace", "a: {#b\n  c: 1}", errOutsideOracle},
		{"negative comment glued to a comma", "a: [1,#b\n  2]", errOutsideOracle},
		{"negative lone dash before a closing brace", "a: {b: 1, -}", errOutsideOracle},
		{"negative comment glued to a list start", "a: [#b\n  1]", errOutsideOracle},
		{"negative comment glued to a list end", "a: [1]#b", errOutsideOracle},
		{"negative comment glued to a mapping end", "a: {b: 1}#c", errOutsideOracle},
		{"negative comment glued to a colon", "{\"a\":#b\n  1}", errOutsideOracle},
		{"negative colon glued to a name after a tag", "a: [!!str :b]", errOutsideOracle},
		{"negative colon glued to a name in a list", "a: [:b]", errOutsideOracle},
		{"negative colon in an anchor name", "a: &b:c", errOutsideOracle},
		{"negative question mark in an anchor name", "a: &b?c 1", errOutsideOracle},
		{"negative second document", "a: 1\n---\nb: 2", errOutsideOracle},
		{"negative less indented text after the mapping", "  a: 1\nb: 2", errOutsideOracle},
		{"negative key mark glued to a list entry", "a: [?b]", errOutsideOracle},
		{"negative key mark glued to a later entry", "a: [1,?b]", errOutsideOracle},
		{"negative key mark glued to a name", "{?a: 1}", errOutsideOracle},
		{"negative key mark glued after a space", "a: [1, ?b]", errOutsideOracle},
		{"negative key mark glued after a colon", `{"a":?b}`, errOutsideOracle},
		{"negative key mark glued at the start", "?a: 1", errOutsideOracle},
		{"negative next line character", "a: [\u0085 12]", errOutsideOracle},
		{"negative line separator splits a scalar", "a: x\u2028b: 1", errOutsideOracle},
		{"negative paragraph separator splits a scalar", "a: x\u2029b: 1", errOutsideOracle},
		{"negative byte order mark", "\ufeffa: 12", errOutsideOracle},
		{"negative UTF-16 source", "\xff\xfea\x00:\x00 \x001\x00", errOutsideOracle},
		{"negative number past the float range", "a: 1e400", errOutsideOracle},
		{"negative signed number past the float range", "a: -1.5E+400", errOutsideOracle},
		{"negative number past the float range as key", "{1e400: a}", errOutsideOracle},
		{"negative long hexadecimal number", "a: 0xfffffffffffffffffffff", errOutsideOracle},
		{"negative long octal number", "a: 0o7777777777777777777777777", errOutsideOracle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := decodeSpec(tc.src); !errors.Is(err, tc.wantErr) {
				t.Errorf("decodeSpec error = %v, want %v", err, tc.wantErr)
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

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
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"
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

// yamlStep is one YAML node waiting on the explicit decode stack to store its Go value.
type yamlStep struct {
	node *yaml.Node
	put  func(any)
}

// decodeSpec parses spec into a yaml.Node and converts the document mapping with decodeYAMLNode.
func decodeSpec(spec string) (map[string]any, error) {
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

// decodeYAMLScalar decodes a YAML scalar node into any and rejects numbers float64 cannot hold
// at their exact value, returning errOutsideOracle on decode or precision failure.
func decodeYAMLScalar(n *yaml.Node, put func(any)) error {
	var val any
	if err := n.Decode(&val); err != nil {
		return fmt.Errorf("decode scalar: %w: %w", errOutsideOracle, err)
	}
	if !exactYAMLNumber(n, val) {
		return errOutsideOracle
	}
	put(val)
	return nil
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
		parsed, ok := new(big.Rat).SetString(strings.ReplaceAll(n.Value, "_", ""))
		if !ok {
			return false
		}
		f, exact := parsed.Float64()
		return exact && f == v
	default:
		return true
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

// expandMapping reserves keys and values, decodes scalar keys via yaml.Node.Decode, and rejects
// merge, non-scalar, explicitly null-tagged keys, or keys whose decoded spelling differs from Value.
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
	for i := 0; i+1 < len(n.Content); i += 2 {
		keyNode, valNode := n.Content[i], n.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode || isMergeKey(keyNode) {
			return nil, errOutsideOracle
		}
		if keyNode.ShortTag() == "!!null" {
			// yaml.v3 decode.go drops plain null keys from map[string]T, but the builder
			// reads explicitly tagged schema keyword names from Value, so refuse those.
			if keyNode.Style&yaml.TaggedStyle != 0 {
				return nil, errOutsideOracle
			}
			continue
		}
		var key string
		if err := keyNode.Decode(&key); err != nil {
			return nil, fmt.Errorf("decode key: %w: %w", errOutsideOracle, err)
		}
		// The builder reads keyword names from Value; yaml.v3 decodes a !!binary key from base64.
		if key != keyNode.Value {
			return nil, errOutsideOracle
		}
		entries = append(entries, entry{key: key, val: valNode})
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

// schemaCompiler rewrites OpenAPI schema mappings into JSON Schema 2020-12 with synthetic $defs.
type schemaCompiler struct {
	components map[string]map[string]any
	defs       map[string]any
	exact      map[string]string
	variants   map[string]string
	queue      []compileJob
	converted  int
}

// compileJob is one schema mapping conversion task on the explicit compiler queue.
type compileJob struct {
	src       map[string]any
	dst       map[string]any
	open      []string
	unguarded []string
	exactMode bool
}

// compileSchema converts response and reachable components into a JSON Schema 2020-12 root mapping
// whose $defs use pointer-safe synthetic keys (e0, e1, ... for exact copies; v0, v1, ... for path
// variants), passing keywords through keywordRules so annotations are dropped, OpenAPI 3.0 boolean
// bounds are converted, and anything else is outside the oracle's domain. Null is accepted only at
// a $ref whose target name is already in the open set along the path from the response root,
// matching where openapi.go resolve cuts a recursive cycle with nil; every other reference points
// to variant (Name, open + Name, unguarded + Name) and keeps target constraints intact. Entries
// after the first of anyOf and oneOf compile exactly because openapi.go builds only from the first
// alternative, so no cut null reaches them. additionalProperties, contains, propertyNames,
// unevaluatedItems and unevaluatedProperties compile exactly because the builder builds no value
// from them. Siblings of a $ref compile exactly because the builder follows the $ref alone.
// A oneOf is refused when entry 0 can reach a cut and its relaxed types overlap a later entry.
// Queued jobs count against maxOracleNodes before they are converted.
func compileSchema(response map[string]any, components map[string]map[string]any) (map[string]any, error) {
	return newSchemaCompiler(components).compile(response)
}

// newSchemaCompiler initializes a schemaCompiler for the named component schemas of a document.
func newSchemaCompiler(components map[string]map[string]any) *schemaCompiler {
	return &schemaCompiler{
		components: components,
		defs:       make(map[string]any, len(components)*2),
		exact:      make(map[string]string, len(components)),
		variants:   make(map[string]string, len(components)),
	}
}

// compile rewrites response and every reachable component schema within the maxOracleNodes budget.
func (c *schemaCompiler) compile(response map[string]any) (map[string]any, error) {
	root := make(map[string]any, len(response)+2)
	c.queue = append(c.queue, compileJob{src: response, dst: root})
	for len(c.queue) > 0 {
		if c.converted+len(c.queue) > maxOracleNodes {
			return nil, errOutsideOracle
		}
		c.converted++
		job := c.queue[0]
		c.queue = c.queue[1:]
		if err := c.convertOne(job); err != nil {
			return nil, err
		}
	}
	root["$schema"] = draft202012
	if err := attachRootDefs(root, c.defs); err != nil {
		return nil, err
	}
	return root, nil
}

// attachRootDefs merges synthetic component $defs onto root without colliding with definitions.
func attachRootDefs(root, defs map[string]any) error {
	if len(defs) == 0 {
		if _, hasDefs := root["$defs"]; !hasDefs {
			if _, hasLegacy := root["definitions"]; !hasLegacy {
				root["$defs"] = defs
			}
		}
		return nil
	}
	if _, hasLegacy := root["definitions"]; hasLegacy {
		return errOutsideOracle
	}
	existing, hasDefs := root["$defs"].(map[string]any)
	if !hasDefs {
		root["$defs"] = defs
		return nil
	}
	for k, v := range defs {
		if _, collision := existing[k]; collision {
			return errOutsideOracle
		}
		existing[k] = v
	}
	return nil
}

// convertOne rewrites one schema mapping and enqueues its child schema mappings.
func (c *schemaCompiler) convertOne(job compileJob) error {
	target := job.dst
	rawRef, hasRef := job.src["$ref"]
	if !hasRef {
		if err := copyKeywords(target, job.src); err != nil {
			return err
		}
		if !job.exactMode {
			if err := c.checkOneOfCut(job); err != nil {
				return err
			}
		}
		c.enqueueChildren(job.src, target, job.open, job.unguarded, job.exactMode)
		return nil
	}
	name, _, err := c.oracleComponent(rawRef)
	if err != nil || slices.Contains(job.unguarded, name) {
		return errOutsideOracle
	}
	target, err = c.convertComponentRef(job, name)
	if err != nil {
		return err
	}
	c.enqueueChildren(job.src, target, job.open, job.unguarded, true)
	return nil
}

// checkOneOfCut refuses a first entry that can reach a cut and overlap a later entry.
func (c *schemaCompiler) checkOneOfCut(job compileJob) error {
	entries, _ := job.src["oneOf"].([]any)
	if len(entries) < 2 {
		return nil
	}
	first, _ := entries[0].(map[string]any)
	cut, err := c.oracleReachesCut(first, job.open)
	if err != nil || !cut {
		return err
	}
	types, err := c.oneOfTypes(entries[0], false)
	if err != nil {
		return err
	}
	relaxed := types | oracleNull
	for _, later := range entries[1:] {
		types, err := c.oneOfTypes(later, true)
		if err != nil {
			return err
		}
		if relaxed.overlaps(types) {
			return errOutsideOracle
		}
	}
	return nil
}

// oracleCutStep records a mapping and the open components along its path.
type oracleCutStep struct {
	schema map[string]any
	open   []string
}

// oracleReachesCut walks the child mappings that can compile in variant mode.
func (c *schemaCompiler) oracleReachesCut(schema map[string]any, open []string) (bool, error) {
	stack := []oracleCutStep{{schema, open}}
	seen := make(map[string]bool)
	for range maxOracleNodes {
		if len(stack) == 0 {
			return false, nil
		}
		step := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		raw, hasRef := step.schema["$ref"]
		if !hasRef {
			stack = appendOracleCutChildren(stack, step)
			continue
		}
		name, target, err := c.oracleComponent(raw)
		if err != nil {
			return false, err
		}
		if slices.Contains(step.open, name) {
			return true, nil
		}
		id := variantID(name, step.open, nil)
		if !seen[id] {
			seen[id] = true
			stack = append(stack, oracleCutStep{target, insertSorted(step.open, name)})
		}
	}
	if len(stack) > 0 {
		return false, errOutsideOracle
	}
	return false, nil
}

// appendOracleCutChild pushes a child only when the compiler treats it as a mapping.
func appendOracleCutChild(dst []oracleCutStep, child any, open []string) []oracleCutStep {
	if schema, ok := child.(map[string]any); ok {
		dst = append(dst, oracleCutStep{schema, open})
	}
	return dst
}

// appendOracleCutChildren adds child mappings the compiler visits in the caller's mode
// and that can apply to an instance.
func appendOracleCutChildren(dst []oracleCutStep, step oracleCutStep) []oracleCutStep {
	for _, key := range []string{"properties", "patternProperties", "dependentSchemas"} {
		children, _ := step.schema[key].(map[string]any)
		for _, child := range children {
			dst = appendOracleCutChild(dst, child, step.open)
		}
	}
	for _, key := range []string{"items", "if", "then", "else", "contentSchema"} {
		dst = appendOracleCutChild(dst, step.schema[key], step.open)
	}
	for _, key := range []string{"allOf", "prefixItems"} {
		children, _ := step.schema[key].([]any)
		for _, child := range children {
			dst = appendOracleCutChild(dst, child, step.open)
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		children, _ := step.schema[key].([]any)
		if len(children) > 0 {
			dst = appendOracleCutChild(dst, children[0], step.open)
		}
	}
	return dst
}

// oracleComponent looks up the named component of a schema reference.
func (c *schemaCompiler) oracleComponent(raw any) (string, map[string]any, error) {
	ref, isString := raw.(string)
	name, hasPrefix := strings.CutPrefix(ref, schemaPrefix)
	target, known := c.components[name]
	if !isString || !hasPrefix || !known {
		return "", nil, errOutsideOracle
	}
	return name, target, nil
}

// oracleTypes tracks possible JSON types, with distinct atoms for integral and fractional numbers.
type oracleTypes uint8

const (
	// oracleNull is the set containing the null value.
	oracleNull oracleTypes = 1 << iota
	// oracleBoolean contains Boolean values.
	oracleBoolean
	// oracleObject contains JSON objects.
	oracleObject
	// oracleArray contains JSON arrays.
	oracleArray
	// oracleInteger contains integral numbers, regardless of their JSON spelling.
	oracleInteger
	// oracleFractional contains non-integral numbers.
	oracleFractional
	// oracleString contains strings.
	oracleString
	// oracleNumber contains all JSON numbers.
	oracleNumber = oracleInteger | oracleFractional
	// oracleAllTypes contains every JSON type.
	oracleAllTypes = oracleNull | oracleBoolean | oracleObject | oracleArray | oracleNumber | oracleString
)

// overlaps reports whether the two type sets have any values in common.
func (types oracleTypes) overlaps(other oracleTypes) bool {
	return types&other != 0
}

// oneOfTypes follows a branch's component references to find its type bounds.
// Exact entries may also use enum and const to bound their types.
func (c *schemaCompiler) oneOfTypes(entry any, exact bool) (oracleTypes, error) {
	schema, _ := entry.(map[string]any)
	for range maxOracleNodes {
		raw, hasRef := schema["$ref"]
		if !hasRef {
			return oracleSchemaTypes(schema, exact), nil
		}
		_, target, err := c.oracleComponent(raw)
		if err != nil {
			return 0, err
		}
		schema = target
	}
	return 0, errOutsideOracle
}

// oracleSchemaTypes bounds the types of a mapping after resolving its reference, if any.
func oracleSchemaTypes(schema map[string]any, exact bool) oracleTypes {
	switch declared := schema["type"].(type) {
	case string:
		return oracleNamedType(declared)
	case []any:
		var types oracleTypes
		for _, value := range declared {
			name, _ := value.(string)
			types |= oracleNamedType(name)
		}
		return types
	}
	if exact {
		if values, ok := schema["enum"].([]any); ok {
			var types oracleTypes
			for _, value := range values {
				types |= oracleValueType(value)
			}
			return types
		}
		if value, ok := schema["const"]; ok {
			return oracleValueType(value)
		}
	}
	return oracleAllTypes
}

// oracleNamedType returns the type set of a JSON Schema type name.
func oracleNamedType(name string) oracleTypes {
	switch name {
	case "null":
		return oracleNull
	case "boolean":
		return oracleBoolean
	case "object":
		return oracleObject
	case "array":
		return oracleArray
	case "integer":
		return oracleInteger
	case "number":
		return oracleNumber
	case "string":
		return oracleString
	default:
		return oracleAllTypes
	}
}

// oracleValueType returns the JSON type of a decoded enum or const value.
func oracleValueType(value any) oracleTypes {
	switch value := value.(type) {
	case nil:
		return oracleNull
	case bool:
		return oracleBoolean
	case map[string]any:
		return oracleObject
	case []any:
		return oracleArray
	case int, int64, uint64:
		return oracleInteger
	case float64:
		if math.Trunc(value) == value {
			return oracleInteger
		}
		return oracleFractional
	case string:
		return oracleString
	default:
		return oracleAllTypes
	}
}

// convertComponentRef copies keywords and rewrites $ref for a known component schema reference.
func (c *schemaCompiler) convertComponentRef(job compileJob, name string) (map[string]any, error) {
	if job.exactMode {
		if err := copyKeywords(job.dst, job.src); err != nil {
			return nil, err
		}
		job.dst["$ref"] = "#/$defs/" + c.exactKey(name, insertSorted(job.unguarded, name))
		return job.dst, nil
	}
	if slices.Contains(job.open, name) {
		inner := make(map[string]any, len(job.src))
		if err := copyKeywords(inner, job.src); err != nil {
			return nil, err
		}
		c.exactKey(name, []string{name})
		inner["$ref"] = "#/$defs/" + c.variantKey(name, []string{name}, []string{name})
		job.dst["anyOf"] = []any{inner, map[string]any{"type": "null"}}
		return inner, nil
	}
	if err := copyKeywords(job.dst, job.src); err != nil {
		return nil, err
	}
	c.exactKey(name, []string{name})
	nextOpen := insertSorted(job.open, name)
	nextUnguarded := insertSorted(job.unguarded, name)
	job.dst["$ref"] = "#/$defs/" + c.variantKey(name, nextOpen, nextUnguarded)
	return job.dst, nil
}

// exactKey returns the synthetic $defs key for the exact copy of name for one unguarded set,
// enqueuing its build once.
func (c *schemaCompiler) exactKey(name string, unguarded []string) string {
	id := variantID(name, nil, unguarded)
	if key, exists := c.exact[id]; exists {
		return key
	}
	key := "e" + strconv.Itoa(len(c.exact))
	c.exact[id] = key
	dst := make(map[string]any, len(c.components[name]))
	c.defs[key] = dst
	c.queue = append(c.queue, compileJob{
		src:       c.components[name],
		dst:       dst,
		unguarded: unguarded,
		exactMode: true,
	})
	return key
}

// variantKey returns the synthetic $defs key for (name, open, unguarded), enqueuing its build once.
func (c *schemaCompiler) variantKey(name string, open, unguarded []string) string {
	id := variantID(name, open, unguarded)
	if key, exists := c.variants[id]; exists {
		return key
	}
	key := "v" + strconv.Itoa(len(c.variants))
	c.variants[id] = key
	dst := make(map[string]any, len(c.components[name]))
	c.defs[key] = dst
	c.queue = append(c.queue, compileJob{
		src:       c.components[name],
		dst:       dst,
		open:      open,
		unguarded: unguarded,
	})
	return key
}

// variantID builds a collision-free key from name, sorted open names and sorted unguarded names.
func variantID(name string, open, unguarded []string) string {
	var b strings.Builder
	b.WriteString(strconv.Itoa(len(name)))
	b.WriteByte(':')
	b.WriteString(name)
	b.WriteByte('|')
	for _, item := range open {
		b.WriteString(strconv.Itoa(len(item)))
		b.WriteByte(':')
		b.WriteString(item)
		b.WriteByte(',')
	}
	b.WriteByte('|')
	for _, item := range unguarded {
		b.WriteString(strconv.Itoa(len(item)))
		b.WriteByte(':')
		b.WriteString(item)
		b.WriteByte(',')
	}
	return b.String()
}

// insertSorted returns a new sorted slice containing open plus name.
func insertSorted(open []string, name string) []string {
	pos, found := slices.BinarySearch(open, name)
	if found {
		return open
	}
	next := make([]string, 0, len(open)+1)
	next = append(next, open[:pos]...)
	next = append(next, name)
	next = append(next, open[pos:]...)
	return next
}

// enqueueChildren clones schema-bearing containers below src into dst and enqueues child mappings,
// forcing exact mode on not and on entries after the first of anyOf and oneOf; entry 0 of anyOf and
// oneOf and every entry of allOf and prefixItems keep the caller's mode. enum, const, default
// and example values are data, never schemas, and stay untouched. additionalProperties, contains,
// propertyNames, unevaluatedItems and unevaluatedProperties compile exactly because the builder
// builds no value from them; items keeps the caller's mode. The caller passes exact mode for
// siblings of a $ref because the builder follows the $ref alone.
func (c *schemaCompiler) enqueueChildren(src, dst map[string]any, open, unguarded []string, exact bool) {
	for _, key := range []string{"properties", "patternProperties"} {
		c.enqueueMap(src, dst, key, open, nil, exact)
	}
	for _, key := range []string{"dependentSchemas", "definitions", "$defs"} {
		c.enqueueMap(src, dst, key, open, unguarded, exact)
	}
	c.enqueueSingle(src, dst, "items", open, nil, exact)
	for _, key := range []string{"additionalProperties", "contains", "propertyNames", "unevaluatedItems", "unevaluatedProperties"} {
		c.enqueueSingle(src, dst, key, open, nil, true)
	}
	for _, key := range []string{"if", "then", "else", "contentSchema"} {
		c.enqueueSingle(src, dst, key, open, unguarded, exact)
	}
	c.enqueueSingle(src, dst, "not", nil, unguarded, true)
	c.enqueueSlice(src, dst, "allOf", open, unguarded, exact, false)
	for _, key := range []string{"anyOf", "oneOf"} {
		c.enqueueSlice(src, dst, key, open, unguarded, exact, true)
	}
	c.enqueueSlice(src, dst, "prefixItems", open, nil, exact, false)
}

// enqueueMap clones a map of subschemas under key and enqueues each mapping value.
func (c *schemaCompiler) enqueueMap(src, dst map[string]any, key string, open, unguarded []string, exact bool) {
	sub, ok := src[key].(map[string]any)
	if !ok {
		return
	}
	copied := make(map[string]any, len(sub))
	for prop, val := range sub {
		childSrc, isMap := val.(map[string]any)
		if !isMap {
			copied[prop] = val
			continue
		}
		childDst := make(map[string]any, len(childSrc))
		copied[prop] = childDst
		c.queue = append(c.queue, compileJob{
			src: childSrc, dst: childDst, open: open, unguarded: unguarded, exactMode: exact,
		})
	}
	dst[key] = copied
}

// enqueueSingle clones a single subschema mapping under key and enqueues it.
func (c *schemaCompiler) enqueueSingle(src, dst map[string]any, key string, open, unguarded []string, exact bool) {
	childSrc, ok := src[key].(map[string]any)
	if !ok {
		return
	}
	childDst := make(map[string]any, len(childSrc))
	dst[key] = childDst
	c.queue = append(c.queue, compileJob{
		src: childSrc, dst: childDst, open: open, unguarded: unguarded, exactMode: exact,
	})
}

// enqueueSlice clones a slice of subschemas under key and enqueues each mapping element, forcing
// exact mode on entries after index 0 when laterExact is true.
func (c *schemaCompiler) enqueueSlice(src, dst map[string]any, key string, open, unguarded []string, exact, laterExact bool) {
	entries, ok := src[key].([]any)
	if !ok {
		return
	}
	copied := make([]any, len(entries))
	for i, entry := range entries {
		childSrc, isMap := entry.(map[string]any)
		if !isMap {
			copied[i] = entry
			continue
		}
		childDst := make(map[string]any, len(childSrc))
		copied[i] = childDst
		c.queue = append(c.queue, compileJob{
			src:       childSrc,
			dst:       childDst,
			open:      open,
			unguarded: unguarded,
			exactMode: exact || (laterExact && i > 0),
		})
	}
	dst[key] = copied
}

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

// oracleNumbers collects float64 values from a decoded JSON instance without recursion.
func oracleNumbers(instance any) []float64 {
	var numbers []float64
	stack := []any{instance}
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch value := v.(type) {
		case float64:
			numbers = append(numbers, value)
		case []any:
			stack = append(stack, value...)
		case map[string]any:
			for _, child := range value {
				stack = append(stack, child)
			}
		}
	}
	return numbers
}

// exactOracleMultiples refuses rounded divisibility verdicts and more than maxOracleNodes pairs.
func exactOracleMultiples(root *jsonschema.Schema, instance any) error {
	multiples, err := oracleMultiples(root)
	if err != nil {
		return err
	}
	numbers := oracleNumbers(instance)
	if len(multiples) > 0 && len(numbers) > maxOracleNodes/len(multiples) {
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

// expand creates immediate instance children without recursing into their values.
func (n *oracleInstance) expand() {
	if n.expanded {
		return
	}
	n.expanded = true
	switch value := n.value.(type) {
	case map[string]any:
		n.properties = make(map[string]*oracleInstance, len(value))
		n.names = make(map[string]*oracleInstance, len(value))
		for key, child := range value {
			n.properties[key] = &oracleInstance{value: child}
			n.names[key] = &oracleInstance{value: key}
		}
	case []any:
		n.items = make([]*oracleInstance, len(value))
		for i, child := range value {
			n.items[i] = &oracleInstance{value: child}
		}
	}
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

// oracleItemVisits counts item constraints at every index and prefix constraints at their index.
func oracleItemVisits(dst []oracleVisit, s *jsonschema.Schema, n *oracleInstance) []oracleVisit {
	for i, child := range n.items {
		dst = appendOracleVisits(dst, child, s.Items, s.Contains, s.UnevaluatedItems)
		if i < len(s.PrefixItems) {
			dst = appendOracleVisits(dst, child, s.PrefixItems[i])
		}
	}
	return dst
}

// oracleVisitChildren bounds every schema application made by jsonschema-go's 2020-12 validator.
// It includes all in-place branches and over-counts items, contains and unevaluatedItems at each
// element. Property fan-out must fit the remaining allowance after the in-place visits.
func oracleVisitChildren(v oracleVisit, defs map[string]*jsonschema.Schema, remaining int) ([]oracleVisit, error) {
	s, n := v.schema, v.instance
	children := appendOracleVisits(nil, n, s.Not, s.If, s.Then, s.Else)
	for _, group := range [][]*jsonschema.Schema{s.AllOf, s.AnyOf, s.OneOf} {
		children = appendOracleVisits(children, n, group...)
	}
	for _, dependent := range s.DependentSchemas {
		children = appendOracleVisits(children, n, dependent)
	}
	if s.Ref != "" {
		target, err := oracleRefTarget(s.Ref, defs)
		if err != nil {
			return nil, err
		}
		children = appendOracleVisits(children, n, target)
	}
	n.expand()
	if len(n.properties) > 0 {
		return oraclePropertyVisits(children, s, n, remaining-len(children))
	}
	return oracleItemVisits(children, s, n), nil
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
		children, err := oracleVisitChildren(frame.visit, root.Defs, budget-pushed)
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

// validateExample checks example against resolved, refusing numbers float64 cannot hold exactly,
// rounded multipleOf verdicts that disagree with exact divisibility, and more than maxOracleNodes
// number/divisor pairs with errOutsideOracle. decodeSpec applies the same exact-number domain to
// the schema, keeping equal values equal and distinct values distinct. Validation also refuses
// in-place cycles, unknown references and visit counts above maxOracleVisits.
func validateExample(resolved *jsonschema.Resolved, example []byte) error {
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

// TestExampleOracleKeyReading checks unquoted numeric keys, tilde null keys, and schema aliases.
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
	t.Run("boundary tilde property key", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(schemaDocument(
			"{type: object, required: [''], additionalProperties: false, properties: {'': {type: string}, ~: {type: integer}}}", "{}"), "")
		got := buildGETXExample(t, spec)
		if string(got) != `{"":"string"}` {
			t.Fatalf("response = %s, want {\"\":\"string\"}", got)
		}
		checkExampleValid(t, spec, got)
	})
	t.Run("boundary plain null keyword key is dropped", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(schemaDocument("{type: integer, null: 1}", "{}"), "")
		if _, err := exampleSchema(spec); err != nil {
			t.Fatalf("exampleSchema: %v", err)
		}
		// The builder reads the plain key's Value and refuses unknown keyword "null".
		_, err := parse(t, spec).contractOf(pin{Name: "sample", Operations: []string{"GET /x"}})
		if err == nil || !strings.Contains(err.Error(), `schema keyword "null" is not supported`) {
			t.Errorf("contractOf error = %v, want unsupported null keyword", err)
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
		{"negative sequence key", "x-bad: {[a]: 1}\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative null-tagged keyword name in oneOf", fmt.Sprintf(schemaDocument("{oneOf: [{enum: [~]}, {!!null type: integer}]}", "{}"), "")},
		{"negative null-tagged key in an ignored field", "x-bad: {!!null type: 1}\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
		{"negative binary-tagged keyword name in oneOf", fmt.Sprintf(schemaDocument("{oneOf: [{enum: [~]}, {!!binary dHlwZQ==: integer}]}", "{}"), "")},
		{"negative binary-tagged key in an ignored field", "x-bad: {!!binary dHlwZQ==: 1}\n" + fmt.Sprintf(schemaDocument("{type: integer}", "{}"), "")},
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
	evenPair := "{oneOf: [{enum: [9007199254740992]}, {enum: [9007199254740994]}]}"
	runOracleCases(t, []oracleCase{
		{"positive control oneOf first enum", "{oneOf: [{enum: [1]}, {enum: [2]}]}", "{}", `1`, true},
		{"positive control oneOf second enum", "{oneOf: [{enum: [1]}, {enum: [2]}]}", "{}", `2`, true},
		{"negative control oneOf non-matching integer", "{oneOf: [{enum: [1]}, {enum: [2]}]}", "{}", `3`, false},
		{"boundary exact 2^53 in oneOf", evenPair, "{}", `9007199254740992`, true},
		{"boundary exact 2^53+2 in oneOf", evenPair, "{}", `9007199254740994`, true},
		{"boundary exact 2^64 integer enum", "{type: integer, enum: [18446744073709551616]}", "{}", `18446744073709551616`, true},
		{"boundary underscored float enum", "{enum: [1_000.5]}", "{}", `1000.5`, true},
		{"positive exact binary fraction enum", "{type: number, enum: [0.5]}", "{}", `0.5`, true},
	})
	checkNumberExampleExactness(t)
}

// objectWithIntProperties builds an object schema mapping in Go with count integer properties.
func objectWithIntProperties(count int) map[string]any {
	props := make(map[string]any, count)
	for i := range count {
		props["p"+strconv.Itoa(i)] = map[string]any{"type": "integer"}
	}
	return map[string]any{"type": "object", "properties": props}
}

// TestSchemaCompilerQueueBound checks that compile counts queued subschema jobs against
// maxOracleNodes before converting them.
func TestSchemaCompilerQueueBound(t *testing.T) {
	t.Parallel()
	t.Run("boundary queue at the budget", func(t *testing.T) {
		t.Parallel()
		c := newSchemaCompiler(nil)
		if _, err := c.compile(objectWithIntProperties(maxOracleNodes - 1)); err != nil {
			t.Errorf("compile error = %v, want nil", err)
		}
	})
	t.Run("negative queue past the budget", func(t *testing.T) {
		t.Parallel()
		c := newSchemaCompiler(nil)
		_, err := c.compile(objectWithIntProperties(maxOracleNodes))
		if !errors.Is(err, errOutsideOracle) {
			t.Errorf("compile error = %v, want %v", err, errOutsideOracle)
		}
		if c.converted != 1 {
			t.Errorf("converted = %d, want 1", c.converted)
		}
	})
}

// TestExampleOracleCycleKeys checks that exactKey and variantKey include the unguarded reference
// set so unguarded cycles behind shared components return errOutsideOracle while guarded cycles pass.
func TestExampleOracleCycleKeys(t *testing.T) {
	t.Parallel()
	exactCycleResp := "{anyOf: [{type: string}, {allOf: [{$ref: '#/components/schemas/X1'}]}, " +
		"{type: object, properties: {p: {$ref: '#/components/schemas/X2'}}}]}"
	exactCycleSchemas := "{X1: {allOf: [{$ref: '#/components/schemas/X2'}]}, " +
		"X2: {allOf: [{$ref: '#/components/schemas/X1'}]}}"
	runOutsideOracleCases(t, []outsideSpecCase{
		{
			"negative variant keyed by its unguarded set",
			fmt.Sprintf(schemaDocument(refASchema,
				"{A: {type: object, properties: {x: {$ref: '#/components/schemas/B'}}, allOf: [{$ref: '#/components/schemas/B'}]}, B: {$ref: '#/components/schemas/A'}}"), ""),
		},
		{
			"negative exact copy keyed by its unguarded set",
			fmt.Sprintf(schemaDocument(exactCycleResp, exactCycleSchemas), ""),
		},
		{
			"negative later anyOf entry re-enters through allOf",
			fmt.Sprintf(schemaDocument(refASchema,
				"{A: {anyOf: [{type: object, properties: {x: {$ref: '#/components/schemas/B'}}}, {allOf: [{$ref: '#/components/schemas/B'}]}]}, B: {$ref: '#/components/schemas/A'}}"), ""),
		},
	})
	propCycle := "{A: {type: object, properties: {x: {$ref: '#/components/schemas/B'}}}, B: {$ref: '#/components/schemas/A'}}"
	laterResp := "{anyOf: [{type: string}, {type: object, properties: {p: {$ref: '#/components/schemas/X1'}}}]}"
	laterSchemas := "{X1: {type: object, properties: {q: {$ref: '#/components/schemas/X1'}}}}"
	additional := "{A: {type: object, properties: {child: {$ref: '#/components/schemas/B', additionalProperties: {$ref: '#/components/schemas/A'}}}}, B: {type: object, properties: {p: {}}}}"
	items := "{A: {type: array, items: {$ref: '#/components/schemas/A'}}}"
	refSiblings := "{A: {type: object, properties: {child: {$ref: '#/components/schemas/B', properties: {p: " + refASchema + "}}}}, B: {type: object, properties: {p: {}}}}"
	runOracleCases(t, []oracleCase{
		{"negative ref siblings keep their target exact", refASchema, refSiblings, `{"child":{"p":null}}`, false},
		{"positive ref siblings accept their target", refASchema, refSiblings, `{"child":{"p":{}}}`, true},
		{"negative additionalProperties beside a ref keeps its target exact", refASchema, additional, `{"child":{"p":null}}`, false},
		{"positive additionalProperties beside a ref accepts its target", refASchema, additional, `{"child":{"p":{}}}`, true},
		{"positive items cycle keeps its cut", refASchema, items, `[null]`, true},
		{"negative items cycle keeps its type check", refASchema, items, `[1]`, false},
		{"positive property-only cycle keeps its variant cut", refASchema, propCycle, `{"x":null}`, true},
		{"positive property-only cycle keeps its variant nested cut", refASchema, propCycle, `{"x":{"x":null}}`, true},
		{"negative property-only cycle keeps its variant type check", refASchema, propCycle, `{"x":1}`, false},
		{"positive later entry property cycle keeps its exact copy object", laterResp, laterSchemas, `{"p":{"q":{}}}`, true},
		{"negative later entry property cycle keeps its exact copy type check", laterResp, laterSchemas, `{"p":{"q":1}}`, false},
		{"positive later entry property cycle keeps its exact copy first branch", laterResp, laterSchemas, `"s"`, true},
	})
	checkOracleCutOneOf(t)
}

// checkOracleCutOneOf covers direct and nested overlaps, and disjoint alternatives that still validate.
func checkOracleCutOneOf(t *testing.T) {
	t.Helper()
	runOutsideOracleCases(t, []outsideSpecCase{
		{
			"negative cut oneOf entry overlaps a later null enum",
			fmt.Sprintf(schemaDocument(refASchema,
				"{A: {type: object, properties: {child: {oneOf: ["+refASchema+", {enum: [null]}]}}}}"), ""),
		},
		{
			"negative nested cut oneOf entry overlaps a later object",
			fmt.Sprintf(schemaDocument(refASchema,
				"{A: {type: object, properties: {child: {oneOf: [{type: object, properties: {x: "+refASchema+"}}, {type: object}]}}}}"), ""),
		},
	})
	disjoint := "{A: {type: object, properties: {child: {oneOf: [" + refASchema + ", {type: integer}]}}}}"
	runOracleCases(t, []oracleCase{
		{"positive cut oneOf entry disjoint from integer accepts null", refASchema, disjoint, `{"child":null}`, true},
		{"positive cut oneOf later integer", refASchema, disjoint, `{"child":1}`, true},
		{"negative cut oneOf rejects string", refASchema, disjoint, `{"child":"s"}`, false},
	})
}

// TestExampleOracleTypeOverlap checks declared and inferred sets used to compare oneOf entries.
func TestExampleOracleTypeOverlap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		left, right map[string]any
		overlap     bool
	}{
		{"integer and number overlap", map[string]any{"type": "integer"}, map[string]any{"type": "number"}, true},
		{"integer and string are disjoint", map[string]any{"type": "integer"}, map[string]any{"type": "string"}, false},
		{"null and null enum overlap", map[string]any{"type": "null"}, map[string]any{"enum": []any{nil}}, true},
		{"unconstrained type overlaps boolean", nil, map[string]any{"type": "boolean"}, true},
		{"integer and fractional const are disjoint", map[string]any{"type": "integer"}, map[string]any{"const": 1.5}, false},
		{"type list and integral enum overlap", map[string]any{"type": []any{"object", "integer"}}, map[string]any{"enum": []any{float64(1)}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			left := oracleSchemaTypes(tc.left, true)
			right := oracleSchemaTypes(tc.right, true)
			if got := left.overlaps(right); got != tc.overlap {
				t.Errorf("type overlap = %t, want %t", got, tc.overlap)
			}
		})
	}
}

// chainSchemasPastBound builds a component reference chain exceeding maxOracleNodes.
func chainSchemasPastBound() string {
	var b strings.Builder
	b.WriteByte('{')
	for i := range maxOracleNodes {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("C" + strconv.Itoa(i) + ": {$ref: '#/components/schemas/C" + strconv.Itoa(i+1) + "'}")
	}
	b.WriteString(", C" + strconv.Itoa(maxOracleNodes) + ": {type: integer}}")
	return b.String()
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
	t.Run("boundary chain past maxOracleNodes", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(schemaDocument("{$ref: '#/components/schemas/C0'}", chainSchemasPastBound()), "")
		if _, err := exampleSchema(spec); !errors.Is(err, errOutsideOracle) {
			t.Errorf("chain past maxOracleNodes error = %v, want %v", err, errOutsideOracle)
		}
	})
	t.Run("boundary variant explosion past maxOracleNodes", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(schemaDocument("{$ref: '#/components/schemas/D0'}", dagSchemasPastBound()), "")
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
		{"boundary count past the budget refuses", 3, errOutsideOracle},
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
			if count != 4 || !errors.Is(err, tc.want) {
				t.Errorf("countOracleVisits = (%d, %v), want (4, %v)", count, err, tc.want)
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
	instance.expand()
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

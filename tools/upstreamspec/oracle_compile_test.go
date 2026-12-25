// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	// maxCompiledBytes bounds the keyword and value bytes all compiled mappings hold together, so a
	// large component copied for many paths ends the compile before it is encoded.
	maxCompiledBytes = maxOracleBytes << 2
	// maxPathKeyBytes bounds the component path keys, which grow with the open names of a path.
	maxPathKeyBytes = maxOracleBytes << 5
	// compiledValueBytes is the fixed charge for one value, member or element.
	compiledValueBytes = 8
)

// schemaCompiler rewrites OpenAPI schema mappings into JSON Schema 2020-12 with synthetic $defs.
type schemaCompiler struct {
	components map[string]map[string]any
	defs       map[string]any
	exact      map[string]string
	variants   map[string]string
	queue      []compileJob
	converted  int
	// walkAllowance bounds popped cut-walk and followed oneOf $ref steps across one compile.
	walkAllowance int
	// dataAllowance bounds the bytes of keywords and values copied into the compiled schema.
	dataAllowance int
	// pathAllowance bounds the bytes of the path keys built for component copies and cut walks.
	pathAllowance int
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
// unevaluatedItems, unevaluatedProperties, not and if compile exactly because the builder builds
// no value from them and a cut null under if would decide the branch. Siblings of a $ref compile
// exactly because the builder follows the $ref alone.
// A oneOf is refused when entry 0 can reach a cut and its relaxed types overlap a later entry.
// Queued jobs count against maxOracleNodes before they are converted. Cut-reachability walks and
// oneOf $ref lookups share one maxOracleNodes step allowance across the compile. Copied bytes count
// against maxCompiledBytes and path keys against maxPathKeyBytes.
func compileSchema(response map[string]any, components map[string]map[string]any) (map[string]any, error) {
	return newSchemaCompiler(components).compile(response)
}

// newSchemaCompiler initializes a schemaCompiler for the named component schemas of a document.
func newSchemaCompiler(components map[string]map[string]any) *schemaCompiler {
	return &schemaCompiler{
		components:    components,
		defs:          make(map[string]any, len(components)*2),
		exact:         make(map[string]string, len(components)),
		variants:      make(map[string]string, len(components)),
		walkAllowance: maxOracleNodes,
		dataAllowance: maxCompiledBytes,
		pathAllowance: maxPathKeyBytes,
	}
}

// compile rewrites response and every reachable component schema within the job and byte budgets.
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
		if c.pathAllowance < 0 {
			return nil, errOutsideOracle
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
		if err := c.chargeKeywords(target); err != nil {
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
	if err := c.chargeKeywords(target); err != nil {
		return err
	}
	if hasCompositionSibling(job.src) {
		c.enqueueChildren(job.src, target, job.open, job.unguarded, true)
	}
	return nil
}

// chargeKeywords deducts the size of the keywords copied into dst from dataAllowance. Child schema
// mappings are left out: each is charged by its own job.
func (c *schemaCompiler) chargeKeywords(dst map[string]any) error {
	var stack []any
	for key, val := range dst {
		c.dataAllowance -= len(key) + compiledValueBytes
		var children []any
		switch oracleChildForms[key] {
		case formData:
			children = []any{val}
		case formSingle:
			children = appendNonMapping(nil, val)
		case formMany:
			children = c.chargeContainer(val)
		}
		stack = append(stack, children...)
	}
	return c.chargeValues(stack)
}

// chargeContainer deducts the members of a map or list of schemas and returns those that are no
// schema mapping.
func (c *schemaCompiler) chargeContainer(val any) []any {
	var rest []any
	switch val := val.(type) {
	case map[string]any:
		for name, member := range val {
			c.dataAllowance -= len(name) + compiledValueBytes
			rest = appendNonMapping(rest, member)
		}
	case []any:
		c.dataAllowance -= len(val) * compiledValueBytes
		for _, entry := range val {
			rest = appendNonMapping(rest, entry)
		}
	default:
		rest = append(rest, val)
	}
	return rest
}

// appendNonMapping appends val unless it is a mapping, which the compiler treats as a child schema.
func appendNonMapping(dst []any, val any) []any {
	if _, isMapping := val.(map[string]any); isMapping {
		return dst
	}
	return append(dst, val)
}

// chargeValues deducts whole data values. Every step costs at least compiledValueBytes, so the loop
// ends within dataAllowance.
func (c *schemaCompiler) chargeValues(stack []any) error {
	for len(stack) > 0 && c.dataAllowance >= 0 {
		val := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		c.dataAllowance -= compiledValueBytes
		switch val := val.(type) {
		case string:
			c.dataAllowance -= len(val)
		case []any:
			stack = append(stack, val...)
		case map[string]any:
			for name, member := range val {
				c.dataAllowance -= len(name)
				stack = append(stack, member)
			}
		}
	}
	if c.dataAllowance < 0 {
		return errOutsideOracle
	}
	return nil
}

// oracleChildForm states where the value of a keyword holds child schemas.
type oracleChildForm uint8

const (
	// formData marks a keyword whose whole value is data.
	formData oracleChildForm = iota
	// formSingle marks a keyword whose value is one schema.
	formSingle
	// formMany marks a keyword whose value is a map or list of schemas.
	formMany
)

// oracleChildForms lists the keywords enqueueChildren reads. A keyword missing here is charged as
// data, which costs more and never less.
var oracleChildForms = map[string]oracleChildForm{
	"properties": formMany, "patternProperties": formMany, "dependentSchemas": formMany,
	"definitions": formMany, "$defs": formMany, "allOf": formMany, "anyOf": formMany,
	"oneOf": formMany, "prefixItems": formMany,
	"items": formSingle, "additionalProperties": formSingle, "contains": formSingle,
	"propertyNames": formSingle, "unevaluatedItems": formSingle, "unevaluatedProperties": formSingle,
	"then": formSingle, "else": formSingle, "contentSchema": formSingle, "if": formSingle, "not": formSingle,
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
// Each popped step deducts one unit from walkAllowance and refuses the schema once exhausted.
func (c *schemaCompiler) oracleReachesCut(schema map[string]any, open []string) (bool, error) {
	stack := []oracleCutStep{{schema, open}}
	seen := make(map[string]bool)
	for range maxOracleNodes {
		if len(stack) == 0 {
			return false, nil
		}
		if c.walkAllowance <= 0 || c.pathAllowance < 0 {
			return false, errOutsideOracle
		}
		c.walkAllowance--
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
		id := c.pathID(name, step.open, nil)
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
// and that can apply to an instance, skipping exact-mode keywords such as additionalProperties,
// contains, propertyNames, unevaluatedItems, unevaluatedProperties, not, later anyOf/oneOf entries,
// and if (where a cut null would decide the branch).
func appendOracleCutChildren(dst []oracleCutStep, step oracleCutStep) []oracleCutStep {
	for _, key := range []string{"properties", "patternProperties", "dependentSchemas"} {
		children, _ := step.schema[key].(map[string]any)
		for _, child := range children {
			dst = appendOracleCutChild(dst, child, step.open)
		}
	}
	for _, key := range []string{"items", "then", "else", "contentSchema"} {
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
// Each $ref step followed deducts one unit from walkAllowance and refuses the schema once exhausted.
func (c *schemaCompiler) oneOfTypes(entry any, exact bool) (oracleTypes, error) {
	schema, _ := entry.(map[string]any)
	for range maxOracleNodes {
		raw, hasRef := schema["$ref"]
		if !hasRef {
			return oracleSchemaTypes(schema, exact), nil
		}
		if c.walkAllowance <= 0 {
			return 0, errOutsideOracle
		}
		c.walkAllowance--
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

// convertComponentRef ignores siblings of a known reference unless the builder rejects the combination.
func (c *schemaCompiler) convertComponentRef(job compileJob, name string) (map[string]any, error) {
	if job.exactMode {
		if hasCompositionSibling(job.src) {
			if err := copyKeywords(job.dst, job.src); err != nil {
				return nil, err
			}
		}
		job.dst["$ref"] = "#/$defs/" + c.exactKey(name, insertSorted(job.unguarded, name))
		return job.dst, nil
	}
	if slices.Contains(job.open, name) {
		inner := make(map[string]any)
		if hasCompositionSibling(job.src) {
			if err := copyKeywords(inner, job.src); err != nil {
				return nil, err
			}
		}
		c.exactKey(name, []string{name})
		inner["$ref"] = "#/$defs/" + c.variantKey(name, []string{name}, []string{name})
		job.dst["anyOf"] = []any{inner, map[string]any{"type": "null"}}
		return inner, nil
	}
	if hasCompositionSibling(job.src) {
		if err := copyKeywords(job.dst, job.src); err != nil {
			return nil, err
		}
	}
	c.exactKey(name, []string{name})
	nextOpen := insertSorted(job.open, name)
	nextUnguarded := insertSorted(job.unguarded, name)
	job.dst["$ref"] = "#/$defs/" + c.variantKey(name, nextOpen, nextUnguarded)
	return job.dst, nil
}

// hasCompositionSibling identifies reference combinations the builder explicitly refuses.
func hasCompositionSibling(src map[string]any) bool {
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		if _, present := src[key]; present {
			return true
		}
	}
	return false
}

// exactKey returns the synthetic $defs key for the exact copy of name for one unguarded set,
// enqueuing its build once.
func (c *schemaCompiler) exactKey(name string, unguarded []string) string {
	id := c.pathID(name, nil, unguarded)
	if key, exists := c.exact[id]; exists {
		return key
	}
	key := "e" + strconv.Itoa(len(c.exact))
	c.exact[id] = key
	dst := make(map[string]any)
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
	id := c.pathID(name, open, unguarded)
	if key, exists := c.variants[id]; exists {
		return key
	}
	key := "v" + strconv.Itoa(len(c.variants))
	c.variants[id] = key
	dst := make(map[string]any)
	c.defs[key] = dst
	c.queue = append(c.queue, compileJob{
		src:       c.components[name],
		dst:       dst,
		open:      open,
		unguarded: unguarded,
	})
	return key
}

// pathID builds the variantID of a component copy and charges its bytes to pathAllowance. Its
// callers stop once the allowance is negative.
func (c *schemaCompiler) pathID(name string, open, unguarded []string) string {
	id := variantID(name, open, unguarded)
	c.pathAllowance -= len(id)
	return id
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
// forcing exact mode on if (where a cut null would decide the branch), on not, and on entries after
// the first of anyOf and oneOf; entry 0 of anyOf and oneOf, then, else, contentSchema, and every
// entry of allOf and prefixItems keep the caller's mode. enum, const, default and example values
// are data, never schemas, and stay untouched. additionalProperties, contains, propertyNames,
// unevaluatedItems and unevaluatedProperties compile exactly because the builder builds no value
// from them; items keeps the caller's mode. The caller passes exact mode for siblings of a $ref
// because the builder follows the $ref alone.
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
	for _, key := range []string{"then", "else", "contentSchema"} {
		c.enqueueSingle(src, dst, key, open, unguarded, exact)
	}
	for _, key := range []string{"if", "not"} {
		c.enqueueSingle(src, dst, key, nil, unguarded, true)
	}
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
		childDst := make(map[string]any)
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
	childDst := make(map[string]any)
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
		childDst := make(map[string]any)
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

// TestSchemaCompilerDataBudget checks the byte budgets for copied keywords and path keys.
func TestSchemaCompilerDataBudget(t *testing.T) {
	t.Parallel()
	const refs = 600
	for _, tc := range []struct {
		name string
		size int
		want error
	}{
		{"positive small component copied per path", 100, nil},
		{"negative large component copied per path", 300_000, errOutsideOracle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parts := make([]string, 0, refs+1)
			parts = append(parts, "Big: {const: "+strings.Repeat("a", tc.size)+"}")
			props := make([]string, 0, refs)
			for i := range refs {
				id := strconv.Itoa(i)
				parts = append(parts, "R"+id+": {type: object, properties: {b: {$ref: '#/components/schemas/Big'}}}")
				props = append(props, "p"+id+": {$ref: '#/components/schemas/R"+id+"'}")
			}
			spec := fmt.Sprintf(schemaDocument("{type: object, properties: {"+strings.Join(props, ", ")+"}}", "{"+strings.Join(parts, ", ")+"}"), "")
			if _, err := exampleSchema(spec); !errors.Is(err, tc.want) {
				t.Errorf("exampleSchema error = %v, want %v", err, tc.want)
			}
		})
	}
	checkCompilerDataCharge(t)
	t.Run("negative path keys past their budget", func(t *testing.T) {
		t.Parallel()
		c := newSchemaCompiler(map[string]map[string]any{"A": {"type": "integer"}})
		c.pathAllowance = 0
		if _, err := c.compile(map[string]any{"$ref": schemaPrefix + "A"}); !errors.Is(err, errOutsideOracle) {
			t.Errorf("compile error = %v, want %v", err, errOutsideOracle)
		}
	})
}

// checkCompilerDataCharge checks the exact charge of each keyword form, one byte short and exact.
func checkCompilerDataCharge(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		schema map[string]any
		cost   int
	}{
		// const: 5 + 8 for the member; the value costs 8, its string 8 + 3, its map 8 + 1 + 8.
		{"boundary data keyword", map[string]any{"const": []any{"abc", map[string]any{"k": nil}}}, 49},
		// items: 5 + 8, then the child job: type 4 + 8 and the string 8 + 6.
		{"boundary single child charged once", map[string]any{"items": map[string]any{"type": "string"}}, 39},
		// properties: 10 + 8, member a 1 + 8, then the child job 26.
		{"boundary child map charged once", map[string]any{"properties": map[string]any{"a": map[string]any{"type": "string"}}}, 53},
		// allOf: 5 + 8, two entries 16, two child jobs 52.
		{"boundary child list charged once", map[string]any{"allOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "string"}}}, 81},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for allowance, want := range map[int]error{tc.cost: nil, tc.cost - 1: errOutsideOracle} {
				c := newSchemaCompiler(nil)
				c.dataAllowance = allowance
				if _, err := c.compile(tc.schema); !errors.Is(err, want) {
					t.Errorf("compile with %d bytes = %v, want %v", allowance, err, want)
				}
			}
		})
	}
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

// walkAllowanceComponents builds an acyclic 57-component chain W0..W56 where W0..W55 each have
// 100 properties referencing W_{i+1} and W56 is {type: string}, against walkAllowance = 16384:
// one oneOf cut walk pops 1 + 56 + 56*100 + 1 = 5658 steps (> 16384/3 = 5461, < 16384), k = 3
// walks try 3*5658 = 16974 > 16384 steps, and compile converts 1 + 3 + 6 + 56*202 + 2 = 11324
// mappings (< 16384) because W0's exact and variant $defs are shared across all k properties.
func walkAllowanceComponents() map[string]map[string]any {
	const (
		levels = 56
		fanout = 100
	)
	components := make(map[string]map[string]any, levels+1)
	for i := range levels {
		nextRef := schemaPrefix + "W" + strconv.Itoa(i+1)
		props := make(map[string]any, fanout)
		for j := range fanout {
			props["p"+strconv.Itoa(j)] = map[string]any{"$ref": nextRef}
		}
		components["W"+strconv.Itoa(i)] = map[string]any{"type": "object", "properties": props}
	}
	components["W"+strconv.Itoa(levels)] = map[string]any{"type": "string"}
	return components
}

// walkAllowanceResponse builds an object response with count properties pointing at W0, either
// wrapped in {oneOf: [{$ref: W0}, {type: integer}]} or as bare $ref mappings.
func walkAllowanceResponse(count int, withOneOf bool) map[string]any {
	props := make(map[string]any, count)
	for i := range count {
		ref := map[string]any{"$ref": schemaPrefix + "W0"}
		if withOneOf {
			props["q"+strconv.Itoa(i)] = map[string]any{
				"oneOf": []any{ref, map[string]any{"type": "integer"}},
			}
			continue
		}
		props["q"+strconv.Itoa(i)] = ref
	}
	return map[string]any{"type": "object", "properties": props}
}

// oneOfRefWalkFixture builds a cyclic Self component and a 601-step exact $ref chain R0..R600
// referenced by 28 later oneOf entries (3 cut steps + 1 + 28*601 = 16832 > 16384; 635 jobs).
func oneOfRefWalkFixture() (map[string]any, map[string]map[string]any) {
	const (
		chain  = 600
		laters = 28
	)
	components := make(map[string]map[string]any, chain+2)
	components["Self"] = map[string]any{
		"type":       "object",
		"properties": map[string]any{"self": map[string]any{"$ref": schemaPrefix + "Self"}},
	}
	for i := range chain {
		components["R"+strconv.Itoa(i)] = map[string]any{"$ref": schemaPrefix + "R" + strconv.Itoa(i+1)}
	}
	components["R"+strconv.Itoa(chain)] = map[string]any{"type": "integer"}
	entries := make([]any, 0, laters+1)
	entries = append(entries, map[string]any{"$ref": schemaPrefix + "Self"})
	for range laters {
		entries = append(entries, map[string]any{"$ref": schemaPrefix + "R0"})
	}
	return map[string]any{"oneOf": entries}, components
}

// TestSchemaCompilerWalkAllowance checks that cut-reachability walks and oneOf $ref lookups share
// one maxOracleNodes step allowance across a compile.
func TestSchemaCompilerWalkAllowance(t *testing.T) {
	t.Parallel()
	t.Run("negative repeated oneOf walks exhaust the allowance", func(t *testing.T) {
		t.Parallel()
		c := newSchemaCompiler(walkAllowanceComponents())
		if _, err := c.compile(walkAllowanceResponse(3, true)); !errors.Is(err, errOutsideOracle) {
			t.Errorf("compile error = %v, want %v", err, errOutsideOracle)
		}
	})
	t.Run("boundary one oneOf walk inside the allowance", func(t *testing.T) {
		t.Parallel()
		c := newSchemaCompiler(walkAllowanceComponents())
		if _, err := c.compile(walkAllowanceResponse(1, true)); err != nil {
			t.Fatalf("compile error = %v, want nil", err)
		}
		if used := maxOracleNodes - c.walkAllowance; used != 5658 {
			t.Errorf("used walkAllowance = %d (remaining %d), want 5658", used, c.walkAllowance)
		}
	})
	t.Run("positive no oneOf leaves the allowance untouched", func(t *testing.T) {
		t.Parallel()
		c := newSchemaCompiler(walkAllowanceComponents())
		if _, err := c.compile(walkAllowanceResponse(3, false)); err != nil {
			t.Fatalf("compile error = %v, want nil", err)
		}
		if c.walkAllowance != maxOracleNodes {
			t.Errorf("walkAllowance = %d, want %d", c.walkAllowance, maxOracleNodes)
		}
	})
	t.Run("negative repeated oneOf type ref walks exhaust the allowance", func(t *testing.T) {
		t.Parallel()
		resp, components := oneOfRefWalkFixture()
		c := newSchemaCompiler(components)
		if _, err := c.compile(resp); !errors.Is(err, errOutsideOracle) {
			t.Errorf("compile error = %v, want %v", err, errOutsideOracle)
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
		{"positive ref siblings ignore nested properties", refASchema, refSiblings, `{"child":{"p":null}}`, true},
		{"positive ref siblings accept their target", refASchema, refSiblings, `{"child":{"p":{}}}`, true},
		{"positive additionalProperties beside a ref is ignored", refASchema, additional, `{"child":{"p":null}}`, true},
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
	checkOracleCutIf(t)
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

// checkOracleCutIf checks that if compiles in exact mode so a cycle cut does not flip the branch
// for null or count as a cut path in oneOf.
func checkOracleCutIf(t *testing.T) {
	t.Helper()
	ifCycle := "{A: {type: object, properties: {child: {if: " + refASchema +
		", then: {type: integer}, else: {type: 'null'}}}}}"
	ifInOneOf := "{A: {type: object, properties: {child: {oneOf: [{if: " + refASchema +
		", then: {type: integer}, else: {type: string}}, {enum: [null]}]}}}}"
	runOracleCases(t, []oracleCase{
		{"positive if cycle keeps null on the else branch", refASchema, ifCycle, `{"child":null}`, true},
		{"negative if cycle rejects an integer", refASchema, ifCycle, `{"child":1}`, false},
		{"negative if cycle object takes the then branch", refASchema, ifCycle, `{"child":{}}`, false},
		{"positive exact if in oneOf is not treated as a cut path", refASchema, ifInOneOf, `{"child":null}`, true},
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

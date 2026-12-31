// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

import {
	dump,
	JSON_SCHEMA,
	loadAll,
	nullCoreTag,
	type DumpOptions,
	type LoadOptions
} from 'js-yaml';
import { findDuplicateKeys } from './json-duplicate-keys.js';
import {
	parseRuleInput,
	toRuleInput,
	type LibraryProcessingRule,
	type LibraryProcessingRuleInput
} from './library-processing-rule.js';

export type RuleDocumentFormat = 'json' | 'yaml';

/** Upper bound on accepted document size, in UTF-16 code units. */
export const MAX_RULE_DOCUMENT_CHARS = 262_144;

// js-yaml 5 reads only the word `null` as null under JSON_SCHEMA. Without the core tag an item_id
// of `~`, `Null` or `NULL` would become an override for an item of that name.
const documentSchema = JSON_SCHEMA.withTags(nullCoreTag);

// `satisfies` makes a renamed or removed js-yaml option a type error instead of a lost limit.
// JSON_SCHEMA has no merge tag, so `<<` stays an ordinary key that the rule validator refuses;
// maxTotalMergeKeys counts only under a schema that merges.
const yamlLoadOptions = {
	schema: documentSchema,
	json: false,
	maxDepth: 32,
	maxTotalMergeKeys: 0
} satisfies LoadOptions;

const yamlDumpOptions = {
	schema: documentSchema,
	indent: 2,
	lineWidth: -1,
	noRefs: true,
	forceQuotes: true,
	sortKeys: false
} satisfies DumpOptions;

function decodeJson(text: string): unknown {
	const duplicates = findDuplicateKeys(text);
	if (duplicates.length > 0) {
		throw new Error('Duplicate JSON object keys are not allowed');
	}
	return JSON.parse(text);
}

function decodeYaml(text: string): unknown {
	const documents = loadAll(text, yamlLoadOptions);
	if (documents.length !== 1) {
		throw new Error(`Expected exactly one YAML document, found ${documents.length}`);
	}
	return documents[0];
}

/** Parse a bounded JSON or YAML document and validate it with the rule validator. */
export function readRuleDocument(
	text: string,
	format: RuleDocumentFormat
): LibraryProcessingRuleInput {
	if (text.length > MAX_RULE_DOCUMENT_CHARS) {
		throw new Error(`Rule document exceeds ${MAX_RULE_DOCUMENT_CHARS} characters`);
	}
	const value = format === 'json' ? decodeJson(text) : decodeYaml(text);
	return parseRuleInput(value);
}

/** Serialize the editable input form of a stored rule as JSON or YAML. */
export function writeRuleDocument(
	stored: LibraryProcessingRule,
	format: RuleDocumentFormat
): string {
	const input = toRuleInput(stored);
	if (format === 'json') {
		return `${JSON.stringify(input, null, 2)}\n`;
	}
	return dump(input, yamlDumpOptions);
}

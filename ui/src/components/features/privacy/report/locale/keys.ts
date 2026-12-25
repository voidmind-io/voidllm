// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

/*
 * The stable values of the report that have words of their own. Every language
 * words each of them: its maps are records over these types, so a missing one
 * does not compile.
 */

export const LANGUAGES = ['en', 'de'] as const
export const RULE_IDS = ['checksums', 'german_ids', 'names', 'ip_addresses'] as const
export const COVERAGES = ['all', 'partial', 'none', 'not_reachable'] as const
export const REASONS = [
  'ok',
  'partial',
  'pii_disabled',
  'model_private',
  'pii_filter_off',
  'mixed_off',
  'no_target',
] as const
export const ENDPOINTS = [
  'chat/completions',
  'completions',
  'embeddings',
  'rerank',
  'score',
  'images/generations',
  'audio/speech',
  'messages',
  'messages/count_tokens',
  'responses',
] as const
export const PACKS = [
  'company-forms',
  'de-cities',
  'de-firstnames',
  'de-firstnames-large',
  'en-firstnames',
  'de-surnames',
  'en-surnames',
  'de-places',
  'en-places',
] as const
export const ALWAYS_ON = ['email', 'phone', 'iban_de_compact'] as const
export const FORMAT_ONLY = ['card_digit_run', 'tax_id_digit_run'] as const
export const MODEL_TYPES = [
  'chat',
  'embedding',
  'reranking',
  'completion',
  'image',
  'audio_transcription',
  'tts',
] as const
export const SET_BY = ['global', 'org'] as const
export const STORED_FIELDS = ['org_id', 'team_id', 'model', 'type', 'hour', 'count'] as const
export const NEVER_STORED = ['original_values', 'pseudonyms', 'text', 'positions', 'request_ids'] as const

export type Language = (typeof LANGUAGES)[number]
export type RuleId = (typeof RULE_IDS)[number]
export type Coverage = (typeof COVERAGES)[number]
export type Reason = (typeof REASONS)[number]
export type Endpoint = (typeof ENDPOINTS)[number]
export type Pack = (typeof PACKS)[number]
export type AlwaysOn = (typeof ALWAYS_ON)[number]
export type FormatOnlyId = (typeof FORMAT_ONLY)[number]
export type ModelType = (typeof MODEL_TYPES)[number]
export type SetBy = (typeof SET_BY)[number]
export type StoredField = (typeof STORED_FIELDS)[number]
export type NeverStored = (typeof NEVER_STORED)[number]

/** The word for a stable value, or what `unknown` says about a value without one. */
export const lookup = (labels: Record<string, string>, value: string, unknown: (value: string) => string) =>
  Object.hasOwn(labels, value) ? labels[value] : unknown(value)

/** Names a value without words by itself. */
export const raw = (value: string) => value

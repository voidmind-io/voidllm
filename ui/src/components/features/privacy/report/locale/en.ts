// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { shortenId } from '../../../../../lib/utils'
import type { DateError } from '../../../../../lib/reportPeriod'
import { TYPE_LABELS } from '../../typeLabels'
import { lookup, raw } from './keys'
import type {
  AlwaysOn,
  Coverage,
  Endpoint,
  FormatOnlyId,
  Language,
  NeverStored,
  Pack,
  Reason,
  RuleId,
  SetBy,
  StoredField,
} from './keys'

/*
 * Every text of the data protection report page in English, with its number,
 * date and plural formatting. Another language is a second module of the type
 * ReportMessages.
 *
 * VoidLLM replaces values by pseudonyms and restores them, so the report speaks
 * of pseudonymization. A stable value this version does not know is named as
 * such and never worded as protection.
 */

const numberFormat = new Intl.NumberFormat('en-US', { maximumFractionDigits: 4 })
const num = (n: number) => numberFormat.format(n)
const count = (n: number, one: string, many = `${one}s`) => `${num(n)} ${n === 1 ? one : many}`
const list = (items: string[]) => new Intl.ListFormat('en-US').format(items)

/** "2026-12-22 14:03 UTC", independent of the reader's time zone. */
function time(iso: string): string {
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? iso : `${date.toISOString().slice(0, 16).replace('T', ' ')} UTC`
}

const rules: Record<RuleId, string> = {
  checksums: 'Checksum-verified IBANs and payment cards',
  german_ids: 'German, Swiss and Austrian identifiers',
  names: 'Person names found by rules',
  ip_addresses: 'IP addresses',
}
const rule = (id: string) => lookup(rules, id, raw)

const coverages: Record<Coverage, string> = {
  all: 'Pseudonymized',
  partial: 'Partly pseudonymized',
  none: 'Not pseudonymized',
  not_reachable: 'Not reachable',
}
const coverage = (value: string) => lookup(coverages, value, (v) => `Unknown state (${v})`)

const reasons: Record<Reason, string> = {
  ok: 'VoidLLM replaces the values by pseudonyms before it sends the text, for every destination a request can reach.',
  partial: 'For some destinations VoidLLM sends the text unchanged.',
  pii_disabled: 'Pseudonymization is switched off.',
  model_private:
    'Private address: VoidLLM does not pseudonymize for it unless the server configuration turns it on.',
  pii_filter_off: 'Pseudonymization is switched off for this destination in the server configuration.',
  mixed_off: 'VoidLLM pseudonymizes for none of the destinations, for different reasons.',
  no_target:
    'No request can reach this model, for example a wildcard entry whose providers cannot take the requested model name. It counts neither as protected nor as unprotected.',
}
const unknownReason = (value: string) =>
  `The server reports a reason this dashboard version does not know (${value}). Do not read this as protection.`
const reason = (value: string) => lookup(reasons, value, unknownReason)

const endpoints: Record<Endpoint, string> = {
  'chat/completions': 'chat completions',
  completions: 'completions',
  embeddings: 'embeddings',
  rerank: 'rerank',
  score: 'score',
  'images/generations': 'image generation',
  'audio/speech': 'speech',
  messages: 'Anthropic Messages',
  'messages/count_tokens': 'Anthropic token counting',
  responses: 'Responses',
}

const packs: Record<Pack, string> = {
  'company-forms': 'Legal forms of companies',
  'de-cities': 'Major German cities',
  'de-firstnames': 'Common German given names',
  'de-firstnames-large': 'German, Austrian and Swiss given names (large)',
  'en-firstnames': 'English-language given names',
  'de-surnames': 'German, Austrian and Swiss family names',
  'en-surnames': 'English-language family names',
  'de-places': 'Places (German names)',
  'en-places': 'Places (English names)',
}

const alwaysOn: Record<AlwaysOn, string> = {
  email: 'Email addresses',
  phone: 'Phone numbers',
  iban_de_compact: 'German IBANs written without spaces',
}

const formatOnly: Record<FormatOnlyId, string> = {
  card_digit_run: 'Every run of 13 to 19 digits counts as a payment card number, without any check',
  tax_id_digit_run: '11 digit numbers standing on their own that do not start with 0 count as tax IDs, without any check',
}

const setBy: Record<SetBy, string> = {
  global: 'Server configuration',
  org: 'Organization policy',
}

const storedFields: Record<StoredField, string> = {
  org_id: 'organization',
  team_id: 'team',
  model: 'model',
  type: 'type of value',
  hour: 'hour (UTC)',
  count: 'number of replacements',
}

const neverStored: Record<NeverStored, string> = {
  original_values: 'the replaced values',
  pseudonyms: 'the pseudonyms that replaced them',
  text: 'prompts or responses',
  positions: 'where in a text a value stood',
  request_ids: 'which request a count came from',
}

const dateErrors: {
  from: Record<'required' | 'future', string>
  to: Record<DateError, string>
} = {
  from: { required: 'Enter a start date.', future: 'The start date cannot be in the future.' },
  to: {
    required: 'Enter an end date.',
    future: 'The end date cannot be in the future.',
    before_start: 'The end date must not be before the start date.',
    too_long: 'The period must not be longer than 400 days.',
  },
}

export const en = {
  lang: 'en' as Language,

  format: { number: num, time },

  page: {
    title: 'Data protection report',
    description: 'For a data protection officer or auditor. Save it as a PDF from the print dialog.',
    back: 'Back to privacy statistics',
    print: 'Print / Save as PDF',
    csv: 'Download CSV',
    csvDone: 'CSV downloaded.',
    csvTooLarge: 'This period has too many rows for one CSV file. Choose a shorter period and try again.',
    upgrade: 'The data protection report requires a Pro or Enterprise license.',
    loading: 'Loading report',
    loadFailed: 'Failed to load the report.',
    accountFailed: 'Failed to load your account.',
    retry: 'Retry',
    busy: 'Loading',
    csvFailed: (detail: string) => detail,
    upgradeHeadline: 'This feature requires a Pro or Enterprise license',
    learnMore: 'Learn More',
    language: 'Report language',
    documentTitle: (org: string, from: string, lastDay: string) =>
      `Data protection report - ${org} - ${from} to ${lastDay}`,
  },

  picker: {
    label: 'Period',
    presets: { '30d': 'Last 30 days', '90d': 'Last 90 days' },
    from: 'From (UTC)',
    to: 'To (UTC, included)',
    apply: 'Show period',
    unknown: 'The address names an unknown period. Choose one above.',
    error: (field: 'from' | 'to', code: DateError) => lookup(dateErrors[field], code, raw),
  },

  attention: 'Please note:',

  mismatch: {
    title: 'Warning: stored policies differ or could not be read.',
    text: 'The policies stored in the database differ from the ones this server instance is enforcing, or they could not be read. This report shows what is enforced. Check the server log, then generate the report again.',
  },

  unreadable: {
    title: 'Warning: a stored policy cannot be read.',
    org: 'The organization policy cannot be read. Requests of the organization and its teams that need the filter are refused until the policy is replaced or removed. The statements about settings and models in this report describe the server configuration only.',
    teams: (n: number) =>
      `${count(n, 'team has a policy that cannot be read', 'teams have a policy that cannot be read')}. Requests of ${n === 1 ? 'that team' : 'those teams'} that need the filter are refused until the policy is replaced or removed.`,
    protection: 'The organization policy cannot be read, so requests that need the filter are refused.',
    settings: 'A policy is stored but cannot be read.',
    teamList: 'Teams with a policy that cannot be read:',
    teamsHidden: 'Team policies cannot be shown while the organization policy cannot be read.',
    incomplete: 'This list may be incomplete.',
  },

  head: {
    title: 'Data protection report',
    intro:
      'VoidLLM is a proxy between applications and language models. It can replace personal data in requests by pseudonyms before it sends them, and put the original values back into the answer. This is pseudonymization: VoidLLM can reverse it. This report shows how it is set up for one organization and what was replaced.',
    organization: 'Organization',
    period: 'Period',
    range: (from: string, to: string) => `${time(from)} up to ${time(to)}, in whole hours`,
    generated: 'Generated',
    version: 'VoidLLM version',
  },

  summary: {
    title: 'Summary',
    on: 'Pseudonymization is on for the organization.',
    off: 'Pseudonymization is off for the organization. VoidLLM sends text to the models unchanged.',
    offWithTeams: (teams: number) =>
      `Pseudonymization is off for the organization. ${count(teams, 'team turns', 'teams turn')} it on for ${teams === 1 ? 'its' : 'their'} own requests.`,
    noModels: 'No models are available to this organization.',
    external: (n: number, total: number) =>
      `${num(n)} of ${count(total, 'model')} can send unprotected text to an external provider.`,
    privateOnly: (n: number, total: number) =>
      `${num(n)} of ${count(total, 'model')} ${n === 1 ? 'passes' : 'pass'} unprotected text only to private addresses.`,
    notReachable: (n: number) =>
      `${count(n, 'model')} cannot be reached by any request and ${n === 1 ? 'counts' : 'count'} as neither protected nor unprotected.`,
    replaced: (n: number, partial: boolean) =>
      `${count(n, 'value was', 'values were')} replaced by pseudonyms in the period${partial ? ', as far as the counts are still stored' : ''}.`,
    emptyPeriod:
      'The period is empty: it contains no completed hour, so there are no counts to show. The running hour is not included.',
    beyondRetention: (days: number) =>
      `The period starts before the oldest counts that are kept. Counts are deleted after ${count(days, 'day')}, so the numbers below do not cover the whole period.`,
  },

  settings: {
    title: 'Effective settings',
    note: 'The settings this server instance enforces for the organization at the time this report was generated. The lists of terms are shown as numbers only.',
    setting: 'Setting',
    value: 'Value',
    source: 'Set by',
    on: 'On',
    off: 'Off',
    pseudonymization: 'Pseudonymization',
    rule,
    minScore: 'Name recognition: minimum confidence',
    commonWordMinScore: 'Name recognition: confidence for everyday words',
    contextRule: 'Name recognition: context rule',
    alwaysMask: 'Terms that are always replaced',
    neverMask: 'Words exempted from the name recognition model',
    noEffect: (n: number) => `${num(n)} (no effect at present)`,
    neverMaskNote:
      'The exempted words only apply to what the name recognition model finds. At present they change nothing.',
    setBy: (value: string) => lookup(setBy, value, raw),
    locked: 'Server configuration (the organization cannot switch it off)',
    version: (version: number, updatedAt?: string) =>
      `Organization policy version ${version}${updatedAt ? `, last changed ${time(updatedAt)}` : ''}.`,
    noPolicy: 'No organization policy is in force, so the server configuration applies.',
    noModel: 'Name recognition by a model is not set up, so its three settings have no effect.',
  },

  detectors: {
    title: 'What is detected besides the settings above',
    alwaysOn: 'Always detected where pseudonymization is on',
    alwaysOnItem: (id: string) => lookup(alwaysOn, id, raw),
    formatOnlyNote:
      'Some detectors only look at the shape of a number. They run where pseudonymization is on and the setting named is off. A level that turns the setting on keeps them if they run at the level above.',
    detector: 'Detector',
    condition: 'Runs while off',
    state: 'Organization settings',
    formatOnlyItem: (id: string) => lookup(formatOnly, id, raw),
    conditionItem: (families: string[]) => list(families.map(rule)),
    active: 'Running',
    inactive: 'Not running',
    pseudonymizationOff: 'Not running: pseudonymization is off',
    customPatterns: 'Custom patterns in the server configuration',
    packs: 'Word lists shipped with VoidLLM',
    pack: (id: string) => lookup(packs, id, raw),
    customLists: 'Your own word lists',
    none: 'None',
    number: num,
    listOf: list,
  },

  models: {
    title: 'Protection per model',
    note: 'A destination is a configured server or provider that a request to the model can reach, fallbacks included. Models that can send unprotected text to an external provider are listed first, then those that do so only to private addresses, then those no request can reach. Pseudonymized means that VoidLLM checks the text and replaces what it detects, not that every personal value is found.',
    truncated: (shown: number, total: number) =>
      `This list shows ${num(shown)} of ${num(total)} models. The numbers in the summary cover all of them.`,
    empty: 'No models are available to this organization.',
    model: 'Model',
    type: raw,
    status: 'Status',
    explanation: 'Explanation',
    wildcard: 'wildcard: every model name that matches this pattern',
    fallbacks: (names: string[]) => `Falls back to: ${names.join(', ')}`,
    coverage,
    reason,
    unknownReason,
    unchanged: (n: number, total: number) =>
      `${num(n)} of ${count(total, 'destination')} ${n === 1 ? 'receives' : 'receive'} the text unchanged.`,
    where: (external: number, internal: number) => {
      const parts: string[] = []
      if (external > 0) parts.push(`${num(external)} external`)
      if (internal > 0) parts.push(`${num(internal)} at ${internal === 1 ? 'a private address' : 'private addresses'}`)
      return `Unprotected ${external + internal === 1 ? 'destination' : 'destinations'}: ${parts.join(', ')}.`
    },
    ifTeam: (value: string) => `Where a team turns pseudonymization on: ${coverage(value)}.`,
  },

  teams: {
    title: 'Teams with their own policy',
    none: 'No team has its own policy in force. Every team follows the organization settings.',
    note: 'A team policy adds settings on top of the organization policy.',
    truncated: (shown: number, total: number) => `This list shows ${num(shown)} of ${num(total)} teams.`,
    team: 'Team',
    state: 'Pseudonymization',
    adds: 'Adds to the organization settings',
    nothing: 'Nothing',
    turnsOn: 'Turns pseudonymization on',
    alsoDetects: (id: string) => `Also detects: ${rule(id)}`,
    minScore: (value: number) => `Name recognition from confidence ${num(value)}`,
    commonWordMinScore: (value: number) => `Everyday words as names from confidence ${num(value)}`,
    alwaysMask: (n: number) => `${count(n, 'additional term is', 'additional terms are')} always replaced`,
  },

  counts: {
    title: 'Replaced values',
    none: 'No values were replaced in this period. This does not show that no personal data was sent.',
    total: (n: number) => `${count(n, 'replacement')} in total.`,
    type: 'Type of value',
    typeName: (id: string) => lookup(TYPE_LABELS, id, raw),
    team: 'Team',
    model: 'Model',
    replacements: 'Replacements',
    teamsTruncated: (shown: number) => `Only the ${num(shown)} teams with the most replacements are listed.`,
    modelsTruncated: (shown: number) => `Only the ${num(shown)} models with the most replacements are listed.`,
    deleted: (name: string) => `${name} (deleted)`,
  },

  teamName: (team: { team_id: string; name: string }) => {
    if (team.name !== '') return team.name
    return team.team_id === '' ? 'No team' : `Unnamed team (${shortenId(team.team_id)})`
  },

  nameModel: {
    title: 'Name recognition model',
    none: (nameRules: boolean) =>
      `No model for recognizing names is set up. ${nameRules ? 'Names are only found by rules and word lists.' : 'The name rules are off, so names are found by word lists and term lists only, or not at all if there are none.'}`,
    model: 'Model',
    custom: 'A model provided by the operator of this installation',
    unknownSource: (source: string) => `Unknown kind of model (reported as: ${source})`,
    unnamed: 'Not named by the server',
    digest: 'Digest',
    runsAs: 'Runs as',
    runsAsValue: (value: string) => {
      if (value === 'process_group') return 'A helper process started by VoidLLM'
      if (value === 'own_service') return 'A separate service'
      return `Unknown (reported as: ${value})`
    },
    note: 'This says that the model is set up, not that it was running during the period.',
  },

  counted: {
    title: 'What is counted',
    unit: (value: string) =>
      lookup({ replaced_values: 'Each value that was replaced by a pseudonym.' }, value, raw),
    repeats: (counted: boolean): string =>
      counted
        ? 'A value that occurs several times, or is sent again, is counted each time.'
        : 'A repeated value is counted once.',
    requests: (value: string) =>
      lookup(
        { forwarded_successful: 'Only requests that were forwarded to a model and succeeded.' },
        value,
        raw,
      ),
    bucket: (value: string) =>
      lookup(
        { utc_hour: 'Counts are kept per hour, in UTC. The running hour is not part of a report.' },
        value,
        raw,
      ),
    basis: (value: string) =>
      lookup(
        {
          configured_model_entry:
            'Under the configured model entry, which for a wildcard model is the pattern.',
        },
        value,
        raw,
      ),
    accuracy: (value: string) =>
      lookup(
        { best_effort: 'Counts are best effort: under heavy load some can be lost.' },
        value,
        (v) => `The server describes the accuracy of the counts as: ${v}.`,
      ),
    inFlight:
      'Counts are written with a delay, so replacements from requests processed shortly before this report was made can still be missing and appear in a later export.',
    stored: (fields: string[]) =>
      `Stored per count: ${fields.map((f) => lookup(storedFields, f, raw)).join(', ')}.`,
    retention: (days: number) =>
      days === 0
        ? 'Retention: counts are kept without a time limit.'
        : `Retention: counts are deleted after ${count(days, 'day')}.`,
  },

  neverStored: {
    title: 'What is never stored',
    item: (value: string) => lookup(neverStored, value, raw),
  },

  limits: {
    title: 'What this report does not prove',
    time: 'It describes the configuration when it was generated, not at the time of the requests in the period. Policies, models and licenses may have changed in between.',
    detection:
      'A count shows that values were replaced, not that every value was found. Zero replacements do not mean that no personal data was sent.',
    pseudonymized:
      'Pseudonymized does not cover what detection misses, reasoning blocks that pass through unchanged, or how a provider handles the data.',
    targets: (basis: string) =>
      lookup(
        {
          configured_targets:
            'Destinations are the configured ones and their fallbacks, not a record of where a single request went.',
        },
        basis,
        (v) => `The server describes the basis of the destinations as: ${v}.`,
      ),
    addresses:
      'Private or external is judged only by the address in the configured URL. An egress proxy behind it or an internal DNS name is not considered.',
    endpoints: (paths: string[]) =>
      `The status of a model covers these text endpoints: ${list(paths.map((p) => lookup(endpoints, p, raw)))}. It says nothing about others.`,
    wildcard:
      'A model name that matches a wildcard entry can be answered by another entry, through an alias or a more specific name.',
    fileUploads: (covered: boolean): string =>
      covered ? 'The server reports that file uploads are covered.' : 'File uploads are not checked.',
    mcp: (covered: boolean): string =>
      covered
        ? 'The server reports that tool calls over MCP are covered.'
        : 'Tool calls over MCP are not covered.',
    running:
      'Name recognition that is set up may not have been running. While it is down, a request is not sent to a destination that needs it, but a destination without pseudonymization, for example a fallback, can still receive the text unchanged.',
    instance: 'It reflects this server instance. Other instances can be configured differently.',
    legal:
      'It is not a certificate and no legal assessment. The software is designed to support GDPR compliance work.',
  },
}

export type ReportMessages = typeof en

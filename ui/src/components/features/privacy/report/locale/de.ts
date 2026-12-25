// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { shortenId } from '../../../../../lib/utils'
import type { DateError } from '../../../../../lib/reportPeriod'
import type { TypeId } from '../../typeLabels'
import type { ReportMessages } from './en'
import { lookup, raw } from './keys'
import type {
  AlwaysOn,
  Coverage,
  Endpoint,
  FormatOnlyId,
  ModelType,
  NeverStored,
  Pack,
  Reason,
  RuleId,
  SetBy,
  StoredField,
} from './keys'

/*
 * The texts of the data protection report in German, for a data protection
 * officer or auditor. They say exactly what the English texts say, in the terms
 * of the DSGVO.
 */

const numberFormat = new Intl.NumberFormat('de-DE', { maximumFractionDigits: 4 })
const num = (n: number) => numberFormat.format(n)
const count = (n: number, one: string, many: string) => `${num(n)} ${n === 1 ? one : many}`
const list = (items: string[]) => new Intl.ListFormat('de-DE').format(items)

/** "22.12.2026" for a day written as YYYY-MM-DD. */
const day = (iso: string) => iso.split('-').reverse().join('.')

/** "22.12.2026, 14:03 UTC", independent of the reader's time zone. */
function time(iso: string): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return iso
  const utc = date.toISOString()
  return `${day(utc.slice(0, 10))}, ${utc.slice(11, 16)} UTC`
}

const rules: Record<RuleId, string> = {
  checksums: 'IBANs und Zahlungskarten mit geprüfter Prüfziffer',
  german_ids: 'Deutsche, Schweizer und österreichische Kennnummern',
  names: 'Durch Regeln gefundene Personennamen',
  ip_addresses: 'IP-Adressen',
}
const rule = (id: string) => lookup(rules, id, raw)

const coverages: Record<Coverage, string> = {
  all: 'Pseudonymisiert',
  partial: 'Teilweise pseudonymisiert',
  none: 'Nicht pseudonymisiert',
  not_reachable: 'Nicht erreichbar',
}
const coverage = (value: string) => lookup(coverages, value, (v) => `Unbekannter Status (${v})`)

const reasons: Record<Reason, string> = {
  ok: 'VoidLLM ersetzt die Werte vor dem Versand des Textes durch Pseudonyme, bei jedem Empfänger, den eine Anfrage erreichen kann.',
  partial: 'An einige Empfänger sendet VoidLLM den Text unverändert.',
  pii_disabled: 'Die Pseudonymisierung ist ausgeschaltet.',
  model_private:
    'Private Adresse: VoidLLM pseudonymisiert dafür nicht, sofern die Serverkonfiguration es nicht einschaltet.',
  pii_filter_off: 'Die Pseudonymisierung ist für diesen Empfänger in der Serverkonfiguration ausgeschaltet.',
  mixed_off: 'VoidLLM pseudonymisiert bei keinem der Empfänger, aus unterschiedlichen Gründen.',
  no_target:
    'Keine Anfrage kann dieses Modell erreichen, zum Beispiel bei einem Platzhaltereintrag, dessen Anbieter den angefragten Modellnamen nicht annehmen können. Es zählt weder als geschützt noch als ungeschützt.',
}
const unknownReason = (value: string) =>
  `Der Server nennt einen Grund, den diese Version der Oberfläche nicht kennt (${value}). Das ist nicht als Schutz zu werten.`
const reason = (value: string) => lookup(reasons, value, unknownReason)

const modelTypes: Record<ModelType, string> = {
  chat: 'Chat',
  embedding: 'Embeddings',
  reranking: 'Reranking',
  completion: 'Textvervollständigung',
  image: 'Bildgenerierung',
  audio_transcription: 'Transkription',
  tts: 'Sprachausgabe',
}

const endpoints: Record<Endpoint, string> = {
  'chat/completions': 'Chat Completions',
  completions: 'Completions',
  embeddings: 'Embeddings',
  rerank: 'Rerank',
  score: 'Score',
  'images/generations': 'Bildgenerierung',
  'audio/speech': 'Sprachausgabe',
  messages: 'Anthropic Messages',
  'messages/count_tokens': 'Anthropic-Token-Zählung',
  responses: 'Responses',
}

const packs: Record<Pack, string> = {
  'company-forms': 'Rechtsformen von Unternehmen',
  'de-cities': 'Große deutsche Städte',
  'de-firstnames': 'Häufige deutsche Vornamen',
  'de-firstnames-large': 'Deutsche, österreichische und Schweizer Vornamen (umfangreich)',
  'en-firstnames': 'Englischsprachige Vornamen',
  'de-surnames': 'Deutsche, österreichische und Schweizer Familiennamen',
  'en-surnames': 'Englischsprachige Familiennamen',
  'de-places': 'Orte (deutsche Schreibweise)',
  'en-places': 'Orte (englische Schreibweise)',
}

const alwaysOn: Record<AlwaysOn, string> = {
  email: 'E-Mail-Adressen',
  phone: 'Telefonnummern',
  iban_de_compact: 'Deutsche IBANs ohne Leerzeichen',
}

const formatOnly: Record<FormatOnlyId, string> = {
  card_digit_run: 'Jede Folge von 13 bis 19 Ziffern zählt ohne jede Prüfung als Zahlungskartennummer',
  tax_id_digit_run:
    'Alleinstehende 11-stellige Zahlen, die nicht mit 0 beginnen, zählen ohne jede Prüfung als steuerliche Kennnummer',
}

const typeNames: Record<TypeId, string> = {
  NAME: 'Personennamen',
  ORG: 'Organisationen',
  LOCATION: 'Orte',
  EMAIL: 'E-Mail-Adressen',
  PHONE: 'Telefonnummern',
  IBAN: 'IBANs',
  CREDIT_CARD: 'Zahlungskarten',
  TAX_ID: 'Steuerliche Kennnummern',
  IP_ADDRESS: 'IP-Adressen',
  NATIONAL_ID: 'Nationale Kennnummern',
  CUSTOM: 'Eigene Begriffe',
  OTHER: 'Sonstiges',
}

const setBy: Record<SetBy, string> = {
  global: 'Serverkonfiguration',
  org: 'Richtlinie der Organisation',
}

const storedFields: Record<StoredField, string> = {
  org_id: 'Organisation',
  team_id: 'Team',
  model: 'Modell',
  type: 'Art des Werts',
  hour: 'Stunde (UTC)',
  count: 'Anzahl der Ersetzungen',
}

const neverStored: Record<NeverStored, string> = {
  original_values: 'die ersetzten Werte',
  pseudonyms: 'die Pseudonyme, die an ihre Stelle getreten sind',
  text: 'Prompts (Eingaben an das Modell) oder Antworten',
  positions: 'die Stelle, an der ein Wert in einem Text stand',
  request_ids: 'die Anfrage, aus der eine Zählung stammt',
}

const dateErrors: {
  from: Record<'required' | 'future', string>
  to: Record<DateError, string>
} = {
  from: {
    required: 'Ein Startdatum ist erforderlich.',
    future: 'Das Startdatum darf nicht in der Zukunft liegen.',
  },
  to: {
    required: 'Ein Enddatum ist erforderlich.',
    future: 'Das Enddatum darf nicht in der Zukunft liegen.',
    before_start: 'Das Enddatum darf nicht vor dem Startdatum liegen.',
    too_long: 'Der Zeitraum darf höchstens 400 Tage umfassen.',
  },
}

export const de: ReportMessages = {
  lang: 'de',

  format: { number: num, time },

  page: {
    title: 'Datenschutzbericht',
    description:
      'Für Datenschutzbeauftragte und Prüfende. Über den Druckdialog lässt sich der Bericht als PDF speichern.',
    back: 'Zurück zur Datenschutzstatistik',
    print: 'Drucken / Als PDF speichern',
    csv: 'CSV herunterladen',
    csvDone: 'CSV-Datei heruntergeladen.',
    csvTooLarge:
      'Dieser Zeitraum hat zu viele Zeilen für eine CSV-Datei. Bitte mit einem kürzeren Zeitraum erneut versuchen.',
    upgrade: 'Der Datenschutzbericht erfordert eine Pro- oder Enterprise-Lizenz.',
    loading: 'Bericht wird geladen',
    loadFailed: 'Der Bericht konnte nicht geladen werden.',
    accountFailed: 'Das eigene Konto konnte nicht geladen werden.',
    retry: 'Erneut versuchen',
    busy: 'Wird geladen',
    // The server words its errors in English only.
    csvFailed: () => 'Die CSV-Datei konnte nicht heruntergeladen werden.',
    upgradeHeadline: 'Diese Funktion erfordert eine Pro- oder Enterprise-Lizenz',
    learnMore: 'Mehr erfahren',
    language: 'Sprache des Berichts',
    documentTitle: (org: string, from: string, lastDay: string) =>
      `Datenschutzbericht - ${org} - ${day(from)} bis ${day(lastDay)}`,
  },

  picker: {
    label: 'Zeitraum',
    presets: { '30d': 'Letzte 30 Tage', '90d': 'Letzte 90 Tage' },
    from: 'Von (UTC)',
    to: 'Bis (UTC, inkl.)',
    apply: 'Anzeigen',
    unknown: 'Die Adresse nennt einen unbekannten Zeitraum. Oben steht eine Auswahl bereit.',
    error: (field: 'from' | 'to', code: DateError) => lookup(dateErrors[field], code, raw),
  },

  attention: 'Bitte beachten:',

  mismatch: {
    title: 'Warnung: Die gespeicherten Richtlinien weichen ab oder konnten nicht gelesen werden.',
    text: 'Die in der Datenbank gespeicherten Richtlinien weichen von denen ab, die diese Serverinstanz durchsetzt, oder sie konnten nicht gelesen werden. Dieser Bericht zeigt, was durchgesetzt wird. Zuerst das Serverprotokoll prüfen, dann den Bericht erneut erstellen.',
  },

  unreadable: {
    title: 'Warnung: Eine gespeicherte Richtlinie kann nicht gelesen werden.',
    org: 'Die Richtlinie der Organisation kann nicht gelesen werden. Anfragen der Organisation und ihrer Teams, die den Filter benötigen, werden abgelehnt, bis die Richtlinie ersetzt oder entfernt wird. Die Angaben zu Einstellungen und Modellen in diesem Bericht beschreiben nur die Serverkonfiguration.',
    teams: (n: number) =>
      `${count(n, 'Team hat eine Richtlinie, die', 'Teams haben eine Richtlinie, die')} nicht gelesen werden kann. Anfragen ${n === 1 ? 'dieses Teams' : 'dieser Teams'}, die den Filter benötigen, werden abgelehnt, bis die Richtlinie ersetzt oder entfernt wird.`,
    protection: 'Die Richtlinie der Organisation kann nicht gelesen werden, daher werden Anfragen abgelehnt, die den Filter benötigen.',
    settings: 'Eine Richtlinie ist gespeichert, kann aber nicht gelesen werden.',
    teamList: 'Teams mit nicht lesbarer Richtlinie:',
    teamsHidden: 'Die Richtlinien der Teams können nicht angezeigt werden, solange die Richtlinie der Organisation nicht lesbar ist.',
    incomplete: 'Diese Liste ist möglicherweise unvollständig.',
  },

  head: {
    title: 'Datenschutzbericht',
    intro:
      'VoidLLM ist ein Proxy zwischen Anwendungen und Sprachmodellen. Er kann personenbezogene Daten in Anfragen vor dem Versand durch Pseudonyme ersetzen und in der Antwort die ursprünglichen Werte wieder einsetzen. Das ist eine Pseudonymisierung: VoidLLM kann sie umkehren. Dieser Bericht zeigt, wie sie für eine Organisation eingerichtet ist und was ersetzt wurde.',
    organization: 'Organisation',
    period: 'Zeitraum',
    range: (from: string, to: string) => `${time(from)} bis ${time(to)}, in vollen Stunden`,
    generated: 'Erstellt am',
    version: 'VoidLLM-Version',
  },

  summary: {
    title: 'Zusammenfassung',
    on: 'Die Pseudonymisierung ist für die Organisation eingeschaltet.',
    off: 'Die Pseudonymisierung ist für die Organisation ausgeschaltet. VoidLLM sendet Text unverändert an die Modelle.',
    offWithTeams: (teams: number) =>
      `Die Pseudonymisierung ist für die Organisation ausgeschaltet. ${count(teams, 'Team schaltet sie für seine eigenen Anfragen ein', 'Teams schalten sie für ihre eigenen Anfragen ein')}.`,
    noModels: 'Dieser Organisation stehen keine Modelle zur Verfügung.',
    external: (n: number, total: number) =>
      `${num(n)} von ${count(total, 'Modell', 'Modellen')} ${n === 1 ? 'kann' : 'können'} ungeschützten Text an einen externen Anbieter senden.`,
    privateOnly: (n: number, total: number) =>
      `${num(n)} von ${count(total, 'Modell', 'Modellen')} ${n === 1 ? 'gibt' : 'geben'} ungeschützten Text nur an private Adressen weiter.`,
    notReachable: (n: number) =>
      `${count(n, 'Modell ist', 'Modelle sind')} durch keine Anfrage erreichbar und ${n === 1 ? 'zählt' : 'zählen'} weder als geschützt noch als ungeschützt.`,
    replaced: (n: number, partial: boolean) =>
      `Im Zeitraum ${n === 1 ? 'wurde 1 Wert durch ein Pseudonym' : `wurden ${num(n)} Werte durch Pseudonyme`} ersetzt${partial ? ', soweit die Zählungen noch gespeichert sind' : ''}.`,
    emptyPeriod:
      'Der Zeitraum ist leer: Er enthält keine abgeschlossene Stunde, daher gibt es keine Zählungen. Die laufende Stunde ist nicht enthalten.',
    beyondRetention: (days: number) =>
      `Der Zeitraum beginnt vor den ältesten noch gespeicherten Zählungen. Zählungen werden nach ${count(days, 'Tag', 'Tagen')} gelöscht. Die folgenden Zahlen decken daher nicht den gesamten Zeitraum ab.`,
  },

  settings: {
    title: 'Wirksame Einstellungen',
    note: 'Die Einstellungen, die diese Serverinstanz zum Zeitpunkt der Berichtserstellung für die Organisation durchsetzt. Die Begriffslisten werden nur als Anzahl angegeben.',
    setting: 'Einstellung',
    value: 'Wert',
    source: 'Festgelegt durch',
    on: 'Ein',
    off: 'Aus',
    pseudonymization: 'Pseudonymisierung',
    rule,
    minScore: 'Namenserkennung: Mindestkonfidenz',
    commonWordMinScore: 'Namenserkennung: Konfidenz für Alltagswörter',
    contextRule: 'Namenserkennung: Kontextregel',
    alwaysMask: 'Begriffe, die immer ersetzt werden',
    neverMask: 'Ausnahmewörter für das Modell zur Namenserkennung',
    noEffect: (n: number) => `${num(n)} (derzeit ohne Wirkung)`,
    neverMaskNote:
      'Die Ausnahmewörter gelten nur für Funde des Modells zur Namenserkennung. Derzeit ändern sie nichts.',
    setBy: (value: string) => lookup(setBy, value, raw),
    locked: 'Serverkonfiguration (für die Organisation nicht abschaltbar)',
    version: (version: number, updatedAt?: string) =>
      `Richtlinie der Organisation, Version ${version}${updatedAt ? `, zuletzt geändert am ${time(updatedAt)}` : ''}.`,
    noPolicy: 'Es gilt keine Richtlinie der Organisation, daher gilt die Serverkonfiguration.',
    noModel:
      'Eine Namenserkennung durch ein Modell ist nicht eingerichtet, daher sind ihre drei Einstellungen ohne Wirkung.',
  },

  detectors: {
    title: 'Was über die obigen Einstellungen hinaus erkannt wird',
    alwaysOn: 'Bei eingeschalteter Pseudonymisierung immer erkannt',
    alwaysOnItem: (id: string) => lookup(alwaysOn, id, raw),
    formatOnlyNote:
      'Einige Erkennungen prüfen nur die Form einer Zahl. Sie laufen, wenn die Pseudonymisierung eingeschaltet und die genannte Einstellung ausgeschaltet ist. Schaltet eine Ebene die Einstellung ein, bleiben diese Erkennungen erhalten, sofern sie auf der Ebene darüber laufen.',
    detector: 'Erkennung',
    condition: 'Läuft, wenn ausgeschaltet',
    state: 'Stand in der Organisation',
    formatOnlyItem: (id: string) => lookup(formatOnly, id, raw),
    conditionItem: (families: string[]) => list(families.map(rule)),
    active: 'Läuft',
    inactive: 'Läuft nicht',
    pseudonymizationOff: 'Läuft nicht: Pseudonymisierung ist ausgeschaltet',
    customPatterns: 'Eigene Muster in der Serverkonfiguration',
    packs: 'Mit VoidLLM ausgelieferte Wortlisten',
    pack: (id: string) => lookup(packs, id, raw),
    customLists: 'Eigene Wortlisten',
    none: 'Keine',
    number: num,
    listOf: list,
  },

  models: {
    title: 'Schutz je Modell',
    note: 'Ein Empfänger ist ein konfigurierter Server oder Anbieter, den eine Anfrage an das Modell erreichen kann, Ausweichziele eingeschlossen. Zuerst stehen die Modelle, die ungeschützten Text an einen externen Anbieter senden können, dann jene, die das nur an private Adressen tun, dann jene, die keine Anfrage erreichen kann. „Pseudonymisiert“ bedeutet, dass VoidLLM den Text prüft und ersetzt, was erkannt wird, nicht, dass jeder personenbezogene Wert gefunden wird.',
    truncated: (shown: number, total: number) =>
      `Diese Liste zeigt ${num(shown)} von ${count(total, 'Modell', 'Modellen')}. Die Zahlen in der Zusammenfassung umfassen alle.`,
    empty: 'Dieser Organisation stehen keine Modelle zur Verfügung.',
    model: 'Modell',
    type: (value: string) => lookup(modelTypes, value, raw),
    status: 'Status',
    explanation: 'Erläuterung',
    wildcard: 'Platzhaltereintrag: jeder Modellname, der zu diesem Muster passt',
    fallbacks: (names: string[]) => `Weicht aus auf: ${names.join(', ')}`,
    coverage,
    reason,
    unknownReason,
    unchanged: (n: number, total: number) =>
      `${num(n)} von ${count(total, 'Empfänger', 'Empfängern')} ${n === 1 ? 'erhält' : 'erhalten'} den Text unverändert.`,
    where: (external: number, internal: number) => {
      const parts: string[] = []
      if (external > 0) parts.push(`${num(external)} extern`)
      if (internal > 0) {
        parts.push(`${num(internal)} an ${internal === 1 ? 'einer privaten Adresse' : 'privaten Adressen'}`)
      }
      return `${external + internal === 1 ? 'Ungeschützter' : 'Ungeschützte'} Empfänger: ${parts.join(', ')}.`
    },
    ifTeam: (value: string) => `Wo ein Team die Pseudonymisierung einschaltet: ${coverage(value)}.`,
  },

  teams: {
    title: 'Teams mit eigener Richtlinie',
    none: 'Für kein Team gilt eine eigene Richtlinie. Alle Teams folgen den Einstellungen der Organisation.',
    note: 'Die Richtlinie eines Teams ergänzt die Richtlinie der Organisation um weitere Einstellungen.',
    truncated: (shown: number, total: number) =>
      `Diese Liste zeigt ${num(shown)} von ${count(total, 'Team', 'Teams')}.`,
    team: 'Team',
    state: 'Pseudonymisierung',
    adds: 'Zusätzlich zu den Einstellungen der Organisation',
    nothing: 'Nichts',
    turnsOn: 'Schaltet die Pseudonymisierung ein',
    alsoDetects: (id: string) => `Erkennt zusätzlich: ${rule(id)}`,
    minScore: (value: number) => `Namenserkennung ab Konfidenz ${num(value)}`,
    commonWordMinScore: (value: number) => `Alltagswörter als Namen ab Konfidenz ${num(value)}`,
    alwaysMask: (n: number) =>
      `${count(n, 'zusätzlicher Begriff wird', 'zusätzliche Begriffe werden')} immer ersetzt`,
  },

  counts: {
    title: 'Ersetzte Werte',
    none: 'In diesem Zeitraum wurden keine Werte ersetzt. Das belegt nicht, dass keine personenbezogenen Daten gesendet wurden.',
    total: (n: number) => `${count(n, 'Ersetzung', 'Ersetzungen')} insgesamt.`,
    type: 'Art des Werts',
    typeName: (id: string) => lookup(typeNames, id, raw),
    team: 'Team',
    model: 'Modell',
    replacements: 'Ersetzungen',
    teamsTruncated: (shown: number) =>
      `Aufgeführt sind nur die ${num(shown)} Teams mit den meisten Ersetzungen.`,
    modelsTruncated: (shown: number) =>
      `Aufgeführt sind nur die ${num(shown)} Modelle mit den meisten Ersetzungen.`,
    deleted: (name: string) => `${name} (gelöscht)`,
  },

  teamName: (team: { team_id: string; name: string }) => {
    if (team.name !== '') return team.name
    return team.team_id === '' ? 'Ohne Team' : `Unbenanntes Team (${shortenId(team.team_id)})`
  },

  nameModel: {
    title: 'Modell zur Namenserkennung',
    none: (nameRules: boolean): string =>
      `Es ist kein Modell zur Erkennung von Namen eingerichtet. ${nameRules ? 'Namen werden nur durch Regeln und Wortlisten gefunden.' : 'Die Namensregeln sind ausgeschaltet. Namen werden daher nur durch Wortlisten und Begriffslisten gefunden, oder gar nicht, wenn es keine gibt.'}`,
    model: 'Modell',
    custom: 'Ein Modell, das die betreibende Stelle dieser Installation bereitstellt',
    unknownSource: (source: string) => `Unbekannte Art von Modell (gemeldet als: ${source})`,
    unnamed: 'Vom Server nicht benannt',
    digest: 'Prüfsumme (Digest)',
    runsAs: 'Betrieb',
    runsAsValue: (value: string) => {
      if (value === 'process_group') return 'Hilfsprozess, den VoidLLM startet'
      if (value === 'own_service') return 'Eigener Dienst'
      return `Unbekannt (gemeldet als: ${value})`
    },
    note: 'Diese Angabe besagt, dass das Modell eingerichtet ist, nicht, dass es im Zeitraum lief.',
  },

  counted: {
    title: 'Was gezählt wird',
    unit: (value: string) =>
      lookup({ replaced_values: 'Jeder Wert, der durch ein Pseudonym ersetzt wurde.' }, value, raw),
    repeats: (counted: boolean) =>
      counted
        ? 'Ein Wert, der mehrfach vorkommt oder erneut gesendet wird, zählt jedes Mal.'
        : 'Ein wiederholter Wert zählt einmal.',
    requests: (value: string) =>
      lookup(
        { forwarded_successful: 'Nur Anfragen, die an ein Modell weitergeleitet wurden und erfolgreich waren.' },
        value,
        raw,
      ),
    bucket: (value: string) =>
      lookup(
        { utc_hour: 'Gezählt wird je Stunde, in UTC. Die laufende Stunde ist nicht Teil eines Berichts.' },
        value,
        raw,
      ),
    basis: (value: string) =>
      lookup(
        {
          configured_model_entry:
            'Gezählt wird unter dem konfigurierten Modelleintrag, bei einem Platzhaltereintrag unter dem Muster.',
        },
        value,
        raw,
      ),
    accuracy: (value: string) =>
      lookup(
        {
          best_effort:
            'Die Zählungen sind nicht garantiert vollständig: Unter hoher Last können einige verloren gehen.',
        },
        value,
        (v) => `Der Server beschreibt die Genauigkeit der Zählungen als: ${v}.`,
      ),
    inFlight:
      'Zählungen werden mit Verzögerung gespeichert. Ersetzungen aus Anfragen, die kurz vor der Erstellung dieses Berichts verarbeitet wurden, können daher noch fehlen und in einem späteren Export erscheinen.',
    stored: (fields: string[]) =>
      `Je Zählung gespeichert: ${fields.map((f) => lookup(storedFields, f, raw)).join(', ')}.`,
    retention: (days: number) =>
      days === 0
        ? 'Speicherdauer: Zählungen werden ohne zeitliche Begrenzung aufbewahrt.'
        : `Speicherdauer: Zählungen werden nach ${count(days, 'Tag', 'Tagen')} gelöscht.`,
  },

  neverStored: {
    title: 'Was nie gespeichert wird',
    item: (value: string) => lookup(neverStored, value, raw),
  },

  limits: {
    title: 'Was dieser Bericht nicht belegt',
    time: 'Er beschreibt die Konfiguration zum Zeitpunkt seiner Erstellung, nicht zum Zeitpunkt der Anfragen im Zeitraum. Richtlinien, Modelle und Lizenzen können sich dazwischen geändert haben.',
    detection:
      'Eine Zählung zeigt, dass Werte ersetzt wurden, nicht, dass jeder Wert gefunden wurde. Auch wenn nichts ersetzt wurde, können personenbezogene Daten gesendet worden sein.',
    pseudonymized:
      'Der Status „Pseudonymisiert“ umfasst nicht, was die Erkennung übersieht, Reasoning-Blöcke, die unverändert durchgereicht werden, oder den Umgang eines Anbieters mit den Daten.',
    targets: (basis: string) =>
      lookup(
        {
          configured_targets:
            'Die Empfänger sind die konfigurierten samt ihren Ausweichzielen, kein Protokoll darüber, wohin eine einzelne Anfrage ging.',
        },
        basis,
        (v) => `Der Server beschreibt die Grundlage der Empfänger als: ${v}.`,
      ),
    addresses:
      'Ob privat oder extern, wird nur anhand der Adresse in der konfigurierten URL beurteilt. Ein dahinterliegender ausgehender Proxy oder ein interner DNS-Name wird nicht berücksichtigt.',
    endpoints: (paths: string[]) =>
      `Der Status eines Modells bezieht sich auf diese Text-Endpunkte: ${list(paths.map((p) => lookup(endpoints, p, raw)))}. Über andere sagt er nichts aus.`,
    wildcard:
      'Ein Modellname, der zu einem Platzhaltereintrag passt, kann von einem anderen Eintrag beantwortet werden, über einen Alias oder einen genaueren Namen.',
    fileUploads: (covered: boolean) =>
      covered ? 'Der Server meldet, dass Datei-Uploads erfasst sind.' : 'Datei-Uploads werden nicht geprüft.',
    mcp: (covered: boolean) =>
      covered
        ? 'Der Server meldet, dass Tool-Aufrufe über MCP erfasst sind.'
        : 'Tool-Aufrufe über MCP sind nicht erfasst.',
    running:
      'Eine eingerichtete Namenserkennung muss nicht gelaufen sein. Solange sie ausgefallen ist, wird eine Anfrage nicht an Empfänger gesendet, die sie benötigen. Ein Empfänger ohne Pseudonymisierung, zum Beispiel ein Ausweichziel, kann den Text aber weiterhin unverändert erhalten.',
    instance:
      'Er gibt den Stand dieser Serverinstanz wieder. Andere Instanzen können anders konfiguriert sein.',
    legal:
      'Er ist weder ein Zertifikat noch eine rechtliche Bewertung. Die Software soll die Einhaltung der DSGVO unterstützen.',
  },
}

---
title: "PII Pseudonymization"
description: "Opt-in identifier pseudonymization for outbound prompts - what it protects, what it does not"
section: security
order: 3
---
<a id="pii-anonymization"></a>

# PII Pseudonymization

VoidLLM can replace personal identifiers in outbound prompts with deterministic pseudonyms before the request reaches an external provider, and restore the original values in the response. The provider never sees the real identifier; your client sees its own data unchanged.

This is **pseudonymization, not anonymization**, as the GDPR uses the terms (Art. 4(5)). The mapping between pseudonyms and original values exists only in the memory of the VoidLLM process while the request is handled; it is not stored. The pseudonyms are derived from a secret of your installation, the organization id, the type and the value, so whoever has the secret together with the organization id and the type can check whether a known value belongs to a pseudonym, and the text around a pseudonym can still point to a person. Pseudonymized data can therefore still be personal data, and the rules for personal data can still apply to what the provider receives.

This is **opt-in and off by default** (`settings.pii.enabled`).

> **Status: early / beta.** The feature is new and still evolving. Detection is rules (regular expressions with check digits, context words and name rules) plus word lists, and, as an opt-in beta, a name model (see [Model detection](#model-detection-ner-beta)). Without the model, coverage is finite: a name the rules and lists do not reach is sent in clear text. The zero-knowledge and fail-closed properties described here are implemented and tested, including against live provider endpoints, but the feature has limited production mileage. Treat it as a strong reduction of re-identification risk, not as a completed privacy guarantee, and validate it against your own data before relying on it.

## What changes when you upgrade

If you already run with `settings.pii.enabled: true`, a new release changes what is detected **without any config change**. Read this before upgrading.

- **More is replaced.** The rule families `checksums`, `german_ids` and `names` are on by default. New things get replaced: IBANs of every country, German identifiers (postal codes and license plates next to a cue word, tax numbers, ID card and passport numbers, doctor and insurance numbers), and person names found by the name rules (`Herr Müller`, `Jens Schwarzkopf`, `mein Name ist ...`, names in email addresses). Prompts that were forwarded unchanged before can now contain pseudonyms such as `PII_NM_...`, and models may comment on them.
- **Some numbers are replaced less.** A 13-19 digit number that fails the Luhn check, with no card grouping and no cue word such as "Kreditkarte", is no longer treated as a card. An 11 digit number that fails the Steuer-IdNr check digit is no longer a tax ID unless a cue word stands next to it. Phone number matches cut out of a longer digit run or behind a digit-hyphen structure (`2024-0815-001`) are no longer replaced; `Tel/0170-1234567` still is.
- **Token id input is refused.** Requests that send token ids or prompt embeddings instead of text no longer reach a destination the PII filter applies to: they get `400 token_input_not_anonymizable` unless a destination without the filter can serve them. LangChain's embeddings client does this by default, see [Per-model behavior](#per-model-behavior).
- **More requests are refused** where the PII filter applies: rerank and score requests with images in their documents, and requests with PII in the name of an unknown top-level field.
- **With `german_ids: false`**, 11 digit numbers that do not start with 0 are now replaced as tax IDs also while `checksums` is on. Organization and team policies that turn a rule family on no longer stop what was replaced before (see [Levels only add](#levels-only-add)).
- **Phone numbers with a space after `+49`** (`+49 170 1234567`) are now found; they were not before.
- **IP addresses stay off** unless you set `rules.ip_addresses: true`.
- **To keep the earlier behavior**, set all three switches to `false`:

```yaml
settings:
  pii:
    rules:
      checksums: false
      german_ids: false
      names: false
```

- **Check what is active.** At startup the log has one line, `pii filter enabled`, with the flags `checksums`, `german_ids`, `names`, `ip_addresses`, `system_hint` and the number of custom patterns. It never contains any content. Earlier versions logged `pii anonymization enabled`; adjust log filters or alerts that match on that text.
- The word lists (`gazetteer.packs`) are unchanged and stay opt-in by name.

> **Read the [limits](#what-it-does-not-protect) section before enabling this.** Identifier pseudonymization is frequently misunderstood, and the wrong mental model creates false confidence.

## How it works

```
client                    VoidLLM                     provider
  |                          |                            |
  |-- "Call Tina about   --->|                            |
  |    the invoice"          |-- "Call PII_NM_4f2c9a... ->|
  |                          |    about the invoice"      |
  |                          |                            |
  |                          |<-- "I called PII_NM_4f2c9a..."
  |<-- "I called Tina"  <----|                            |
```

1. The request body is scanned in memory for known identifier patterns.
2. Each match is replaced with a pseudonym: `PII_<2-char type>_<24 hex>` (31 characters).
3. The body with the pseudonyms goes upstream. The mapping exists only in RAM, for the lifetime of the request.
4. Pseudonyms in the response - including streamed content and tool-call arguments - are replaced with the original values before the response reaches the client. A value is escaped for the place it stands in, so a JSON body, tool arguments and a structured output stay valid. Only pseudonyms issued for this request are replaced; any other string of the same shape is passed on unchanged.

Pseudonyms are derived as `HMAC-SHA256(secret, orgID || type || normalized value)`. They are stable: the same value always yields the same pseudonym within an organization, so multi-turn conversations stay coherent without storing any mapping.

Nothing is persisted. No prompt content, no PII, and no pseudonyms are ever written to the database, logs, or traces.

### Escaped and nested text

Text often carries other text in serialized form: a tool result that holds a JSON document, a log line with a pasted request, a document inside a document. There a line break is the two characters `\n` and an umlaut can be `\u00fc`. Every scanned string that contains a backslash is therefore searched as it is and with the JSON escapes decoded (`\n`, `\r`, `\t`, `\b`, `\f`, `\"`, `\\`, `\/`, `\uXXXX`), level by level, up to 8 levels. A request with text that is escaped more deeply is rejected with `422`. A name that the name rules learn anywhere in the string, from a title, a cue or an email address, is masked wherever any reading of the string shows it. The value is replaced where it stands and everything around it stays byte for byte; its pseudonym is the one of the decoded value, so it is the same as in plain text. The detection model receives only the fully decoded text.

A backslash can also be part of the text, as in a Windows path. `\n`, `\t` and the other escapes of control characters are treated as literal when the run of text around them (up to the next space or quote) holds a backslash that is no JSON escape (`C:\Users\tina`). Where the whole run can be read as escapes (`DOMAIN\tom`), both readings are possible and the first letter after the backslash can stay outside the pseudonym. A lone half of a surrogate pair (`\ud800`) reads as a replacement character, not as part of a word. Other encodings (`\x41`, HTML entities, URL encoding, Base64) are not decoded.

## What it does not protect

**This is an identifier firewall, not a confidentiality firewall.** It removes the link between a statement and a named person. It does not make the statement itself private.

Consider:

> "Tina has been diagnosed with hepatitis."

The provider receives:

> "PII_NM_4f2c9a1be07d35ac8b61e02d has been diagnosed with hepatitis."

The provider still learns that **someone has that diagnosis** - health data, a special category under GDPR Article 9. It only fails to learn **who**. In most sensitive sentences the name is the least sensitive part.

Three further limits worth internalizing:

- **You are not anonymous.** The API key, account, organization, and billing identity are known to the provider. Only identifiers of third parties *mentioned in the text* are masked.
- **Stable pseudonyms allow pseudonymous profiling.** Determinism is required for multi-turn coherence, but it also means a provider can accumulate everything ever said about `PII_NM_cb0aaf...` across requests - a dossier without a name attached.
- **Coverage is finite.** Only what the detectors recognize is masked. Everything else passes through in clear text.
- **Native endpoints, replayed reasoning:** Anthropic `thinking` blocks and OpenAI `reasoning` items are signed or encrypted and cannot be rewritten. They are checked for originals and structured identifiers only, so a name that exists only in replayed reasoning (and nowhere else in the request) is not detected.
- **Native endpoints, reasoning shows pseudonyms:** Anthropic `thinking` and OpenAI `reasoning` content is signed or encrypted by the provider and the client sends it back unchanged, so it cannot be restored. Clients see pseudonyms in reasoning text and summaries. This is a design decision, not a bug.
- **Pseudonyms this request did not issue:** a pseudonym from an earlier turn that the model echoes, or one it makes up, is not restored. On every endpoint it reaches the client unchanged.
- **Identifiers and numbers:** structural values are not scanned: ids (such as `id`, `tool_call_id` and `call_id`), roles, types, and tool and function names. On chat, completion, embedding, rerank and score requests JSON numbers are not scanned either, so a phone number or tax ID sent as a number reaches the provider. Native endpoints check numbers as described below.
- **Native endpoints, numbers:** a number inside JSON (a tool input or tool output) cannot be replaced by a string pseudonym without changing its type. A payment card number (checksum-validated, timestamps excluded) is rejected with `422` wherever it appears. Any other structured identifier (tax ID, phone, IBAN digits and so on) is rejected only when the key names it (for example `steuer_id`, `phone`, `iban`, `card`). Numeric ids, timestamps, ports, sizes and durations pass. Numbers with fewer than 7 digits are not checked. A structured identifier in an object key is rejected as well. Replayed reasoning is checked for originals and structured identifiers except IP addresses (a model often writes `127.0.0.1` or `192.168.0.1`); name detection is never applied to it.

If you need the *statement* withheld, pseudonymization is the wrong tool. Do not send the prompt to an external provider at all - route it to a self-hosted model instead.

## What is detected

Detection runs in three layers. All of them run in memory on every string of a request and add microseconds to a few milliseconds (see [Performance](#performance)).

### Structured identifiers (rules, always on when PII is enabled)

| Type | Code | Detected | Validation |
|---|---|---|---|
| Email | `EM` | `local@domain.tld`, with letters of other alphabets such as `müller` or `.рф`, see [Email addresses](#email-addresses) | none |
| Phone | `PH` | German formats (`+49` with or without a space after the country code, the area code with a slash such as `030/12345678`), international numbers with any country code (`+41 79 123 45 67`, `+33 (0)4 67 05 44 12`, `+49 (30) 1234567`, `+1 (212) 555-0142`) German numbers with a parenthesized area code (`(030) 12345678`), no-break and narrow no-break spaces as separators, and an extension (`030 123456 x123`, `ext. 77`, `Durchwahl 12`, `tel:+41-79-123-45-67;ext=77`). A North American number without `+1` (`(212) 555-0142`, `212-555-0142`, `212.555.0142`) is reported only next to a cue word (phone, tel, Telefon, call, mobile, fax, Handy, ...), because such digit groups look like order numbers; the cue may also follow the number (`(212) 555-0142 (phone)`), and a dotted version number is never a phone number | must not be cut out of a longer digit run; a number with `+` needs 8 to 15 digits (11 or more without separators, so `+20230215` and `+1700000000` are no phone numbers) and is not a date (`+2024-12-20`) or part of a decimal number. When the match runs into following digits (`+49 30 12345678 2024`), the longest prefix that ends at a separator is used |
| IBAN | `IB` | German IBANs always; with `rules.checksums`, IBANs of all 88 IBAN registry countries, compact or in groups of four | mod 97 check and the country's registered length; a German IBAN with a wrong check digit is still reported |
| Credit card | `CC` | 13-19 digits, compact or in groups | with `rules.checksums`. A bare digit run is a card only when it passes Luhn, starts with a real card prefix (2221-2720, 3, 4, 5, 6) and is no plausible Unix timestamp (10 or 13 digits between 2000 and 2100); other numbers, such as UATP cards, need a cue word like "Kreditkarte" or "UATP". A number in card grouping (4-4-4-4 or 4-6-5 with spaces) that passes Luhn is a card whatever its prefix; one that fails Luhn is masked only with a card prefix. A hyphenated number whose first group is a year (`2024-0815-0001-0023`) is a reference. A trailing group behind a comma or slash is cut off. A trailing 3-4 digit group behind a space is cut off only when a CVV, CVC or Prüfziffer label follows; without a label a valid number of up to 19 digits stays whole, because masking too much is the safer error. When two numbers follow each other, both are found. A Luhn-valid 16 digit run with a card prefix is a card, so a rare order number is masked as one |
| Tax ID (Steuer-IdNr) | `TX` | 11 digits | with `rules.german_ids`: ISO 7064 check digit and digit-repeat rule; a failed check needs a cue word |
| IP address | `IP` | IPv4 and IPv6, including compressed forms (`2001::1`, `fe80::1`) and an IPv4 tail (`64:ff9b::192.0.2.1`); not loopback, unspecified or broadcast | off by default (`rules.ip_addresses`). A dotted number next to a version cue (`version`, `release`, `build`, `AssemblyVersion`) is not an address unless an address cue (`client IP:`, `address`, `host`) stands as close or closer. C++ scope operators (`A::B`) are not addresses. Private ranges (10/8, 172.16/12, 192.168/16) are masked only next to an address cue |

#### Email addresses

The part before the `@` may hold the letters `a-z`, digits and `.`, `_`, `%`, `+`, `-`; the domain may hold letters, digits, `.` and `-`. Letters, marks and digits of other alphabets count in both parts (`jörg.müller@example.com`, `anna@müller-bau.de`, Greek, Cyrillic, Arabic, Hindi, Korean and so on), in composed and in decomposed Unicode form, also when spelled with JSON escapes. The last part of the domain has at least two letters and is either all `a-z` or has no `a-z` at all, so that `anna@example.com으로` masks exactly the address.

Limits:

- **Scripts written without spaces** (Han, Hiragana, Katakana, Thai, Lao, Khmer, Myanmar) end an address, so that `请联系anna@example.com谢谢` masks exactly the address. An address that uses these scripts itself (`田中@example.com`, `anna@例え.jp`, `.中国`) is not found, or only in the part that follows them.
- **Text of another alphabet written directly against an address** counts as part of it: a word before the `@` part without a space, or, after a last part without `a-z` (`.рф`, `.한국`), a word ending. The same holds for a full stop directly followed by such a word. The address is still masked, but the pseudonym covers the attached text as well and differs from the one of the address alone.
- A last part that **mixes `a-z` with other letters** (`.vermögensberatung`) is found only up to the `a-z` letters before the first other one; the rest of that part stays in the text. The two Unicode forms end at different places: the composed `ö` gives `a@firma.verm`, the decomposed one `a@firma.vermö`.
- In serialized text, a **full stop between an escaped character and an address** (`\n.anna@example.com`) is taken into the address, so its pseudonym differs from the one of the address alone.

Where an address overlaps another finding, for example a card or phone number written directly against it, both are replaced together by one pseudonym, so that no part of either is left in the text.

With `rules.german_ids` (default on) these German identifiers are added. They are ported from Presidio's German recognizers (MIT, see the `NOTICE` file):

| Type | Code | What | Check |
|---|---|---|---|
| `DE_TAX_NUMBER` | `TN` | Steuernummer: `123/456/78901` style and the 13 digit federal form, which starts with the state prefix of the federal tax office number (10, 11, 21-24, 26-28, 30-32, 40, 41, or 5 and 9 for NRW and Bavaria) | format; the 13 digit form needs a cue word ("Steuernummer") |
| `DE_SOCIAL_SECURITY` | `SS` | Rentenversicherungsnummer, `12345678A123` | birth date range and check digit |
| `DE_KFZ` | `KZ` | license plate, `M XY 999`, `HH-AB-1234E` | needs a cue word ("Kennzeichen", "Fahrzeug", ...) |
| `DE_ID_CARD` | `ID` | Personalausweis number: nine characters (letters `CFGHJKLMNPRTVWXYZ` and digits, may end in a letter), or ten characters with the check digit as printed in the machine readable zone, also at the start of a passport MRZ field (`C26311T473D<<...`); the old format `T` plus 8 digits | the ten character form is checked with the ICAO 9303 check digit. The nine character number printed on the card has no check digit and needs a cue word ("Personalausweis", "Ausweisnummer") |
| `DE_PASSPORT` | `PP` | Reisepass number, same nine or ten character forms | as for the ID card, cue words "Reisepass", "Passnummer", "passport" |
| `DE_PLZ` | `PZ` | postal code, 5 digits | needs a cue word ("PLZ", "Straße", "Adresse", ...) |
| `DE_HANDELSREGISTER` | `HR` | `HRA 12345`, `HRB 123456` | format |
| `DE_VAT_ID` | `VA` | USt-IdNr, `DE123456789`, also with separators | check digit (heuristic: a failure keeps the match) |
| `DE_LANR` | `LN` | Lebenslange Arztnummer, 9 digits | check digit and a cue word |
| `DE_BSNR` | `BN` | Betriebsstättennummer, 9 digits | needs a cue word |
| `DE_HEALTH_INSURANCE` | `HI` | Krankenversichertennummer, letter and 9 digits | check digit and a cue word |
| `DE_FUEHRERSCHEIN` | `FS` | driving license number, 11 characters | needs a cue word |

The same option enables two Swiss identifiers and one Austrian one. The Swiss ones need no cue word, because the check digit is required:

| Type | Code | What | Check |
|---|---|---|---|
| `CH_AHV` | `AH` | AHV number (Swiss social security number), `756.9217.0769.85`, with dots, spaces, no-break spaces or compact, also after a hyphen (`AHV-756...`) | starts with 756 and has a valid EAN-13 check digit; a number that fails is not reported |
| `CH_UID` | `UI` | company identification number, `CHE-100.155.212`, with an optional `MWST`, `TVA` or `IVA` suffix that is part of the span | mod 11 check digit; a number that fails is not reported (so the layout example `CHE-123.456.789` is left alone) |

The Austrian number is weaker evidence, because ten digit runs are common, so it needs a cue word:

| Type | Code | What | Check |
|---|---|---|---|
| `AT_SVNR` | `AS` | Austrian social security number (Versicherungsnummer), ten digits, usually `1237 010180` | check digit at position 4 (weights 3, 7, 9, 0, 5, 8, 4, 2, 1, 6, modulo 11) and a birth date part with a day 01-31 and a month 01-12. **A cue word is required** (`SVNR`, `VSNR`, `SV-Nummer`, `Versicherungsnummer`, `Sozialversicherung`, `e-card`, ...); without one a valid number is left alone |

**Cue words (context reinforcement).** A weak pattern, such as a bare five digit number, is reported only when a cue word stands within the five words before it. "10115" alone is left alone, "PLZ: 10115" and "Hauptstraße 5, 10115 Berlin" are replaced. A valid check digit together with a cue word counts as the strongest evidence. Cue words shorter than five characters must match a whole word (a quote, bracket, colon, comma or equals sign ends a word, as in `{"note":"PLZ 14288"}`), longer ones may be part of a compound ("Hauptstraße" contains "straße"). The cue words are the ones of the Presidio recognizers, plus address cues for the postal code and payment cues for IBAN and card numbers.

### Name rules (on by default, `rules.names`)

The name rules never report "a capitalized word". German capitalizes every noun, so a capital letter is no evidence. A name is reported only when a rule has an anchor:

1. **Salutation or title, then a name.** `Herr`, `Frau`, `Familie`, `Hr.`, `Fr.`, `Dr.`, `Prof.`, `Dipl.-Ing.`, `Dr. rer. nat.`, `Mr`, `Mrs`, `Ms`, `Mx`, `Sir`, `Dame` and job titles such as `Doktor`, `Direktor` can be chained (`Frau Prof. Dr. Okonkwo`). The salutation itself is not replaced, only the name. Up to four words in total follow, including hyphenated names and particles: `Herr von Neumann`, `Frau Müller-Lüdenscheidt`. Short acronyms in capitals without a full stop (`MS`, `HR`, `MR`) count as a salutation only when a known given name or family name follows, so `MS SQL Server` and `HR API` are left alone.
2. **Known given name, then a capitalized word.** `Jens Schwarzkopf`, `Anna-Lena Berger`, `Karl von der Heide`, `John O'Callaghan`. The given name must be in the small built-in list of about 800 common given names (the 400 most frequent German and the 400 most frequent English ones) or in a selected pack. A given name that is also an ordinary word (Art, Frank, Will) only counts when a family name from a pack follows it, so `Art Gallery` is left alone.
3. **Cue phrases.** Names in capitals (`Ansprechpartner: ANNA MÜLLER`) are found after the strong and person cues only. Strong cues: `mein Name ist`, `ich heiße`, `my name is`, `Vorname:`, `Nachname:`, `Ansprechpartner:`, `Kunde:`, `Patient:`, `z. Hd.`, `gez.`, `i. A.`. The generic labels `Name:`, `Kontakt:`, `Contact:` need a known name. Greetings and sign-offs (`Hallo Anna`, `Dear Priya`, `Mit freundlichen Grüßen` / `Kind regards` followed by a name line) need a known given or family name, except a sign-off line of two or more capitalized words, which is taken as a name.
4. **Names in email addresses.** `jens.schwarzkopf@example.com`: when a part of the local part is a known given or family name, the address's name parts are also replaced elsewhere in the same text (`Schwarzkopf ruft zurück`). The address itself is replaced as an email.
5. **Same name again.** Once a name is found, every other occurrence of its parts in the same text is replaced too.

Sentence starts are handled: a given or family name from a pack never matches on its own at the start of a sentence. The rules may still use a sentence start as part of an anchored match.

What the name rules cannot do: find a name that has no anchor and is not in any list. They also cannot tell a person from a work that contains a name: `Frau Holle`, `Herr der Ringe` style references, `Mr. Bean` or a street named after a person are replaced or left alone depending on the wording, never by meaning. Treat this as a known limit. `Er hat mit Okonkwo gesprochen` is not detected. The rules work per string; a name found in one message is not carried over to other messages of the same request. The first occurrence of a name in each message needs its own anchor.

**Known limits of rule-based name detection.** A given name that is also an ordinary word and a capitalized noun after it cannot be told apart from a first name and family name without a family name list: `Tom Bericht` and `Peter Principle` are masked as names, and `Christian Müller` is left alone when the family name pack is loaded, because `Christian` is word-primary. A family name found this way does not mask its other occurrences. NER planned.

### Gazetteer (separately opt-in)

Term lists matched against the text. Matching of the small packs is whole-token and case-insensitive, except that terms of up to 3 characters written entirely in uppercase (such as "AB", "AG" or "LLC") are matched with exact case so that ordinary words like "ab" are left alone; this includes short names you write in all caps in your own lists (for example "LI"), while mixed-case terms such as "Ltd" or "Oy" stay case-insensitive. The larger packs below are matched per word and only when the word is capitalized, not at a sentence start, and not an ordinary word.

| Pack | Content | Terms | Embedded size (gzip / unpacked) |
|---|---|---|---|
| `company-forms` | legal forms (GmbH, AG, Ltd, ...) | 65 | plain text, 1 KB |
| `de-cities` | curated major German cities | 127 | plain text, 3 KB |
| `de-firstnames` | curated common German given names | 243 | plain text, 4 KB |
| `de-firstnames-large` | given names of German, Austrian, Swiss persons (Wikidata) | 4,063 + 497 evidence only | 14 KB / 35 KB |
| `en-firstnames` | given names of US, UK, Irish, Canadian, Australian, NZ persons | 4,162 + 941 | 16 KB / 37 KB |
| `de-surnames` | family names, at least 3 bearers (DE/AT/CH) | 17,917 + 3,500 | 67 KB / 180 KB |
| `en-surnames` | family names, at least 10 bearers (US/UK/IE/CA/AU/NZ) | 8,604 + 2,454 | 35 KB / 87 KB |
| `de-places` | settlements in DE/AT/CH with at least 5,000 inhabitants, plus world cities of 1 million or more (German names) | 3,685 | 18 KB / 43 KB |
| `en-places` | settlements in US/UK/IE/CA/AU/NZ with at least 50,000 inhabitants, plus world cities of 1 million or more | 2,993 | 15 KB / 48 KB |

The four Wikidata name packs and two place packs come from Wikidata, which is public domain (CC0). They are generated by `scripts/genpiipacks` and embedded gzip-compressed (about 165 KB in the binary). They are decompressed only when a pack is selected in `settings.pii.gazetteer.packs`; with the gazetteer off or no such pack selected nothing is unpacked, and loading all six takes about 12 ms and 2.3 MB of heap.

**Collision filter.** A name that is also an ordinary German or English word (Koch, Fischer, Bauer, Braun, Will, Mark) would otherwise be replaced wherever it appears. The packs mark such names with `~` (the "evidence only" numbers above). They never match on their own, but the name rules still use them: `Herr Koch` and `Mark Zuckerberg`-style matches work, `Der Koch kommt später` is left alone. The filter is built from German and English words in Wikidata lexemes (CC0), plus a short hand-written list of weekdays and months. It errs on the side of marking: some ordinary given names (for example Sabine) are also lexeme nouns and therefore need a known family name next to them.

**Known limits of the structured rules.** These are heuristic gaps that are documented, not planned fixes:

- A zero-padded build or ticket id after a letter and a hyphen (`build-00000001`) can match the phone pattern.
- With `rules.ip_addresses` on, `server_version: 1.2.3.4` (a version cue that is not one of the known words) and C++ names such as `ADC1::A0` can be reported as IP addresses. This is why IP detection is opt-in.
- Lower case ID card and passport numbers are accepted only after an explicit label such as "Reisepass" or "Personalausweis".

Not detected, by design: free-form facts, diagnoses, street addresses without a postal code, dates of birth, non-German identifier formats other than IBAN and card numbers, and anything else without a pattern or list entry.

## Model detection (NER, beta)

The rules and lists find names by wording and by lists. A model finds names, organizations and places by how they are used in a sentence, so it also catches a name that no list knows and no salutation announces. It is **off by default** and a **beta**. It adds to the rules; it never replaces them.

### Activation

By default (`settings.pii.ner.mode: managed`, free in every edition) VoidLLM starts the helper `voidllm-ner` itself and talks to it over a private Unix socket. With an Enterprise license the helper can also run as its own container, next to VoidLLM (`sidecar`) or as a central service (`remote`); see [Three ways to run it](../pii-ner.md#three-ways-to-run-it) and [Helper as its own service](../configuration.md#helper-as-its-own-service). For these two modes the download, cache and process handling described here happen in the helper, not in VoidLLM. Without the license VoidLLM still starts, and requests that need detection are refused with `503` `pii_detector_license_required`; they are not sent on with rules only. In managed mode you need the helper binary and the ONNX Runtime library; how to build and obtain them is described in [NER detection helper](../pii-ner.md). The model is chosen by id from a built-in catalog and is downloaded once, on first activation. Models are not part of any image. Then:

```yaml
settings:
  pii:
    enabled: true
    ner:
      enabled: true
      model: distilbert-multilingual-ner-int8   # default; or gliner-multi-pii-v1
      ort_dir: /opt/onnxruntime/lib             # directory with libonnxruntime.so
```

The catalog models:

| Id | Kind | License | Use |
|---|---|---|---|
| `distilbert-multilingual-ner-int8` (default) | token classification, INT8 | AFL-3.0 | CPU; labels `PERSON`, `ORG`, `LOCATION`; about 140 MB |
| `gliner-multi-pii-v1` | GLiNER, fp32 | Apache-2.0 | best quality, mainly for a GPU; labels `PERSON`, `ORG`, `LOCATION`, `ADDRESS`; about 1.2 GB |

For the trade-off between missed names and wrongly masked words, see [Which model to choose](../pii-ner.md#which-model-to-choose).

#### Where the model comes from

Each catalog model is a signed OCI artifact on `ghcr.io/voidmind-io/models/<id>`, built from a pinned upstream revision by the `models` workflow of this repository. VoidLLM has no run time dependency on Hugging Face. The binary carries the manifest digest of every model and the SHA-256 and size of every file. The download works like this:

1. VoidLLM asks `ghcr.io` for an anonymous pull token, then fetches the manifest **by its pinned digest** and the files by their digests. Nothing is fetched by tag.
2. Every blob is checked against its digest while it is written, and against the hash and size in the catalog. File names come from the catalog only, never from the registry. A file larger than its catalog size is refused.
3. The files are written to a temporary directory inside the cache and moved to `<cache>/<id>@sha256-<digest>/` with one rename. An aborted or failed download leaves no model directory. Failed requests are retried with backoff.
4. **On every start**, the files of a cached model are hashed again and compared with the catalog, and a directory with a missing, changed or additional file is removed and fetched again. Measured here, hashing the 1.16 GB GLiNER file takes about 0.8 s, and the whole DistilBERT model about 60 ms (warm file cache; a cold disk takes longer).

5. **The helper checks what it loads.** VoidLLM passes the model hash of the catalog (`-expect-model-sha`) to the helper, which hashes the files it opens, before and after it creates its inference sessions, and refuses to start on a mismatch (`model_hash_mismatch`). A model directory swapped after VoidLLM verified it is therefore not served. In addition VoidLLM refuses a cache directory that is not owned by you, that group or others can write to, or whose parents can be replaced by someone else (a parent writable by group or others, or owned by another user; a sticky directory such as `/tmp` is accepted only for a private `0700` cache directory), and a model directory that is a symlink. Resolvers of the same cache serialize on a lock file.

The digest is the trust anchor and is part of the signed VoidLLM binary, so VoidLLM needs no signature library for this. The cosign signature of the artifact is for you: see [Verify a model](#verify-a-model).

The helper starts after the model is verified. While the model downloads, `/readyz` reports `"pii_detector": "down"` and no request is sent to a destination the PII filter applies to, the same fail-closed behavior as a helper that is down: a destination without the filter, for example a fallback, can still serve the request with the text unchanged, otherwise the answer is `503`. A registry error is retried with a delay that starts at 30 s and doubles up to 10 minutes; a failed integrity check is not retried and leaves the detector down until you fix the cause and restart. A catalog model whose digest is not pinned in the running build cannot be downloaded: VoidLLM refuses to start and names `model_dir` as the alternative.

#### Cache, mirror and offline use

- **`model_cache_dir`** is where models are kept. Default: a `ner-models` directory next to the SQLite file, otherwise `voidllm/ner-models` in the user cache directory. It is created with mode `0700`; VoidLLM refuses a directory that group or others can write to.
- **`registry`** replaces the host `ghcr.io`, for an internal mirror such as Harbor. The repository path (`voidmind-io/models/<id>`) and the digest stay the same, so mirror the artifact with `oras copy` or `crane copy` by digest. The token endpoint of the mirror must be on the mirror host. `HTTPS_PROXY` and `NO_PROXY` apply.
- **Offline**: `voidllm ner pull --model <id> --dir <path>` downloads and verifies a model into `<path>`, in the same layout the server uses. Copy that directory to the offline host and set `model_cache_dir` to it. The server looks for `<id>@sha256-<digest>` in it, hashes every file against the catalog at start, and never reaches the network when they match.
- **Custom model**: `model_dir` (with `model_file` and `model_kind`) uses a model directory you provide instead of a catalog model. It is exclusive with `model`; the helper loads it as before, and neither the download nor the catalog checks apply. You are responsible for that model and its license.

#### Verify a model

```bash
cosign verify \
  --certificate-identity-regexp '^https://github.com/voidmind-io/voidllm/\.github/workflows/models\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/voidmind-io/models/distilbert-multilingual-ner-int8@sha256:<digest>
```

The digests are in `internal/pii/ner/modelstore/catalog.json`. The licenses and sources of the models are in the `NOTICE` file of the repository and in the `NOTICE.txt` layer of every artifact.

Every key is listed in the [configuration reference](../configuration.md#pii-pseudonymization). With a local `model_dir`, VoidLLM refuses to start when the helper cannot start (wrong path, no model, no ONNX Runtime); with a catalog model the helper starts in the background as described above, and a failure leaves the detector down with a fixed reason in the log (`not_published`, `integrity`, `storage`, `registry`, `gpu_unavailable`, `helper_start`). The helper's status codes such as `model_load_failed`, `ort_unavailable` or `gpu_unavailable` are logged, never its own output. At start it asks the helper which labels its model supports and drops the others from the request: the default labels `PERSON`, `ORG`, `LOCATION` and `ADDRESS` become `PERSON`, `ORG` and `LOCATION` for DistilBERT, which has no address label. The log names the dropped labels.

### What it detects

| Model label | Replaced as | Pseudonym |
|---|---|---|
| `PERSON` | `NAME` | `PII_NM_...` |
| `ORG` | `ORG` | `PII_OR_...` |
| `LOCATION` | `LOCATION` | `PII_LO_...` |
| `ADDRESS` | `ADDRESS` | `PII_AD_...` |

Rules always run, and the model spans are added to theirs. Where a model span overlaps a checksum validated or structured identifier (IBAN, card number, phone, email, the German, Swiss and Austrian identifiers), the identifier keeps its type and the model span gives up the overlapping bytes, so an IBAN is never relabeled as a name. Every name the model finds in one text of a request is also replaced, as the exact same word sequence, in every other text of that request; a name the model caught in one message and missed in another would let the provider link the two.

How a request is processed: the request body is walked once to collect every text (chat, `/v1/messages` and `/v1/responses` alike), the texts that were not checked recently go to the helper in one call (large requests are split into at most four concurrent calls), and the values found by the rules and by the model are then replaced in the body. Hops without the PII filter (for example a private vLLM) never touch the helper.

### Latency

Measured on a desktop CPU with the INT8 DistilBERT model, one request at a time and default workers: about 25 ms for 1 KB of text, about 0.4 s for 10 KB and about 1.4 s for 50 KB. The first request of a conversation pays this for the whole history; later requests do not (see the cache below). The default `timeout` of 2 s covers the whole model call of a request, so a first request with a very long history can exceed it and fails closed (below). Raise `timeout` if your prompts are long. The time is exported as `voidllm_pii_ner_duration_seconds`.

### Busy helper

The helper admits a fixed number of requests at once (4 per worker, 16 on a GPU) and answers the next one with `busy` immediately. VoidLLM does not refuse your request for that: the call waits in a queue inside VoidLLM and is sent again when there is room, in all three modes. This takes up short load peaks, including a large request that is split into several calls.

- **How long:** at most for the time left of `pii.ner.timeout`, which covers the whole model call of a request, waiting included. When it runs out, the request is refused as described under [Fail closed](#fail-closed). There is no separate setting.
- **Order:** approximately first come, first served. New calls join behind the waiting ones, but the helper admits whoever reaches it first, and other instances share a remote service. The queue is shared by all organizations of an instance; there is no fairness between them. A finished call lets the next one try; the first in line also asks again about every 50 ms, because a detection service can be shared by several VoidLLM instances.
- **Limits:** 64 waiting calls and 64 MiB of waiting text per VoidLLM instance. A call beyond either is refused at once. Waiting texts are held in memory only, like any request in progress.
- **Refusals while waiting:** a call that waits is refused when the helper goes down or is restarted, when the license ends and when VoidLLM shuts down. Waiting itself never makes VoidLLM probe or restart the helper.

Waiting absorbs peaks, it adds no capacity. Under a load that stays above what the helper can do, requests take longer, then run out of time and are refused, and part of the helper's work goes into requests that run out of time while it is on them. `voidllm_pii_ner_wait_total{result}` counts the calls that waited: `waited` (the call succeeded after a wait), `timed_out` (the timeout ran out) and `full` (too many were already waiting). Waits that the client canceled are not counted, and neither are waits that ended in another error. A rising `timed_out` or `full` means the helper needs more workers, a GPU or a longer `timeout`.

### Cache

A conversation sends its whole history with every request. The cache remembers, per organization, which texts were already checked, so each turn checks only the new messages. Without it every turn would pay for the full history again.

- **What is stored:** for each text, the offsets, types and scores of its spans, nothing else. Never the text.
- **Key:** an HMAC-SHA256 fingerprint over the organization, the model hash (which covers the ONNX file, the tokenizer and config files and the decoding settings, see [NER detection helper](../pii-ner.md)), the label set (each label length prefixed), the minimum score and the text, with a key derived from the installation key by HKDF under its own purpose string. Organizations never share entries, and a model change or helper restart with another model misses implicitly because the model hash is part of the key.
- **Where:** memory only, never written to disk, with a lifetime (`cache.ttl`, default 10 minutes) that every use extends, up to six times `cache.ttl` counted from when the entry was stored (1 hour by default), and an entry cap (`cache.max_entries`, default 100,000, least recently used first). A running conversation is therefore checked again once an hour, not every `cache.ttl`. Expired entries are removed from the cache about when they expire, without waiting for another request.
- **Privacy reasoning:** this is a deliberate exception to the rule that VoidLLM keeps no data about content between requests. A fingerprint cannot be reversed into text without the secret, and the spans alone reveal only where an entity sits in a text of unknown content. The cache is lost on restart. Turn it off with `cache.enabled: false` if you do not accept even that; every request then checks all of its texts. Note that pseudonyms are deterministic per organization, so an unchanged history yields identical output on every request and provider prompt caches stay valid either way.

### Fail closed

If the helper is down, too slow, answers with an error, or returns anything that violates the contract, a request is not sent to a destination the PII filter applies to. If no destination without the filter can serve it, it gets `503` with code `pii_detector_unavailable` and the fixed message `PII detection is temporarily unavailable`. VoidLLM never falls back to rules only, because that would quietly claim a model was active. Every span the helper returns is validated (index in range, offsets inside the text and on character boundaries, a requested label, a score from `min_score` to 1, a bounded number of spans); one violation fails the whole request. A hop without the PII filter is served as before. The helper must be up for every request that needs the filter, even when no text of it is worth sending to the model (for example a single character) and even when every text is in the cache: VoidLLM checks the last known state of the helper first and answers `503` while it is down, so a warm cache never hides an outage.

**This is per hop, not for the whole request.** If a model has a fallback deployment or model with `pii_filter: false`, a request that failed with `pii_detector_unavailable` on a filtered hop can still be served by that hop, in clear text, because you allowed unfiltered traffic to that deployment explicitly. Only when no such hop exists does the client see the `503`. If that is not what you want, do not set `pii_filter: false` on a fallback of a filtered model.

`/readyz` on both ports reports `503` with `"pii_detector": "down"` while NER is enabled and the helper is not ready, so a load balancer can send traffic to an instance whose helper works. The exception is a central helper (`mode: remote`), which all instances share: there `/readyz` answers `200` with `"status": "ok"`, `"pii_detector": "down"` and the reason, only the requests that need detection are refused with `503`, and the API, the UI and the models without the filter stay reachable. Monitor `pii_detector` or `voidllm_pii_ner_up` there. A helper whose model hangs still answers its probes; it ends itself after one run of the model exceeds its limit and is restarted, see [A model run that hangs](../pii-ner.md#a-model-run-that-hangs). `/readyz` reports the last known state and sends no probe of its own. A request to the helper that times out or breaks at the transport level makes VoidLLM probe it at once, and a failed probe then marks the helper down, so a hung helper flips to down within one probe timeout (5 s) instead of waiting for three scheduled probes. Requests that would be served from the cache or have no text to send are refused from then on too. A health probe runs every 10 s with a 5 s timeout; the helper is marked down, and restarted if it is still alive, only after three consecutive failed probes, so one slow answer during a large batch does not take it out. A helper that exits is restarted at once with exponential backoff (1 s up to 30 s). Metrics: `voidllm_pii_ner_duration_seconds`, `voidllm_pii_ner_requests_total{result}` (`ok`, `error`, `unavailable`), `voidllm_pii_ner_wait_total{result}` (`waited`, `timed_out`, `full`; see [Busy helper](#busy-helper)), `voidllm_pii_ner_cache_total{result}` (`hit`, `miss`), `voidllm_pii_ner_helper_restarts_total` and `voidllm_pii_ner_up`. They count and time; they never carry content.

### Common word filter

A model labels some ordinary words as names when they look like one in context. Three narrow rules drop such a `NAME` span, and only where the text can be rewritten. A missed name is worse than a false positive, so each rule is limited to words that are known ordinary words, and each is lifted by name evidence: another detector found something at the span (a salutation or title such as `Herr` or `Frau Dr.`, a rule, the gazetteer), a known given name or family name that is not also an ordinary word stands directly next to the span, or, for a single word, the word itself is such a name.

1. **Everyday words.** A span whose every word is an ordinary word that is also on the name lists (`Bauer`, `Hoffnung`) and whose score is below `common_word_min_score` (default 0.9).
2. **Context.** A span of one word that is an occupational family name the packs mark as an ordinary word and not a given name (`Schneider`, `Wagner`, `Koch`, `Fischer`, `Becker`), directly after a determiner or after a determiner and one adjective: `der Wagner`, `ein erfahrener Schneider`, `unser neuer Koch`, `the senior Baker`. An unknown name after an article (`dem Quastmeier`, `der Huber`) is never dropped, nor is a word that is also a given name (`meinem Frank`). The determiners are the articles and possessives of German (`der die das den dem des ein eine einen einem einer eines kein unser euer mein dein sein ihr jeder dieser` with their case endings) and English (`the a our your my his her their every each`). An adjective is a lower case word. The words must be separated by blanks only, so a comma or a line break ends the phrase. The English `an`, `this` and `that` are not determiners here: `an` is a German preposition before names (`Rückruf an Wagner`), and `that` and `this` are conjunction-like. `Herr Schneider`, `Anna Schneider` and `Frau Dr. Koch` keep their span.
3. **Stoplist.** A span of one word that is a greeting or interface word that is never a name (`Sir`, `Madam`, `Regards`, `Hallo`, `Danke`, `Inbox`, about 60 words in all, case-insensitive). The list is the embedded pack `ner-stoplist.txt.gz`; a word that is a given name or a clean family name on the packs (`Mark`, `Ernst`) is never listed. A word followed directly by a comma or a line break, or after a dash, is a vocative or a signature and keeps its span. A span of two or more words is never dropped by the list (`Mark Twain` stays a name).

Text that cannot be rewritten (signed reasoning, object keys) is judged without rules 2 and 3 and without propagated names, so a model hit there is never hidden by a rule that only makes sense for rewritable text. The filter needs the collision marks of the name packs; VoidLLM loads the packs `de-firstnames-large`, `en-firstnames`, `de-surnames` and `en-surnames` and the stoplist for it when NER is on, without adding any detection from them.

### Tuning

The default masks more rather than less: a missed name is worse than a false positive. If the model masks words you do not want masked, you have three settings, all under `settings.pii.ner`:

- **`never_mask`**: a list of words or phrases (at most 1,000 entries of at most 100 characters) that never count as model hits. Matching is case-insensitive and whole-word; a model span that lies inside an occurrence of an entry is dropped, a longer span that merely contains the word is not. It applies to model spans only, never to rule or checksum spans, so an email address or IBAN is masked whatever the list says. It also applies to object keys and signed text, so a key the model reads as a place can be allowed. Example: `never_mask: ["Sir", "Madam", "Rose Garden"]`.
- **`common_word_min_score`**: raise it (up to 1) so that ordinary words that are also names need a higher model score. See [Common word filter](#common-word-filter).
- **`context_rule`**: set it to `false` to switch off the determiner context rule (`der Wagner`, `ein erfahrener Schneider`).

The other direction is the existing gazetteer: terms that must **always** be masked (a customer name, a project name) belong in `settings.pii.gazetteer.terms`, where they are masked by the rules whatever the model says. Organizations and teams can override the thresholds and the context rule, and organizations `never_mask`, in the [Privacy tabs](#privacy-tabs-in-the-ui) (Pro).

### Limits

- **Beta.** The recall targets are met, the false positives are measured and documented below, and they are controllable through the settings in [Tuning](#tuning). On the synthetic evaluation corpus with DistilBERT INT8 (1,448 samples, 1,595 words in the negative samples), the union of the rules, the large packs and the model finds 94.4 percent of the names by overlap (the rules and packs alone: 93.9 percent). The gain is small on this corpus because the packs already know most of its names; it is larger on names that are neither on a list nor next to a salutation.
- **False positives.** The goal was at most 5 `NAME` false positives per 1,000 words on the hard negatives. On the synthetic corpus the measurement with the filter at its defaults is 7.5 (12 spans in 1,595 words; rules and packs alone: 0.0; the model without the filter: 16.3), with union recall unchanged at 94.4 percent. The goal is not reached with the defaults, which are conservative on purpose. A higher `common_word_min_score` helps a little: 5.0 at 0.99 and 4.4 at 0.999. What remains: single words that are also given names (`Mark`, `Wolf`, `Bill`, `Hirsch`), two-word spans that no rule drops (`Ernst Lage`, `Frank Feedback`, `Mark All`), `Dr`, and greeting words next to a comma or line break (`Madam,`, `Regards,`). `ORG` and `LOCATION` spans on real places and organizations in running text (`Berlin, Hamburg und München sind große Städte`, `Baker Street`) are correct detections that the corpus counts as negatives; they are not what the goal measures. The rules were narrowed on purpose, because a missed name is worse than a false positive. On public samples the model plus filter gives `NAME` recall (overlap) of 0.91 on GermEval 2014 (rules and packs alone: 0.59; 0.917 without the filter; 1.7 spans per 1k words off the gold names), 0.66 on ai4privacy English and 0.68 on German, 0.55 on gretel German and 0.83 on gretel English; the filter costs at most 0.8 points of recall. Expect over-masking of ordinary words and some missed names; validate on your own text.
- **Text that cannot be rewritten is checked too.** Signed reasoning (Anthropic `thinking` blocks, Responses `reasoning` summaries and content) and object keys (in chat tool schemas and arguments, and in the native tool payloads `tool_use.input`, serialized `tool_result` content and tool call arguments and outputs) go to the model as well. These texts must reach the provider unchanged, so a model hit in them, after the score threshold and the precedence of structured identifiers, rejects the request with `422`, like a structured identifier there. Only a hit on the text itself counts for a key: a name found in another text is not propagated into it. **Keys that look like places or names reject the request**, so a `LOCATION` hit on a key (a JSON schema property named like a city) rejects too. Function names are checked in the same way.
- **Chat messages.** Besides content, names, function calls and tool calls, every other string member and every object key inside a message, a content part, a function call, a function object and a custom tool call (`refusal`, `reasoning_content`, `audio`, `annotations`, custom tool call input and any member a provider adds) is scanned. A key that holds PII rejects the request.
- **Scripts and forms.** Names in languages the model does not know, in all caps, or inside code are found less reliably, and names split by a hyphen or apostrophe may be found only in part.
- **The helper sees your text in plaintext.** In `sidecar` and `remote` mode your text goes to the helper you run, which belongs in the same trust zone as VoidLLM; in `remote` mode it travels over TLS. In managed mode it runs on the same host in the same trust zone as VoidLLM, in its own process group, with a minimal environment, a random per-start token in a `0600` file inside a `0700` directory, no network access of its own, and no logging of content. See [NER detection helper](../pii-ner.md#security-boundary).
- **One instance.** The cache and the helper are per process.

## Field coverage

Detection runs at the JSON field level, not on the raw request body. Chat, completion, embedding, rerank, and score requests are all supported (the native Messages and Responses formats have their own walkers, see [Per-model behavior](#per-model-behavior)): `messages[].content`, `messages[].name`, tool-call and function-call arguments, `tools[].function.description` and its `parameters` schema, and the top-level `user`, `stop`, `prompt`, `input`, `logit_bias`, and `tool_choice` fields each get shape-validated scanning. The legacy pre-`tools` fields `functions` and `function_call` get the same treatment as their `tools`/`tool_choice` equivalents.

Function and tool names are validated identifiers, not free text - they are never pseudonymized. `tools[].function.name`, `tool_choice.function.name`, `messages[].tool_calls[].function.name`, `messages[].function_call.name`, and the legacy `functions[].name` / top-level `function_call.name` must all match the same charset the provider adapters already enforce on tool/function identifiers (letters, digits, underscore, period, plus, hyphen; 1-128 characters) and are additionally run through the PII detectors. A name that fails the charset check, or one that matches it but still looks like PII (an email address, a card number, a phone number), is rejected fail-closed rather than rewritten - a declared name and the name a later `tool_choice` or tool call selects it by must stay byte-identical. This means a name containing a digit sequence that looks like a phone number, a German tax ID, or a card number - e.g. `tool_0301234567` - is rejected by design, even though it reads as an innocuous identifier to a human. Callers that hit this should pick a name without an embedded long digit run. A JSON `null` name is left as-is rather than validated or rejected: it carries no text for the charset check or the detectors to act on, and was never scanned before this policy existed.

Every other top-level field in the request body is scanned by default. Every string value in it - whether the field is a plain string, an array, or a nested object - is checked for PII and pseudonymized independently; array elements and object fields are never concatenated before scanning. This is what covers rerank and score requests (`query`, `documents`, `texts`, `text_1`, `text_2`, `queries`, `items`, `instruction`, in any of the shapes different providers use - plain strings, arrays of strings, `{"text": ...}` objects, Cohere-style documents, vLLM content parts), sampling and shape knobs that carry no routing semantics (`reasoning_effort`, `service_tier`, `modalities`, `stream_options`, and the like), and any provider-specific field such as vLLM's `chat_template_kwargs`, without needing a field added to an allowlist first. A field is only exempt from this default scan if it is purely structural - see below.

**Exempt from scanning** (the value is a routing parameter, not text, and must reach the upstream byte-identical): `model`.

**Shape-validated instead of scanned** (the value is a routing or sampling parameter, but only in specific shapes - anything else is rejected fail-closed rather than silently forwarded):

- `prompt` and `input` - a string or an array of strings. Token ids are refused, see [Per-model behavior](#per-model-behavior).
- `logit_bias` - left untouched only when it is a JSON object whose keys are all 1-to-7-digit ASCII-digit strings (token IDs - tokenizer vocabularies stay below 10 million entries) and whose values are all JSON numbers, or is JSON `null`. Rewriting a numeric-string key would corrupt the token bias map, so the field is never scanned even when its shape is valid. A longer digit string is rejected fail-closed rather than treated as a token ID, since it could be a card or phone number smuggled through this field.
- `tool_choice` - a JSON string is scanned like any other string field; JSON `null` is a no-op; a JSON object's `function.name` is validated as a function name (see above) and left untouched, while every other string value in the object (including `type`) is scanned normally.
- `tools` - each element's `function.name` is validated as a function name, `function.description` and `function.parameters` are scanned as described above; every other key on `function` (a sibling of `name`/`description`/`parameters`) and every other key on the element itself (a sibling of `type`/`function` - `metadata`, `custom`, or whatever a non-function tool type carries) is scanned with the same string-leaf scan used for `parameters`.
- `functions` (legacy) - each element is `{"name", "description", "parameters", ...}`; `name` is validated as a function name, `description` and `parameters` are scanned exactly like `tools[].function.description` and `tools[].function.parameters`, and every other key on the element is scanned the same way as `tools[].function`'s sibling keys.
- `function_call` (legacy) - a JSON string is scanned like `tool_choice`'s string form; JSON `null` is a no-op; a JSON object selects a function by `name` directly (no nested `function` key) - `name` is validated as a function name, every other string value in the object is scanned normally.

A top-level field that is not a documented request parameter or content field has its name checked too, and is rejected if the name looks like PII. A refused field name, at any depth, is answered with `422` `pii_policy` and a message saying that a field name was refused. The log holds a warning with the position of the field (for example `unknown top-level field #7`), never the name.

If a field's value is an object and one of its keys itself looks like PII (rather than a value), the request is rejected (fail-closed) instead of silently forwarding an unscanned or corrupted key.

A single request can hold at most 10,000 unique PII-to-pseudonym mappings. A request that exceeds this - a very large rerank batch, for example - is rejected (HTTP 422) rather than partially pseudonymized.

## Configuration

```yaml
settings:
  pii:
    enabled: true
    action: pseudonymize

    # rule based detection; every key is optional, the values shown are the defaults
    rules:
      checksums: true       # IBAN of all countries (mod 97), Luhn for card numbers
      german_ids: true      # German identifier recognizers, check digit for the tax ID
      names: true           # salutation/title, given name, cue phrase and email name rules
      ip_addresses: false   # IPv4 and IPv6, off because version strings look like addresses

    system_hint: true       # fixed system prompt note that explains the placeholders to the model

    # optional: extra structured patterns on top of the built-ins
    patterns:
      - type: PASSPORT_NO
        regexp: '\b[A-Z]{1,3}[0-9]{6,9}\b'

    gazetteer:
      enabled: true

      # bundled packs (opt-in by name)
      packs:
        - company-forms      # legal forms: GmbH, AG, Ltd, Inc, ...
        - de-firstnames      # curated common German given names
        - de-cities          # curated major German cities
        - de-firstnames-large  # given names, Wikidata (CC0)
        - en-firstnames
        - de-surnames        # family names, Wikidata (CC0), collision filtered
        - en-surnames
        - de-places          # settlements, Wikidata (CC0)
        - en-places

      # your own term lists, any language
      dirs:
        - /etc/voidllm/gazetteers

      # inline terms, handy for a short blocklist
      terms:
        - type: NAME
          values: ["Ayşe", "Kwame"]
        - type: PROJECT
          values: ["Projekt Nordstern"]
        - type: CUSTOMER
          values: ["Nordwind Logistik", "Familie Özdemir"]
```

### Rule switches

All four keys live under `settings.pii.rules` and are read only when `settings.pii.enabled` is true. An absent key keeps its default.

| Key | Default | Effect |
|---|---|---|
| `checksums` | `true` | IBANs of all countries with mod 97 validation (spaced or compact), Luhn validation of card numbers. Off: German IBANs and any 13-19 digit number, as before. |
| `german_ids` | `true` | The German identifier recognizers and the check digit for `TAX_ID`. Off: 11 digit numbers standing on their own that do not start with 0 are tax IDs, as before. |
| `names` | `true` | The name rules (salutation, given name, cue phrase, email local part). They need no gazetteer; selected name packs make them stronger. |
| `ip_addresses` | `false` | IPv4 and IPv6 addresses. Loopback, unspecified and broadcast addresses are skipped. Off by default because four-part numbers such as version strings are common in prompts. |

These switches add detections, except that a number which used to match on format alone must now pass its check digit. A 16 digit number that fails the Luhn check, for example, is no longer replaced unless a cue word stands next to it. Set `checksums: false` to get the earlier behavior back. This concerns the global setting; an organization or team that turns a switch on [only adds](#levels-only-add).

### System hint

Small models sometimes read a placeholder such as `PII_NM_...` as a missing value ("I did not receive a first name"), comment on it, or change its case or spelling, which makes it impossible to restore. With `system_hint: true` (the default) VoidLLM adds a short note to the system prompt that tells the model to treat each placeholder as the real value, to copy it exactly and not to ask for the original, and that lists the type codes (`NM` name, `EM` email, `IB` IBAN, and so on).

- **Where.** Chat completions: a separate new message is inserted directly after the leading run of `system` and `developer` messages, with the role of the last of them (so an upstream that only accepts `developer` never sees a `system` message). Without a leading instruction message a `system` message is inserted first. Your own messages are never modified. `/v1/messages` and `count_tokens`: appended to `system` (a string gets the text, an array gets one more text block without `cache_control`, so your own cache markers stay valid), or `system` is set when absent. `/v1/responses`: appended to `instructions`, or `instructions` is set when absent. With the Anthropic and Bedrock adapters the note ends up last in the provider's system prompt. The Gemini adapter maps `developer` messages to its system instruction like `system` messages, so the note is kept there too. Instruction messages that appear later in the conversation, after the first non-instruction message, are merged by the Anthropic, Bedrock and Gemini adapters into the system prompt after the note; a cache marker on such a later instruction block therefore sits after the note, which is fine because the note is fixed. The legacy `/v1/completions` endpoint (prompt based) gets no note because it has no system prompt.
- **Every filtered hop, even if nothing was replaced.** The note is added on each hop where the PII filter applies, including when a request contained no PII. Hops that are not filtered (internal destinations, `pii_filter: false`) never get it.
- **The text is fixed.** It is the same bytes for every request, every organization and every user, with no list of the types that actually occurred. Provider prompt caching works on an exact prefix; a note that varied per request would invalidate the cached prefix, including the whole conversation history behind it. The position is fixed as well.
- **Token cost.** About 270 tokens per request with Claude's tokenizer (other tokenizers differ). The note is byte-identical, so once it is in place it does not break prompt caching. Turning it on, or upgrading to a version that has it, invalidates an already cached prefix once. Providers cache only prompts above their minimum length, so a short prompt may not be cached at all.
- **Not scanned.** The note is added after the PII filter has run, so it is never pseudonymized and never counts as PII.
- **An aid, not a protection.** If the note cannot be inserted because the request has an unexpected shape, the pseudonymized request is forwarded without it. Nothing is rejected, and nothing about the request is logged.

It is on by default, so existing PII deployments get the note after an upgrade. Set `system_hint: false` to turn it off.

### Extending the lists

Bundled packs are deliberately small and conservative. The lists you add yourself are usually the highest-value ones, because you know your own sensitive terms: employee names, customer names, project code names, internal system names.

A gazetteer file in a `dirs` directory is plain text:

```
# locale: de
# type: CUSTOMER
Nordwind Logistik
Familie Özdemir
```

- One term per line; `#` starts a comment. Multi-word terms are supported.
- Optional `# role: firstname|surname|place` selects word-level matching instead of the character-level term automaton: the file feeds the name rules and scales to tens of thousands of entries. With a role, a line that starts with `~` marks a term that is also an ordinary word, so it never matches on its own. `# match: rules-only` makes the whole file evidence for the name rules only.
- `# type:` is required. Any label works; unknown labels get a stable two-character code in the pseudonym (`PROJECT` becomes `PR`, `CUSTOMER` becomes `CU`).
- `# locale:` is metadata only. The matcher is language-neutral, so lists of any language can be loaded together.
- Files are read at startup. Restart to pick up changes.

## Quality

Quality is measured on a synthetic corpus (`internal/pii/testdata/eval/corpus.jsonl`, about 1,440 samples, generated by `scripts/genpiieval`). It holds German and English template sentences with person names from the Wikidata packs and from a syllable generator (names no list knows), identifiers with valid check digits, 22 hand written sentences, 15 hand written paragraphs without any PII, about 100 hard negatives (`Der Koch kommt später`, `Herr der Ringe`, order numbers, timestamps, version strings, numbers that fail their check digit) and three groups that do not come from the generator: 18 positives on **published vectors** (IBAN registry and national examples, payment card test numbers, the ICAO 9303 specimen number, the German ID card specimen, example federal tax numbers), 32 **developer texts** without PII (stack traces, JSON with ids, Kubernetes output, SQL, docker-compose, semver, git hashes, UUIDs, MAC addresses, timestamps, `0815` placeholders) and 16 **formatting variants and edge cases** (lowercase IBAN, double spaces, tabs, hyphenated card number, mixed case email). A span counts only when type and both offsets match exactly. `TestEval` computes the figures below and fails when a configuration drops under its thresholds, including a 0.95 recall floor for every check digit type and for the independent vectors.

| Configuration | Structured types | NAME recall, listed names | NAME recall, unknown names | NAME precision | Hand written P / R | Published vectors and formats P / R | False positives per 1k words (all negatives, incl. developer text) |
|---|---|---|---|---|---|---|---|
| Before (`DefaultPatterns` only) | EMAIL 1.00; PHONE P 0.28 R 0.77; CC P 0.65 R 0.48; IBAN R 0.08; TAX_ID P 0.96; the 12 German types not detected | 0.00 | 0.00 | n/a | 0.75 / 0.11 | 0.38 / 0.18 | 11.1 |
| Before, plus `de-firstnames`, `de-cities`, `company-forms` | as above | 0.00 exact, 0.07 partial | 0.00 | 0.02 | 0.20 / 0.11 | 0.36 / 0.18 | 13.8 |
| Now, defaults (rules and name rules, no packs) | all types P and R 1.00 | 0.66 | 0.85 | 1.00 | 1.00 / 0.71 | 1.00 / 1.00 | 0.0 |
| Now, defaults plus the six Wikidata packs | all types P and R 1.00 | 0.99 | 0.85 | 1.00 | 0.96 / 0.89 | 1.00 / 1.00 | 0.0 |

How to read this. The generated structured rows are close to perfect partly because the corpus generator and the recognizers share the same specifications. The published-vector and developer-text groups are independent of the generator, and the first review round fixed what they found (ID card and passport check digit position, the federal tax number prefixes, card number policy). The informative columns are still the names and the hand written ones, and even they are a synthetic proxy: real prompts contain names in forms and contexts the corpus does not have. The unknown-name column (0.85) is the share of names found with no list at all, by salutation, cue and email rules. Expect lower recall on running prose without an anchor. Validate on your own data before you rely on it.

## Performance

Detection runs in memory on every string of a request. Go benchmarks on one core of a Ryzen 9 7900X (`go test ./internal/pii -bench .`), time of one detection call over a whole string:

| Text | Before (`DefaultPatterns`) | Now, defaults | Now, defaults plus six name and place packs |
|---|---|---|---|
| 2 KB prose, few digits | 140 µs | 50 µs | 94 µs |
| 20 KB prose | 1.8 ms | 0.48 ms | 0.87 ms |
| 2 KB identifier-dense text | 145 µs | 239 µs | 270 µs |
| 20 KB identifier-dense text | 1.7 ms | 2.5 ms | 2.8 ms |

Input that is built to be slow does not make detection quadratic: 700 KB of `a@b.co ` repeated (100,000 matches) takes about 60 ms, 800 KB of emails and titles about 70 ms, and `TestAdversarial_ManyMatchesStayFast` fails the build above 250 ms per MiB.

The structured recognizers do not scan the text once per recognizer. They are routed to the cheapest scan that finds exactly their matches (digit runs, word tokens, windows around digits and around `@`), and a test checks the scans against a naive run of the original expressions on random strings. Typical prose is faster than the five legacy regular expressions; text with an identifier every few words is 40 to 105 percent slower than before, which is still well under a millisecond per 2 KB. Loading all six packs takes about 12 ms at startup and 2.3 MB of heap. The embedded packs and code add about 290 KB to the binary, about 165 KB of that are the compressed packs.

## Per-model behavior

By default, the PII filter applies to **public** destinations only. Private and loopback upstreams (a self-hosted vLLM, Ollama on the same network) receive the original text. A destination counts as private by the literal address in its base URL only (loopback, private or link-local IP address, or `localhost`): VoidLLM does not resolve DNS names, so an internal DNS name counts as public, and it cannot know where an egress proxy at a private address sends the data. Set `pii_filter` where that matters.

Override per model or deployment:

```yaml
models:
  - name: internal-llama
    provider: vllm
    base_url: http://vllm:8000/v1
    pii_filter: true      # filter even though the destination is private

  - name: trusted-partner
    provider: openai
    base_url: https://api.partner.example/v1
    pii_filter: false     # WARNING: sends PII in clear text to this upstream
```

**Attachments are never sent to a destination the PII filter applies to.** The detectors scan text, not images or PDFs. A chat request that contains any non-text content part (`image_url`, `input_image`, `file`, audio and so on), or a rerank, score or other OpenAI shaped request with such a part in the `content` list of a query, document or other content field, is therefore not sent to any deployment the PII filter applies to, and the original is not sent either. Deployments without the filter (for example a private vLLM) and fallback models without it still serve the request. If no such candidate exists, the request is rejected with `400` and code `attachments_not_anonymizable`, and nothing is forwarded. Text-only requests are unaffected. A request that repeats a key in any JSON object is handled the same way, with `422` `pii_policy`, because decoders disagree about which value counts.

The request is filtered once, as a whole, and `drop_params` are removed afterwards. A dropped parameter therefore still takes part: a name found in it is masked in the fields that are sent, and a value of a shape the PII filter cannot process (for example a numeric `stop`) refuses the request.

A destination left out for what the request holds is only the reason for the answer when every possible destination is left out for that. If one could serve the request but is unavailable, the answer is the availability error.

**Token ids and prompt embeddings are never sent to a destination the PII filter applies to.** Embeddings `input` and completions `prompt` may carry text already split into token ids (`[9906, 1917]`, an array of such arrays, or ids mixed with strings), and vLLM accepts `prompt_embeds`, a serialized tensor, on completions and on assistant `reasoning`. Both can be turned back into the text they stand for, and the detectors cannot read them. Such a request is treated like one with attachments: it is not sent to any deployment the PII filter applies to, deployments and fallbacks without the filter still serve it, and if none is left it is rejected with `400` and code `token_input_not_anonymizable`. Send text instead. The same applies to an array with numbers in the text fields of rerank and score requests (`query`, `queries`, `documents`, `texts`, `text_1`, `text_2`, `data_1`, `data_2`) and in `tokens`, `token_ids`, `prompt_token_ids` and `input_ids`, and to `token_ids`, `prompt_token_ids` and `input_ids` inside objects of the OpenAI shaped content fields (for example rerank documents or `kv_transfer_params`), except inside the arguments of a tool call, whose member names are chosen by the tool's author (tool declarations are not searched). `items` counts as a text field as well. Other numbers, such as document metadata, and sampling settings such as `logit_bias` or `stop_token_ids` are not affected. A `prompt_embeds` chat content part is refused as an attachment. Where a fallback model does serve token ids, note that ids only mean the same text to a model with the same tokenizer, which is a property of fallbacks in general.

Some clients send token ids without being asked to. LangChain's Python `OpenAIEmbeddings` does so by default, because it tokenizes to split long inputs. Set `check_embedding_ctx_length=False` to make it send text:

```python
OpenAIEmbeddings(model="my-embedding-model", base_url=..., api_key=..., check_embedding_ctx_length=False)
```

LangChain then no longer splits long inputs itself, so keep each input within the model's limit.

The native endpoints (`/v1/messages`, `/v1/messages/count_tokens`, `/v1/responses`) follow the same rules. Their requests are pseudonymized with walkers for the Anthropic Messages and OpenAI Responses formats, and responses and streams are restored, including pseudonyms that arrive split across stream events. Attachments (`image`, `document`, `input_image`, `input_file`) are handled exactly like chat attachments. Anthropic `thinking` blocks and OpenAI `reasoning` items are signed or encrypted by the provider, so they pass through unchanged and show pseudonyms to the client instead of being restored. They are checked for originals and structured identifiers (email, IBAN, phone, card and so on, not names) and rejected with `422` on a hit. Serialized JSON in tool arguments and results is scanned after decoding. Context compaction is rejected with `422` while the PII filter applies. Content the walkers cannot inspect (unknown block types, server-executed tools, item references) is rejected with `422`. Details are in [Native endpoints](../api/overview.md#pii-filtering-on-native-endpoints).

## Per-organization and per-team policies (Pro)

With the `pii_governance` license feature, organization admins and team admins change PII settings at runtime, without a restart. A stored policy stays in force when the license ends, see [Without the license](#without-the-license). The policy that applies to a request is the global configuration, then the organization policy, then the team policy of the key's team (a key without a team uses the organization only).

- **The global configuration is the floor.** If `settings.pii.enabled` is true, no organization can turn PII off, and no rule family that is on globally can be turned off. If it is off, an organization (or a team) can turn PII on for its own traffic. While PII is off globally the custom patterns and the gazetteer of the configuration are not loaded, so such a policy uses the built-in rule families. Model detection (NER) runs only when it is configured globally; a policy cannot start the helper.
- **Organizations may loosen within the floor:** turn rule families on, set `never_mask`, set the NER thresholds and the context rule. The floor covers PII on/off and the rule families, not the thresholds: an organization may set the name recognition thresholds less sensitive than the global configuration.
- **Teams add to the organization policy:** turn PII and rule families on, add `always_mask` terms and lower the NER thresholds to at most the organization value. Turning a family on only adds: see [Levels only add](#levels-only-add). A team cannot set `never_mask` or the context rule. Only org admins loosen: a team admin may replace a stored team policy only with one that is at least as strict (it keeps every term, every rule and the enabled flag, and does not raise a threshold), and `DELETE` on a team policy needs an org admin (`403` for a team admin). Org admins and system admins may change or remove a team policy freely within the organization policy. The API rejects such a write with `400` and the code `pii_policy_tighten_only`; a write below the global floor gets `pii_policy_floor`, and a malformed document `pii_policy_invalid`. The effective policy is always recomputed from the three levels, so a team policy never becomes looser when the organization changes later.
- **Stored values overtaken by a later change.** A `PUT` replaces the whole policy, and a value can be overtaken after it was stored: a team threshold of 0.6 when the organization lowers its own to 0.5, or an organization that stored a rule as off before the rule was turned on globally. A switch or threshold that equals the stored value of the same policy is accepted, so the rest of the policy can still be edited. It has no effect while the level above is stricter, and applies again if that level is relaxed. A new or changed value is checked against the level above as usual. `never_mask` and the context rule stay reserved for the organization, and the list limits apply to every write.
- **Terms.** `always_mask` is a list of `{term, type}` with the type NAME, ORG, LOCATION or CUSTOM, matched case-insensitively as whole words, and adds up across levels. `never_mask` is a list of words that model and name hits never cover; it does not exempt checksum or structured identifiers, and applies to the global list plus the organization list. Each list holds at most 500 entries of at most 100 characters, and the organization `never_mask` list together with the global one at most 1000. Policy terms match fully case-insensitively using Unicode simple case folding, so Greek final sigma and the other case variants of a letter match (the short all-caps exact-case rule applies to the shipped packs only). Terms that overlap, from different levels or within a list, are masked as one span over their union, so no character of a matched term is sent upstream. An `always_mask` term also matches where the text spells it differently without reading differently: in decomposed Unicode form (common on macOS and in text copied from PDFs), with a non-breaking or another Unicode space, and with several spaces or a line break between its words. Two spellings of one term count as the same term. Each spelling in a request is replaced by its own pseudonym, so the response is restored to the text that was sent, with one limit: see [Escaped text](#escaped-text-in-restored-responses). This applies to policy terms, not to the word lists of the configuration. Term lists are stored AES-256-GCM encrypted (the policy JSON column holds no terms) and are never logged. Members who read an effective policy see term lists as counts.
- **System hint.** The optional system hint (`settings.pii.system_hint`) is added whenever the PII filter applies to a request, including when only a policy switched PII on.
- **Deletion.** Deleting a policy permanently removes its content: settings, term lists and author. So does deleting an organization, for all its policies of organization and team scope, and deleting a team, for its policy. An empty row per policy stays in the database. Content that an earlier version kept after deleting a policy is removed at the next start.
- **Term lists the filter cannot hold.** A list within the limits above can still be too large to compile, mostly when many terms begin or end other terms. Such a write is refused with `400` `pii_policy_invalid`, also when the list only fails together with the terms of the organization or of one of its teams. If an earlier version stored such a policy, the requests of its scope that need the filter are refused until it is changed or removed; other scopes are not affected.
- **A stored policy that cannot be read** (another `VOIDLLM_ENCRYPTION_KEY`, a manual change in the database) refuses the requests of its own scope that need the filter with `422`, on every instance that has loaded it. Until an instance reloads, it keeps enforcing what it loaded before, and its policy responses carry `active: false`. An organization policy also covers the teams of the organization. All other policies keep working, and VoidLLM starts. The log names the ids of the row, never content. Policy responses carry `unreadable: true` and no `effective`, and the report of an instance that has loaded it `policy.unreadable` or `teams.unreadable_team_ids`. While the organization policy cannot be read, `inherited` and `locked_by` of a team policy show the global configuration only. An organization admin replaces the policy with `PUT` (which needs the license) or removes it with `DELETE`; a team admin cannot replace it. While the organization policy cannot be read, no team policy can be written (`409` `pii_policy_org_unreadable`). A version counter that is no number, on a policy that is not deleted, is different: it is not guessed. Loading the policies fails, with the id of the row in the message, until it is repaired in the database. VoidLLM then does not start, and a running instance keeps what it has loaded.
- **Concurrent writes.** Every policy response carries `revision`, an opaque string for the stored state of that scope (it has a fixed value when no policy is stored). Send it back in the `If-Match` header of a `PUT` or `DELETE`, quoted as in RFC 9110 (`If-Match: "<revision>"`) or bare. If the stored policy has changed since, including being deleted and created again, the request returns `409` with the code `pii_policy_conflict`, nothing is written, and the client reloads and retries. `If-Match: *` requires that a policy exists (`409` otherwise). Weak tags, lists and empty values get `400` with the code `invalid_if_match`. A stale `If-Match` is answered with `409` before the policy is checked against the level above (authorization, license, header and document format are checked first). Without the header the last write wins; a `PUT` can still return `409` when another write lands while it is being processed.
- **In force.** `active` in a policy response says whether the answering instance enforces exactly the stored state, of the organization and for a team also of the team. It is `false` while that instance has not loaded a change. `effective` describes what the stored settings amount to; while `active` is `false` it is not what applies right now. A write that is stored but not enforced by the answering instance, because it could not be loaded or another write followed at once, is answered with `202` instead of `200` or `204`. The periodic reload picks changes up.
- **Model detection.** Policy responses carry `model_detection`: whether model based name recognition is configured on this instance (`settings.pii.enabled` and `settings.pii.ner.enabled`). When it is false, the NER thresholds and the context rule have no effect. It does not report the health of the helper.

Routes (see the [OpenAPI spec](../api/swagger.yaml)): `GET`, `PUT` and `DELETE` on `/api/v1/orgs/:org_id/pii-policy` (org admin) and `/api/v1/teams/:team_id/pii-policy` (team admin of that team or above), and `GET` on `.../pii-policy/effective` (any member). Policy responses carry the stored policy, the inherited values, the effective result of the stored settings and `locked_by`, which names the level (`global` or `org`) that fixes a field. The effective endpoints answer with `active`, `unreadable`, `effective` and `model_detection` only.

### Without the license

Stored policies of organizations and teams stay in force without the `pii_governance` feature, also after a license has expired: the proxy and the preview apply them as before. Reading them works. Creating and changing a policy returns `403` `feature_unavailable` ("requires a Pro license"). Removing stays possible, for organization and team policies, by an organization admin, so that a policy that gets in the way can be removed. The statistics and the report need the feature.

### Escaped text in restored responses

Text in a request can hold escape sequences as characters, for example `M\u00f6we` or `\n` in a pasted log line or in serialized JSON inside a message. Detection reads them decoded, and the value that is remembered is the decoded one. A response that repeats it therefore holds the character itself (`Möwe`, a line break) where the request held the escape sequence. This applies to every detected value, not only to policy terms.

### Levels only add

A rule family that an organization or team turns on never stops a match of the level above. `checksums` and `german_ids` bring recognizers that check numbers and therefore accept fewer of them than the format-only detectors that run without the family: with `checksums` off every run of 13 to 19 digits counts as a card number, and with `german_ids` off every 11 digit number that does not start with 0 counts as a tax ID. Where the level above has such a detector running, it keeps running below, next to the checked recognizers. A replaced value may get a different type, but no part of it is sent in clear text, and a request the level above refuses is refused below as well. The one exception is deliberate: while `settings.pii.enabled` is off, the global rules are only defaults, and an organization admin's `checksums: true` or `false` replaces them.

### Privacy tabs in the UI

The dashboard has a **Privacy** tab on the organization (Organization > Privacy, and the organization page of a system admin) and on each team. It has two views, **Settings** (default) and **Statistics** (`?view=statistics`). Unsaved settings are kept while you switch between them.

- Organization admins edit the organization policy, team admins the policy of their team. Each setting is shown as inherited or set here and can be reset to inherited. Settings fixed by a higher level are disabled and marked "Set globally" or "Set by organization". Changes apply when you save.
- Team members who do not administer the team see the effective settings read-only, with term lists as counts.
- Only organization admins can remove a team policy.
- Saving or removing is refused if someone else changed the policy after you loaded it. You can reload and keep your changes; the form names the settings that changed, and you review before saving. Closing or reloading the browser tab with unsaved changes asks first; navigating inside the dashboard does not.
- The name recognition section says so when model detection is not set up on the instance.
- The statistics view shows replacement counts by type, by team or model, and per day (no daily chart for 24h). Only counts are stored, never values.
- A value stored on a setting that a higher level now fixes is kept: a stored On keeps protecting if that level is relaxed later, a stored Off applies again if the lock is lifted. An organization admin can reset it.
- Without the `pii_governance` feature the tab shows a stored policy read-only; organization admins can remove it. A stored policy that cannot be read, and stored settings that are not yet in force on the instance, are called out on the tab.

## Audit and tracing (Enterprise)

With [audit logging](../enterprise/audit.md#pii-policy-changes) on (license feature `audit_logs`), a change of an organization or team policy is recorded with who made it, the revision before and after, what changed, and whether it loosened or tightened the protection. Term lists appear only as numbers of added and removed entries. Entries are written from an in-memory queue and can be lost if the queue is full, the database write fails or the process crashes, see [Audit Logging](../enterprise/audit.md#enable).

With [OpenTelemetry tracing](../enterprise/otel.md#pii-filter-span) on (license feature `otel_tracing`), each filtered request has a `pii.filter` span with the outcome, the number of replacements per type, the policy level and the time name recognition took. It carries no content.

## Statistics

VoidLLM counts how many values it replaced, never which ones. The counts are collected in every edition, with or without a license, so the history exists from the first day; only reading them through the API needs the `pii_governance` feature (Pro).

**What is counted.** Every replaced span of a request that was forwarded in pseudonymized form, including repeats of the same value (an email that appears three times counts three). Counts are grouped into a fixed set of types: `NAME`, `ORG`, `LOCATION`, `EMAIL`, `PHONE`, `IBAN`, `CREDIT_CARD`, `TAX_ID`, `IP_ADDRESS`, `NATIONAL_ID`, `CUSTOM` (always-mask terms) and `OTHER` (every other detector label). Detector labels from gazetteer packs and policy terms are mapped into this set, so the number of types stays bounded.

**Which requests.** The counts are those of the body that was actually sent upstream: after replacing, VoidLLM counts the pseudonyms in the final request body of the hop that answered. A value in a field that is dropped afterwards (`drop_params`) or rewritten by a provider adapter does not count, and a request is counted once however many hops were tried. When a fallback to a private model answers with the original, nothing is counted. The stored statistics cover requests whose upstream answered with a 2xx status and, for streams, completed (like the usage log; `count_tokens` requests are included). A request that failed upstream or a truncated stream does not appear.

**Where they are stored.** Hourly rows in `pii_usage_hourly` (organization, team, model, type, hour, count). The model is the configured model entry the request resolved to (a wildcard entry such as `claude-*` is stored under its pattern name, never under the requested ID). They are written in their own transaction right after the usage rows; a failure there is logged and counted in `voidllm_pii_rollup_failures_total` and never affects the usage tables. The usage retention (`settings.retention.usage_events`) purges them in batches.

**What is never stored.** No original value, no pseudonym, no text, no position and no request identifier. The counts live apart from the mapping that restores responses, so the originals never feed the statistics. The same holds for logs and metrics. A test sends known values through the proxy and checks that the statistics, the usage events, the logs and the metrics output contain none of them.

**Prometheus.** `voidllm_pii_detections_total{type}` counts replaced values by type, and `voidllm_pii_requests_total{result}` counts requests the PII filter applied to: `masked` (forwarded with at least one replacement), `clean` (forwarded with nothing to replace) and `blocked` (refused with `422` or `503` by the PII policy, or with `400` `token_input_not_anonymizable`). These counters see every forwarded request, whatever the upstream status, so they can exceed the stored counts. They carry no organization, team or model label.

**API (Pro).** `GET /api/v1/orgs/:org_id/pii/stats` (org admin of that organization, or system admin) and `GET /api/v1/teams/:team_id/pii/stats` (team admin of that team or above). Query parameters: `from` and `to` (RFC3339, default the last 30 days, at most 400 days apart; the range is half-open on hour buckets: `from` is floored to its hour and the bucket containing `to` counts only if `to` is past its start) and `group_by` (`type`, `team` or `model` for organizations, `type` or `model` for teams; default `type`). The totals and the daily series are read in one consistent snapshot. The answer holds `total`, `totals` as `[{key, count}]` and `daily` as `[{day, type, count}]` for charts. The key of a team group is empty for requests of keys without a team. Without the feature the call returns `403` `feature_unavailable`.

## Data protection report (Pro)

`GET /api/v1/orgs/:org_id/pii/report?from=&to=` collects, for one organization and period, what a data protection review usually asks about. It needs an org admin of the organization or a system admin, and the `pii_governance` feature. It is designed to support GDPR compliance work. It is not a certificate and no legal assessment.

**In the dashboard.** Open Privacy, choose Statistics and then "Data protection report" (org admins in their organization, system admins in the organization detail page). The period is part of the address: the last 30 or 90 days, or a range of UTC days up to 400 days. "Print / Save as PDF" opens the print dialog of the browser with a black on white layout for A4 and Letter, and "Download CSV" saves the export of the period shown. The report page is available in English and German (`lang=de` in the address), the CSV export is the same in both. Because VoidLLM can restore the replaced values, the dashboard report calls this pseudonymization.

**Period.** The report covers whole UTC hours and ends at the latest with the start of the current hour, so the counts of a printed report and of a later export of the same period agree, except for events that were still queued when the report was made: they are written under their own hour and can appear in a later export. An end inside an hour is rounded up to the hour. The 400 day limit applies to the rounded period, so the bounds in `period` are always accepted again. `period` returns what was actually covered. The statistics endpoints keep including the running hour.

**Policies in force.** The policy, team and model sections are built from the policies the proxy of the answering instance holds in memory, which are the ones it enforces. `stored_policies_match` is `false` when the stored policies differ from the enforced ones, for example after a failed reload, when a stored copy cannot be read or decrypted, or while the instance holds one it could not read. `teams.total` counts the team policies the instance has loaded, unreadable ones included. While it holds an unreadable organization policy, `policy.unreadable` is set, no team is listed and `teams.total` counts the stored team policies. The report shows what is enforced; the server log says what failed. Each instance answers for itself.

**What it contains.**

- The organization, the period, the time of generation and the VoidLLM version.
- The effective organization policy: on or off, rule families, thresholds and context rule, which level sets each value (`set_by`: `global` or `org`, `org` only when the organization policy holds the value) and which values the global configuration locks (`locked_by`). Term lists appear only as counts. `never_mask` only affects hits of the name recognition model; `never_mask_active` says whether it currently changes anything. The thresholds are never locked, because the global floor covers PII on/off and the rule families only: an organization may set them less sensitive than the global configuration.
- `detectors`: what runs outside the four rule families. Email addresses, phone numbers and German IBANs written without spaces are always detected. With `checksums` off, every run of 13 to 19 digits counts as a card number without any check, and with `german_ids` off 11 digit numbers standing on their own that do not start with 0 count as tax IDs. An organization that turns one of these families on keeps the detectors the global configuration has running (see [Levels only add](#levels-only-add)). `active_format_only` is empty while PII is off for the organization. The section also gives the number of configured custom patterns, the ids of the loaded shipped word lists and the number of your own word lists, never a pattern, term or path.
- Teams with their own policy and what each adds to the organization policy, teams that switch PII on first (`enabling_pii` counts them).
- Every model the organization may use, with `coverage` (`all`, `partial`, `none`, `not_reachable`) and `reason`. A model is `not_reachable` when no request can reach it, such as a wildcard entry whose providers cannot take the requested model id; it counts neither as protected nor as unprotected. `unprotected` is `true` when at least one possible target receives the text unchanged, and the unprotected targets are split into private and external destinations, by the same classification the proxy uses: the literal address in the base URL only (`limits.private_target_basis`), so an internal DNS name counts as external and an egress proxy at a private address counts as private. Models are ordered by exposure: external, private only, not reachable, protected, then by name. `coverage_if_enabled` says what applies where PII is switched on, for example to a team that turns it on itself. The list follows the model allowlist of the organization; team and key allowlists can only shorten a fallback chain. Nothing is sent upstream to build it.
- The [detection counts](#statistics) of the period by type, team (with name, deleted teams included) and model, read in one snapshot.
- Whether name recognition is configured, and for a catalog model its id and pinned digest. A custom model is reported as `custom` only. No paths, host names, URLs or keys appear anywhere.
- `counting`: stable values that say what is counted (`replaced_values`, repeats included, forwarded successful requests, hourly UTC buckets, configured model entry), which fields are stored and which are never stored, and the retention in days (`0` means kept forever). `period_exceeds_retention` warns that part of the period has already been purged.
- `limits`: stable values for what is listed below.

Lists are limited to 500 entries and carry a `truncated` flag; totals count everything.

**CSV export.** `GET .../pii/report.csv` returns `day,team_id,team,team_deleted,model,type,count` (UTF-8 with a byte order mark). `team_id` and `team` are empty for requests without a team. A value that a spreadsheet would read as a formula (starting with `=`, `+`, `-`, `@`, tab or line break) starts with an apostrophe. The filename names the first and the last day covered. A period with more than 100000 rows is refused with `400` `report_too_large`, so a file is never silently cut.

**What it does not prove.**

- It describes the configuration at the time of generation, not at the time of the requests in the period. Policies, models and licenses may have changed in between.
- A count shows that values were replaced, not that every value was found. Detection has [limits](#what-it-does-not-protect), and zero detections do not mean that no personal data was sent. Counts are best effort (`limits.counts`): usage events dropped under load take their counts with them.
- Coverage is the union over the targets of the text endpoints (`limits.coverage_endpoints`: chat completions, completions, embeddings, rerank, score, image generation, speech, Messages including token counting, and Responses). Targets are the configured deployments and fallbacks, not a list of what a single request tried.
- A model name that matches a wildcard entry can be answered elsewhere, by an alias or a more specific entry (`limits.wildcard_names_reroutable`).
- File uploads are not covered (`limits.file_uploads_covered`). Token id input is never sent to a destination the PII filter applies to (see [Per-model behavior](#per-model-behavior)).
- `all` means the PII filter applies to every target. It does not cover what detection misses, reasoning blocks that pass through unchanged, or a provider's own handling of the data.
- It covers LLM proxy requests only, not MCP tool calls (`limits.mcp_covered`).
- "Configured" name recognition does not mean the helper was running. While it is down (see `/readyz`), a request is not sent to a destination that needs it, but a destination without the filter, for example a fallback, can still receive the text unchanged.
- It reflects this instance's configuration. Instances with a different `voidllm.yaml` can behave differently.

## Playground preview

The Playground can show what the provider would receive. The dashboard calls `POST /api/v1/playground/pii-preview` with the chat body, and the endpoint answers with the messages with the pseudonyms and the list of replaced values (pseudonym, type, original), so the UI can highlight them and show the pseudonym on hover.

- **Same decision as a real request.** The model, aliases and access rules are resolved like for the proxy. `coverage` reports how many of the possible targets the PII filter applies to, where the targets are every deployment of the model and of its fallback chain: `all`, `partial` (`unfiltered_targets` counts the targets that receive the text unchanged) or `none`. A preview therefore never claims more protection than a real request gets. `reason` follows `coverage`: `ok` for `all`, `partial` for `partial`, and for `none` the shared reason of the targets, `pii_disabled` (PII is off), `model_private` (a private upstream, off by default) or `pii_filter_off` (`pii_filter: false`), or `mixed_off` when they differ. Requests the PII filter cannot inspect (attachments, token ids, prompt embeddings, repeated keys) are never sent to a filtered target, as on the chat route, so those targets are not counted; if only filtered targets exist the preview gives the same status, code and message as the chat route. When the filter applies, the same rules and name detection run as for a real request, so the pseudonyms are the ones the provider receives for the same organization and text. `tool_calls` arguments are included in the message text; the legacy `function_call` field is not shown.
- **No upstream call, nothing stored persistently.** The text and the originals are not logged, not written to usage events, not stored in the database and not counted in metrics. The preview does warm the in-memory name detection cache, as a real request does; that cache holds keyed hashes and spans, not text, and its entries expire on their own (see [Cache](#cache)). Responses carry `Cache-Control: no-store`.
- **Session or key only.** The route lives on the authenticated Playground routes, never on `/v1/*`. The response contains the caller's own text and nothing else. Previews are limited to 60 per minute and key, independent of the request, token and budget limits, which they do not use up.
- **First-seen spelling.** A value that occurs in several spellings (for example an email in different cases) has one pseudonym. `original` shows the spelling of its first occurrence, not each occurrence.
- **Fails closed like the proxy.** With name detection enabled and the helper unavailable the answer is `503` `pii_detector_unavailable`. Bodies the proxy rejects (unsupported shapes, attachments) get the same status and code. The request size limit is the proxy's, at most 1000 replacements are listed and `truncated` is `true` when there were more.
- **Not included:** the optional system hint, and the response side (restoration).

## Operational notes

- **Models may notice pseudonyms.** A pseudonym is an odd-looking token. Models sometimes comment on it, refuse to repeat it, or handle it awkwardly. Expect some quality impact on text that is heavily pseudonymized.
- **False positives mask real text.** A gazetteer term that is also an everyday word will be replaced wherever it appears. The bundled lists exclude known collisions; apply the same care to your own lists.
- **Ambiguity fails closed.** If a request cannot be processed safely, it is rejected (HTTP 422) rather than forwarded unprotected. A stream is aborted when it cannot be restored reliably: an event that cannot be parsed, an upstream error event (an `error` member that is `false`, `0` or empty is none), a stream that ends without its end marker, a pseudonym cut off in the middle, or a chat choice that breaks the protocol (content after the finish reason, a second finish reason, a change between content, refusal and completion text, a tool call whose id, type or name changes; an empty id or name in a later piece counts as omitted). Content next to tool calls, a first tool call piece without `type` and tool call ids in any format, such as `functions.send:0`, are passed on. Enabling PII therefore trades some availability for safety.
- **Chat streams keep the upstream fields.** Usage, ids, `logprobs`, `system_fingerprint` and fields VoidLLM does not know are passed on, with pseudonyms in strings restored.
- **Which chat stream fields are held back.** A pseudonym can arrive split across events in `content`, `refusal`, `reasoning`, `reasoning_content`, the `text` of a completion, tool call arguments, custom tool input and legacy `function_call` arguments. These are held back while they can still be the start of a pseudonym, until the field continues or its choice ends. Every other string is restored within its event, so a pseudonym that a provider splits across events of another field reaches the client in pieces.
- **`logprobs` describe the provider's text.** On chat and completion requests their token texts are passed on and can hold pieces of placeholders.
- **Tool arguments with nested JSON.** In streamed tool arguments an original is escaped once. Where the arguments hold another JSON document as a string, an original with quotes or control characters leaves that inner document invalid.
- **Circuit breaker.** A stream that the PII filter ends counts neither as a success nor as a failure of the upstream. An upstream error event, an event that is not JSON and a stream that stops without its end marker count as a failure.
- **Restoration covers response bodies and streams**, but not response headers. A provider that echoed a pseudonym into a header would pass it through. No realistic vector is known.

## Related

- [Privacy Architecture](privacy.md) - the zero-knowledge design this builds on
- [Configuration Reference](../configuration.md)

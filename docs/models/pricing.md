---
title: "Suggested List Prices"
description: "Official list prices for models, suggested from models.dev and never applied automatically"
section: models
order: 4
---
# Suggested List Prices

Model prices are entered by hand. An exact model without a price counts as 0 toward cost budgets and cost reports, which silently weakens both. A [pattern entry](../configuration.md#pattern-entries) (for example `claude-*`) without a price of its own is instead billed from the price catalog by the concrete model id; if the catalog does not list that model and a cost limit applies, the request is refused with `400 model_unpriced`, and without a cost limit it counts as 0. To make that easy to avoid, VoidLLM can suggest the official list price for many hosted models. The price data comes from [models.dev](https://models.dev), a community-maintained database published under the MIT license.

Suggestions never change anything on their own. An admin reviews a suggested price and applies it like a manual edit. Once applied it is an ordinary stored price, and later catalog updates do not change it. The proxy computes the cost of such a model from its stored price; only pattern entries without a price use the catalog at request time.

## What is suggested

| VoidLLM provider | Matched against |
|---|---|
| `openai`, `anthropic` | the model name |
| `gemini` | the model name (models.dev `google`) |
| `vertex` | the model name, then the name with `@default`, then the Gemini API entry of the same name (approximate) |
| `bedrock` | `bedrock_model_id` (falls back to the name). The exact id first. Otherwise the same region without the revision suffix (for example `global.anthropic.claude-opus-4-7-v1:0` to `global.anthropic.claude-opus-4-7`), then the same model in the same region, the unprefixed id, and finally the same model in another region. Every fallback that changes region or revision is marked approximate. Known prefixes: `us-gov.`, `global.`, `apac.`, `us.`, `eu.`, `au.`, `jp.`, `ca.`, `in.` |
| `azure` | the Azure entry of the same name; otherwise the OpenAI entry by name or canonical id, marked approximate (Azure deployment names are free-form and prices differ by region) |
| `vllm`, `ollama`, `custom` | never |

Prices are USD per one million tokens: input, output, cached input (cache read) and cache write (the 5 minute tier). Prices are shown as numbers in the same units as the model price fields. Only prices the source lists are suggested (the API returns `null` for a price the source does not list, which is different from 0; the UI shows `n/a` for an absent output price). A model is `unpriced` only when all four stored prices are 0. Applying a list price sets an explicit 0 output price when the source lists 0.

Only prices the source lists are suggested: a missing cache read or cache write price stays absent, and applying a suggestion never clears a price you already stored.

All prices in VoidLLM are US dollars. A self-hosted model (`vllm`, `ollama`, `custom`) has no list price; enter a price of your own in US dollars if its requests should count towards costs and cost budgets.

## Limitations

- Only text token prices are used. Models priced per image, second or character are skipped.
- Tiered prices (for example above 200k context), batch and regional multipliers and time-based discounts are ignored. The base price is suggested.
- Free models (price 0) are not suggested.
- Azure matches are approximate. Check them before applying.
- Cache prices of 0 in the source are treated as not listed. Non-embedding models without an output price are skipped.
- The data is a community snapshot and can be wrong or out of date. It is not a price guarantee.

## Catalog freshness

A snapshot of the data is compiled into every release and works without any network access. Optionally VoidLLM can refresh it online:

```yaml
settings:
  pricing:
    catalog_refresh: true   # default: false
```

When enabled, VoidLLM fetches the public models.dev index at startup and then every 24 hours, downloads only the providers whose content changed, validates the data (finite, non-negative, plausible prices) and swaps the catalog in memory. The refreshed catalog is cached in the `settings` table (key `pricing.catalog_cache`) so a restart does not need the network, and it is used at startup only when it was fetched on or after the bundled snapshot date. A failed cache write is retried on the next run.

The refresh is a plain `GET` of public files from `models.dev` with a 15 second timeout and a 20 MB response cap. Nothing about your instance is sent, not even its version: the `User-Agent` header is just `VoidLLM`. If a refresh fails, the previous catalog stays active and one warning is logged per streak of failures.

## API

All endpoints are under `/api/v1`.

| Endpoint | Role | Description |
|---|---|---|
| `GET /pricing/catalog/lookup?provider=&name=&bedrock_model_id=` | `org_admin` | List price for one model, or 404 when there is none |
| `GET /pricing/catalog/models?provider=&q=&type=&limit=` | `org_admin` | Search the catalog of one provider (required) to find the exact model id: `q` is a case-insensitive substring of the model id, `type` filters by model type (`chat`, `embedding`, ...), `limit` defaults to 50 (maximum 500). Newest release first, with `type`, `release_date` and the list prices (`null` when not listed). Bad input returns 400 with the code `provider_required`, `invalid_provider`, `invalid_query`, `invalid_type` or `invalid_limit` |
| `GET /pricing/catalog/info` | `org_admin` | Source, license, snapshot date, refresh state and number of entries |
| `GET /pricing/suggestions` | `system_admin` | Models without a price or with a stored price that differs from the list price, with `unpriced_count`, `differs_count` and `currency` (always `USD`) |

Suggestions include every model, also those defined in the YAML config. These are flagged `read_only: true` because they cannot be edited through the API; change their `pricing` block in the config file instead.

## Attribution

List price data: [models.dev](https://models.dev), MIT license. Every suggestion shows the source and the snapshot date.

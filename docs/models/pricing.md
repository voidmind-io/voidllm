---
title: "Suggested List Prices"
description: "Official list prices for models, suggested from models.dev and never applied automatically"
section: models
order: 4
---
# Suggested List Prices

Model prices are entered by hand. A model without a price counts as 0 toward cost budgets and cost reports, which silently weakens both. To make that easy to avoid, VoidLLM can suggest the official list price for many hosted models. The price data comes from [models.dev](https://models.dev), a community-maintained database published under the MIT license.

Suggestions never change anything on their own. An admin reviews a suggested price and applies it like a manual edit. Once applied it is an ordinary stored price, and later catalog updates do not change it. The proxy computes costs from stored model prices only.

## What is suggested

| VoidLLM provider | Matched against |
|---|---|
| `openai`, `anthropic` | the model name |
| `gemini` | the model name (models.dev `google`) |
| `vertex` | the model name, also tried with the `@default` suffix |
| `bedrock` | `bedrock_model_id` (falls back to the name). Regional prefixes such as `eu.`, `us.`, `apac.`, `au.`, `jp.` and `global.` are stripped when the exact id is not listed, then the model is matched by its canonical id |
| `azure` | OpenAI model ids only, and always flagged as approximate (Azure deployment names are free-form and prices differ by region) |
| `vllm`, `ollama`, `custom` | never |

Prices are USD per one million tokens: input, output, cached input (cache read) and cache write (the 5 minute tier). Prices are shown as numbers in the same units as the model price fields. If you run VoidLLM with a `settings.currency` other than `USD`, convert before you apply a suggestion, because VoidLLM does not convert currencies.

## Limitations

- Only text token prices are used. Models priced per image, second or character are skipped.
- Tiered prices (for example above 200k context), batch and regional multipliers and time-based discounts are ignored. The base price is suggested.
- Free models (price 0) are not suggested.
- Azure matches are approximate. Check them before applying.
- The data is a community snapshot and can be wrong or out of date. It is not a price guarantee.

## Catalog freshness

A snapshot of the data is compiled into every release and works without any network access. Optionally VoidLLM can refresh it online:

```yaml
settings:
  pricing:
    catalog_refresh: true   # default: false
```

When enabled, VoidLLM fetches the public models.dev index at startup and then every 24 hours, downloads only the providers whose content changed, validates the data (finite, non-negative, plausible prices) and swaps the catalog in memory. The refreshed catalog is cached in the `settings` table (key `pricing.catalog_cache`) so a restart does not need the network, and it is used at startup only when it is newer than the bundled snapshot.

The refresh is a plain `GET` of public files from `models.dev` with a 15 second timeout and a 20 MB response cap. Nothing about your instance is sent besides the `User-Agent` header `VoidLLM/<version>`. If a refresh fails, the previous catalog stays active and one warning is logged per streak of failures.

## API

All endpoints are under `/api/v1`.

| Endpoint | Role | Description |
|---|---|---|
| `GET /pricing/catalog/lookup?provider=&name=&bedrock_model_id=` | `org_admin` | List price for one model, or 404 when there is none |
| `GET /pricing/catalog/info` | `org_admin` | Source, license, snapshot date, refresh state and number of entries |
| `GET /pricing/suggestions` | `system_admin` | Models without a price or with a stored price that differs from the list price |

Suggestions include every model, also those defined in the YAML config. These are flagged `read_only: true` because they cannot be edited through the API; change their `pricing` block in the config file instead.

## Attribution

List price data: [models.dev](https://models.dev), MIT license. Every suggestion shows the source and the snapshot date.

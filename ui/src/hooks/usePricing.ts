import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import apiClient, { ApiError } from '../api/client'

/** Providers whose models have no public list price. */
const NO_LIST_PRICE_PROVIDERS = new Set(['vllm', 'ollama', 'custom'])

/** Reports whether a list price lookup makes sense for the provider. */
export function providerHasListPrice(provider: string): boolean {
  return provider !== '' && !NO_LIST_PRICE_PROVIDERS.has(provider)
}

/** A list price. Optional prices are null when the catalog does not list them (absent is not 0). */
export interface ListPrice {
  input_price_per_1m: number
  output_price_per_1m?: number | null
  cached_input_price_per_1m?: number | null
  cache_write_price_per_1m?: number | null
  approximate?: boolean
  model_id?: string
  canonical_id?: string
}

export interface CatalogMatch extends ListPrice {
  model_id: string
  canonical_id: string
}

export interface CatalogLookupResponse {
  match?: CatalogMatch
  source: string
  snapshot_date: string
}

export interface PriceSet {
  input_price_per_1m: number
  output_price_per_1m: number
  cached_input_price_per_1m?: number
  cache_write_price_per_1m?: number
}

export interface PriceSuggestion {
  model_id: string
  model_name: string
  provider: string
  reason: 'unpriced' | 'differs'
  read_only: boolean
  current: PriceSet
  list: ListPrice
  /** Wildcard entry without a price. It has no list price; `list` holds none. */
  pattern: boolean
}

export interface PriceSuggestionsResponse {
  data: PriceSuggestion[]
  unpriced_count?: number
  differs_count?: number
  source: string
  snapshot_date: string
}

export interface CatalogInfo {
  source: string
  license: string
  snapshot_date: string
  refresh_enabled: boolean
  last_refresh_at?: string
  last_refresh_error_code?: '' | 'network' | 'http_status' | 'too_large' | 'invalid_data'
  entries: number
}

export interface LookupParams {
  provider: string
  name: string
  bedrockModelId?: string
}

/** Returns value after it stayed unchanged for delayMs. */
export function useDebouncedValue<T>(value: T, delayMs: number): T {
  const [debounced, setDebounced] = useState(value)
  useEffect(() => {
    const id = window.setTimeout(() => setDebounced(value), delayMs)
    return () => window.clearTimeout(id)
  }, [value, delayMs])
  return debounced
}

/** Looks up a list price; resolves to null when the catalog has no match. */
export function useCatalogLookup(params: LookupParams, delayMs = 400) {
  const provider = params.provider
  const name = params.name.trim()
  const bedrockModelId = (params.bedrockModelId ?? '').trim()
  // Debounce each primitive on its own so a fresh object never retriggers the effect.
  const dProvider = useDebouncedValue(provider, delayMs)
  const dName = useDebouncedValue(name, delayMs)
  const dBedrock = useDebouncedValue(bedrockModelId, delayMs)
  const enabled = providerHasListPrice(dProvider) && (dName !== '' || dBedrock !== '')
  const query = useQuery({
    queryKey: ['pricing-lookup', dProvider, dName, dBedrock],
    enabled,
    retry: false,
    staleTime: 5 * 60 * 1000,
    queryFn: async ({ signal }): Promise<CatalogLookupResponse | null> => {
      const qs = new URLSearchParams({ provider: dProvider, name: dName })
      if (dBedrock !== '') qs.set('bedrock_model_id', dBedrock)
      try {
        const res = await apiClient<CatalogLookupResponse>(`/pricing/catalog/lookup?${qs}`, { signal })
        return res?.match ? res : null
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })
  // The result belongs to the debounced inputs; it only counts while they equal the
  // current inputs, and never for providers without list prices.
  const isCurrent =
    enabled && dProvider === provider && dName === name && dBedrock === bedrockModelId && providerHasListPrice(provider)
  return { data: isCurrent ? query.data : undefined, isCurrent }
}

/** Fetches list price suggestions for unpriced or differing models (system admin only). */
export function usePriceSuggestions(enabled: boolean) {
  return useQuery({
    queryKey: ['pricing-suggestions'],
    enabled,
    retry: false,
    queryFn: ({ signal }) => apiClient<PriceSuggestionsResponse>('/pricing/suggestions', { signal }),
  })
}

/** Fetches metadata about the bundled price catalog. */
export function usePricingCatalogInfo(enabled: boolean) {
  return useQuery({
    queryKey: ['pricing-catalog-info'],
    enabled,
    retry: false,
    queryFn: ({ signal }) => apiClient<CatalogInfo>('/pricing/catalog/info', { signal }),
  })
}

/** One entry of the catalog model search. Prices are null when the catalog does not list them. */
export interface CatalogModelEntry {
  model_id: string
  canonical_id: string
  type: string
  release_date?: string | null
  input_price_per_1m?: number | null
  output_price_per_1m?: number | null
  cached_input_price_per_1m?: number | null
  cache_write_price_per_1m?: number | null
}

export interface CatalogModelSearchResponse {
  data: CatalogModelEntry[]
  source: string
  snapshot_date: string
}

/** Searches catalog model ids for a provider (org admin and above). The query is debounced. */
export function useCatalogModelSearch(provider: string, q: string, enabled: boolean, delayMs = 300) {
  const dQuery = useDebouncedValue(q.trim(), delayMs)
  const active = enabled && providerHasListPrice(provider)
  const query = useQuery({
    queryKey: ['pricing-catalog-models', provider, dQuery],
    placeholderData: (prev: CatalogModelSearchResponse | undefined, prevQuery) =>
      prevQuery?.queryKey[1] === provider ? prev : undefined,
    enabled: active,
    retry: false,
    staleTime: 5 * 60 * 1000,
    queryFn: ({ signal }) => {
      const qs = new URLSearchParams({ provider, limit: '20' })
      if (dQuery !== '') qs.set('q', dQuery)
      return apiClient<CatalogModelSearchResponse>(`/pricing/catalog/models?${qs}`, { signal })
    },
  })
  return { ...query, active }
}

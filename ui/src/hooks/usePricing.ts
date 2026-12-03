import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import apiClient, { ApiError } from '../api/client'

/** Providers whose models have no public list price. */
const NO_LIST_PRICE_PROVIDERS = new Set(['vllm', 'ollama', 'custom'])

/** Reports whether a list price lookup makes sense for the provider. */
export function providerHasListPrice(provider: string): boolean {
  return provider !== '' && !NO_LIST_PRICE_PROVIDERS.has(provider)
}

export interface ListPrice {
  input_price_per_1m: number
  output_price_per_1m: number
  cached_input_price_per_1m?: number
  cache_write_price_per_1m?: number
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
}

export interface PriceSuggestionsResponse {
  data: PriceSuggestion[]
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
  const debounced = useDebouncedValue(
    { provider: params.provider, name: params.name.trim(), bedrockModelId: (params.bedrockModelId ?? '').trim() },
    delayMs,
  )
  const enabled =
    providerHasListPrice(debounced.provider) &&
    (debounced.name !== '' || debounced.bedrockModelId !== '')
  return useQuery({
    queryKey: ['pricing-lookup', debounced.provider, debounced.name, debounced.bedrockModelId],
    enabled,
    retry: false,
    staleTime: 5 * 60 * 1000,
    queryFn: async ({ signal }): Promise<CatalogLookupResponse | null> => {
      const qs = new URLSearchParams({ provider: debounced.provider, name: debounced.name })
      if (debounced.bedrockModelId !== '') qs.set('bedrock_model_id', debounced.bedrockModelId)
      try {
        const res = await apiClient<CatalogLookupResponse>(`/pricing/catalog/lookup?${qs}`, { signal })
        return res?.match ? res : null
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
  })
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

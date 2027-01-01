import { useQuery, useMutation, useQueryClient, type NetworkMode, type QueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'
import { fetchAllPages } from '../api/allPages'

export interface DeploymentResponse {
  id: string
  model_id: string
  name: string
  provider: string
  base_url: string
  azure_deployment?: string
  azure_api_version?: string
  gcp_project?: string
  gcp_location?: string
  region?: string
  bedrock_model_id?: string
  bedrock_auth?: 'api_key' | 'iam'
  bedrock_role_arn?: string
  weight: number
  priority: number
  is_active: boolean
  pii_filter?: boolean
  functional_probe?: boolean
  has_api_key: boolean
  created_at: string
  updated_at: string
}

export interface ModelResponse {
  id: string
  name: string
  type: string
  provider: string
  base_url: string
  max_context_tokens: number
  input_price_per_1m: number
  output_price_per_1m: number
  cached_input_price_per_1m?: number
  cache_write_price_per_1m?: number
  azure_deployment?: string
  azure_api_version?: string
  gcp_project?: string
  gcp_location?: string
  region?: string
  bedrock_model_id?: string
  bedrock_auth?: 'api_key' | 'iam'
  bedrock_role_arn?: string
  timeout?: string
  drop_params?: string[]
  is_active: boolean
  has_api_key: boolean
  source: string
  /** True when a yaml model is still in voidllm.yaml. Older servers omit it. */
  in_config_file?: boolean
  aliases: string[]
  created_at: string
  updated_at: string
  strategy?: string
  max_retries?: number
  fallback_model_name?: string
  pii_filter?: boolean
  functional_probe?: boolean
  deployments?: DeploymentResponse[]
  is_pattern?: boolean
  match_prefix?: boolean
  probe_model?: string
}

export interface CreateModelParams {
  name: string
  type: string
  provider?: string
  base_url?: string
  api_key?: string
  max_context_tokens?: number
  input_price_per_1m?: number
  output_price_per_1m?: number
  cached_input_price_per_1m?: number
  cache_write_price_per_1m?: number
  azure_deployment?: string
  azure_api_version?: string
  gcp_project?: string
  gcp_location?: string
  region?: string
  bedrock_model_id?: string
  bedrock_auth?: 'api_key' | 'iam'
  bedrock_role_arn?: string
  timeout?: string
  drop_params?: string[]
  aliases?: string[]
  strategy?: string
  max_retries?: number
  fallback_model_name?: string
  pii_filter?: boolean
  functional_probe?: boolean
  probe_model?: string
  match_prefix?: boolean
}

export interface CreateDeploymentParams {
  name: string
  provider: string
  base_url?: string
  api_key?: string
  azure_deployment?: string
  azure_api_version?: string
  gcp_project?: string
  gcp_location?: string
  region?: string
  bedrock_model_id?: string
  bedrock_auth?: 'api_key' | 'iam'
  bedrock_role_arn?: string
  weight?: number
  priority?: number
  pii_filter?: boolean
  functional_probe?: boolean
}

export interface UpdateDeploymentParams {
  name?: string
  provider?: string
  base_url?: string
  api_key?: string
  azure_deployment?: string
  azure_api_version?: string
  region?: string
  bedrock_model_id?: string
  bedrock_auth?: 'api_key' | 'iam'
  bedrock_role_arn?: string
  weight?: number
  priority?: number
  functional_probe?: boolean | null
}

export interface UpdateModelParams {
  name?: string
  type?: string
  provider?: string
  base_url?: string
  api_key?: string
  max_context_tokens?: number
  input_price_per_1m?: number
  output_price_per_1m?: number
  cached_input_price_per_1m?: number
  cache_write_price_per_1m?: number
  azure_deployment?: string
  azure_api_version?: string
  region?: string
  bedrock_model_id?: string
  bedrock_auth?: 'api_key' | 'iam'
  bedrock_role_arn?: string
  timeout?: string
  drop_params?: string[]
  aliases?: string[]
  fallback_model_name?: string | null
  pii_filter?: boolean | null
  functional_probe?: boolean | null
  probe_model?: string
  match_prefix?: boolean
  strategy?: string
  max_retries?: number
}

/** A guarded form passes "always", so that a save while offline fails instead of waiting. */
interface MutationOpts {
  networkMode?: NetworkMode
}

function invalidateModelQueries(queryClient: QueryClient): void {
  for (const key of ['models', 'available-models', 'model-health', 'model-access', 'team-model-access', 'model-options', 'pricing-suggestions']) {
    queryClient.invalidateQueries({ queryKey: [key] })
  }
}

/** Every model, inactive ones included. */
export function useModels() {
  return useQuery({
    queryKey: ['models', 'all'],
    queryFn: async ({ signal }) => ({
      data: await fetchAllPages<ModelResponse>('/models', signal, { params: { include_inactive: 'true' } }),
    }),
  })
}

/** Query key of one model. It starts with 'models', so model mutations refresh it. */
export const modelQueryKey = (modelId: string) => ['models', 'detail', modelId] as const

export function useModel(modelId: string) {
  return useQuery({
    queryKey: modelQueryKey(modelId),
    queryFn: ({ signal }) => apiClient<ModelResponse>(`/models/${encodeURIComponent(modelId)}`, { signal }),
    enabled: modelId !== '',
    // The fetch after a save must fail while offline, not wait with the form locked.
    networkMode: 'always',
  })
}

export function useCreateModel({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: (params: CreateModelParams) =>
      apiClient<ModelResponse>('/models', {
        method: 'POST',
        body: JSON.stringify(params),
      }),
    onSuccess: () => {
      invalidateModelQueries(queryClient)
    },
  })
}

export function useDeleteModel({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: (modelId: string) =>
      apiClient<void>(`/models/${encodeURIComponent(modelId)}`, { method: 'DELETE' }),
    onSuccess: () => {
      invalidateModelQueries(queryClient)
    },
  })
}

export function useUpdateModel({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: ({ modelId, params }: { modelId: string; params: UpdateModelParams }) =>
      apiClient<ModelResponse>(`/models/${encodeURIComponent(modelId)}`, {
        method: 'PATCH',
        body: JSON.stringify(params),
      }),
    onSuccess: () => {
      invalidateModelQueries(queryClient)
    },
  })
}

export function useToggleModel() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ modelId, activate }: { modelId: string; activate: boolean }) =>
      apiClient<ModelResponse>(`/models/${encodeURIComponent(modelId)}/${activate ? 'activate' : 'deactivate'}`, {
        method: 'PATCH',
      }),
    onSuccess: () => {
      invalidateModelQueries(queryClient)
    },
  })
}

export function useCreateDeployment({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: ({ modelId, params }: { modelId: string; params: CreateDeploymentParams }) =>
      apiClient<DeploymentResponse>(`/models/${encodeURIComponent(modelId)}/deployments`, {
        method: 'POST',
        body: JSON.stringify(params),
      }),
    onSuccess: () => {
      invalidateModelQueries(queryClient)
    },
  })
}

export function useUpdateDeployment({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: ({ modelId, deploymentId, params }: { modelId: string; deploymentId: string; params: UpdateDeploymentParams }) =>
      apiClient<DeploymentResponse>(`/models/${encodeURIComponent(modelId)}/deployments/${encodeURIComponent(deploymentId)}`, {
        method: 'PATCH',
        body: JSON.stringify(params),
      }),
    onSuccess: (updated, { modelId }) => {
      // A card opened again before the refetch must not start from the old row.
      queryClient.setQueryData<ModelResponse>(
        modelQueryKey(modelId),
        (model) =>
          model && { ...model, deployments: model.deployments?.map((d) => (d.id === updated.id ? updated : d)) },
      )
      invalidateModelQueries(queryClient)
    },
  })
}

export function useDeleteDeployment({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: ({ modelId, deploymentId }: { modelId: string; deploymentId: string }) =>
      apiClient<void>(`/models/${encodeURIComponent(modelId)}/deployments/${encodeURIComponent(deploymentId)}`, {
        method: 'DELETE',
      }),
    onSuccess: () => {
      invalidateModelQueries(queryClient)
    },
  })
}

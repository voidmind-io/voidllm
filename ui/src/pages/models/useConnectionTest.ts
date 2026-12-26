import { useLayoutEffect, useRef, useState } from 'react'
import apiClient from '../../api/client'
import type { ModelResponse } from '../../hooks/useModels'
import { isPatternName } from '../../lib/modelPattern'
import {
  normalizeBedrockRegion,
  validateBedrockEndpoint,
  validateBedrockRegion,
} from './bedrock'
import { valuesFromModel, type ModelErrors, type ModelFormValues } from './modelForm'

export interface TestResult {
  success: boolean
  message: string
  models?: string[]
  /** Number of models the endpoint returned (may exceed models.length). */
  total?: number
  truncated?: boolean
}

/** Fields whose change makes a test result outdated. */
export const TEST_FIELDS: ReadonlySet<keyof ModelFormValues> = new Set([
  'name',
  'provider',
  'baseUrl',
  'apiKey',
  'azureDeployment',
  'azureApiVersion',
  'region',
  'bedrockModelId',
  'bedrockAuth',
  'bedrockRoleArn',
  'gcpProject',
  'gcpLocation',
  'probeModel',
])

/**
 * The saved values a probe of a stored model depends on. A test result is
 * outdated once this changes.
 */
export function savedProbeSignature(model: ModelResponse): string {
  const values = valuesFromModel(model)
  return JSON.stringify([model.has_api_key, ...[...TEST_FIELDS].map((field) => values[field])])
}

/**
 * Probes the upstream with the values in the form. For a saved model its id is
 * sent along: without a typed key the server then uses the stored one, which it
 * does for the saved provider, address and region only. The test saves nothing.
 * A change of savedSignature drops the result and any probe still running.
 */
export function useConnectionTest(savedModelId?: string, savedSignature = '') {
  const [result, setResult] = useState<TestResult | null>(null)
  const [testing, setTesting] = useState(false)
  const [errors, setErrors] = useState<ModelErrors>({})
  const seqRef = useRef(0)

  // The result leaves in the same render as the new saved values arrive.
  const [testedSignature, setTestedSignature] = useState(savedSignature)
  if (testedSignature !== savedSignature) {
    setTestedSignature(savedSignature)
    setResult(null)
    setTesting(false)
  }
  // A probe started for the old values must not answer for the new ones.
  useLayoutEffect(() => {
    seqRef.current += 1
  }, [savedSignature])

  // Invalidates any in-flight probe so a late response cannot restore a stale result.
  function reset() {
    seqRef.current += 1
    setErrors({})
    setResult(null)
    setTesting(false)
  }

  async function run(v: ModelFormValues) {
    const isBedrock = v.provider === 'bedrock'
    const isIam = isBedrock && v.bedrockAuth === 'iam'
    if (isBedrock) {
      const regionError = validateBedrockRegion(v.region)
      const endpointError = validateBedrockEndpoint(v.bedrockAuth, v.region, v.baseUrl)
      if (regionError || endpointError) {
        reset()
        setErrors({ region: regionError, base_url: endpointError })
        return
      }
    }
    reset()
    const seq = seqRef.current
    setTesting(true)
    try {
      const body: Record<string, string> = {
        provider: v.provider,
        base_url: v.baseUrl.trim(),
      }
      if (savedModelId) body.model_id = savedModelId
      // The server reads an empty api_key like an absent one, so a saved model
      // is sent a typed key only.
      if (!isIam && (!savedModelId || v.apiKey.trim())) body.api_key = v.apiKey.trim()
      if (v.name.trim()) body.model_name = v.name.trim()
      if (v.provider === 'azure') {
        if (v.azureDeployment.trim()) body.azure_deployment = v.azureDeployment.trim()
        if (v.azureApiVersion.trim()) body.azure_api_version = v.azureApiVersion.trim()
      }
      if (v.provider === 'vertex') {
        if (v.gcpProject.trim()) body.gcp_project = v.gcpProject.trim()
        if (v.gcpLocation.trim()) body.gcp_location = v.gcpLocation.trim()
      }
      // A pattern entry names no model of its own, so a chat probe calls this one.
      if ((v.provider === 'gemini' || v.provider === 'vertex') && isPatternName(v.name.trim()) && v.probeModel.trim()) {
        body.probe_model = v.probeModel.trim()
      }
      if (isBedrock) {
        body.region = normalizeBedrockRegion(v.region)
        body.bedrock_model_id = v.bedrockModelId.trim()
        body.bedrock_auth = v.bedrockAuth
        if (isIam && v.bedrockRoleArn.trim()) body.bedrock_role_arn = v.bedrockRoleArn.trim()
      }
      const res = await apiClient<TestResult>('/models/test-connection', {
        method: 'POST',
        body: JSON.stringify(body),
      })
      if (seq !== seqRef.current) return
      setResult(res)
    } catch (err) {
      if (seq !== seqRef.current) return
      setResult({ success: false, message: err instanceof Error ? err.message : 'Test failed' })
    } finally {
      if (seq === seqRef.current) setTesting(false)
    }
  }

  return { result, testing, errors, run, reset }
}

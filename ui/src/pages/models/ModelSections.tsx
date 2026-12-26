import { useId, useState, type ReactNode } from 'react'
import { ModelIdSearch } from '../../components/features/ModelIdSearch'
import { PriceListHint } from '../../components/features/PriceListHint'
import { Button } from '../../components/ui/Button'
import { Anchor } from '../../components/layout/SectionedPage'
import { Input } from '../../components/ui/Input'
import { Select } from '../../components/ui/Select'
import { useModels } from '../../hooks/useModels'
import TabSwitcher from '../../components/ui/TabSwitcher'
import { patternHelp } from './options'
import { cn } from '../../lib/utils'
import {
  BedrockFields,
  DropParamsField,
  FallbackModelField,
  FunctionalProbeField,
  ProbeModelField,
} from './fields'
import type { KeyState } from './keyDestination'
import { RemoveKeyOption } from './KeyNotices'
import type { ModelErrors, ModelFormValues, ModelMode, SetModelValue } from './modelForm'
import {
  BASE_URL_PLACEHOLDERS,
  MODEL_TYPE_OPTIONS,
  PATTERN_PROVIDER_HINT,
  PII_FILTER_OPTIONS,
  STRATEGY_OPTIONS,
  providerOptionsFor,
} from './options'
import { TestModelList } from './TestModelList'
import type { useConnectionTest } from './useConnectionTest'

export interface ModelSectionsProps {
  /** Whether the model already exists. */
  stored: boolean
  values: ModelFormValues
  set: SetModelValue
  errors: ModelErrors
  /** Of a stored model with one endpoint: its stored key and whether it has to be entered again. */
  keyState?: KeyState
  nameError?: string
  isPattern: boolean
  disabled: boolean
  readOnly?: boolean
  test: ReturnType<typeof useConnectionTest>
  /** Takes over a name from the test result without discarding that result. */
  onPickTestModel: (id: string) => void
  /** Deployment cards of a load-balanced model. */
  deployments: ReactNode
  health?: ReactNode
}

export function ModelSections({
  stored,
  values,
  set,
  errors,
  keyState,
  nameError,
  isPattern,
  disabled,
  readOnly,
  test,
  onPickTestModel,
  deployments,
  health,
}: ModelSectionsProps) {
  const single = values.mode === 'single'
  const isAzure = values.provider === 'azure'
  const isBedrock = values.provider === 'bedrock'
  const isIam = isBedrock && values.bedrockAuth === 'iam'

  // A test without a typed key reaches the saved provider and address only.
  const testNeedsKey = Boolean(keyState?.movedFromStored) && !isIam && !values.apiKey.trim()
  const testHintId = useId()

  const { data: modelsData } = useModels()
  /** The fallback that a type change removed. */
  const [droppedFallback, setDroppedFallback] = useState('')

  function changeType(type: string) {
    set('type', type)
    const name = values.fallbackModelName
    // Without the list nothing can be checked: only the type the form already has keeps it.
    const fits = modelsData ? modelsData.data.find((m) => m.name === name)?.type === type : type === values.type
    if (name && !fits) {
      set('fallbackModelName', '')
      setDroppedFallback(name)
    }
  }

  const fallback = (
    <FallbackModelField
      value={values.fallbackModelName}
      onChange={(v) => set('fallbackModelName', v)}
      dropped={values.fallbackModelName === '' ? droppedFallback : ''}
      modelName={values.name}
      modelType={values.type}
      disabled={disabled}
    />
  )

  return (
    <>
      <Anchor id="general" title="General">
        <Input
          label="Name"
          value={values.name}
          onChange={(e) => set('name', e.target.value)}
          placeholder="e.g. gpt-4o or claude-*"
          description={isPattern && !nameError ? patternHelp(values.name.trim()) : undefined}
          error={nameError}
          disabled={disabled}
        />
        {!readOnly && (stored || single) && (
          <ModelIdSearch provider={values.provider} onSelect={(id) => set('name', id)} disabled={disabled} />
        )}
        <Select
          label="Type"
          options={MODEL_TYPE_OPTIONS}
          value={values.type}
          onChange={changeType}
          error={errors.type}
          disabled={disabled}
        />
        {!isPattern && (
          <Input
            label="Aliases"
            value={values.aliases}
            onChange={(e) => set('aliases', e.target.value)}
            placeholder="default, gpt4, latest"
            description="Comma-separated. Must be globally unique."
            disabled={disabled}
          />
        )}
        <Input
          label="Max Context Tokens"
          type="number"
          value={values.maxContextTokens}
          onChange={(e) => set('maxContextTokens', e.target.value)}
          placeholder="e.g. 128000"
          disabled={disabled}
        />
      </Anchor>

      <Anchor id="upstream" title="Upstream and access">
        {!stored && (
          <TabSwitcher
            className=""
            tabs={[
              { key: 'single', label: 'Single Endpoint' },
              { key: 'loadbalanced', label: 'Load Balanced' },
            ]}
            activeKey={values.mode}
            onChange={(key) => set('mode', key as ModelMode)}
            disabled={disabled}
          />
        )}
        {!single ? (
          <p className="text-sm text-text-tertiary">
            Load balanced: provider, endpoint and key are set on each deployment.
          </p>
        ) : (
          <>
            <Select
              label="Provider"
              options={providerOptionsFor(isPattern)}
              value={values.provider}
              onChange={(v) => {
                if (v === values.provider) return
                set('provider', v)
                // A key and, for a new model, a URL belong to the provider they were typed for.
                set('apiKey', '')
                if (!stored) set('baseUrl', '')
              }}
              error={errors.provider}
              disabled={disabled}
            />
            {isPattern && <p className="-mt-2 text-xs text-text-tertiary">{PATTERN_PROVIDER_HINT}</p>}
            <Input
              label="Base URL"
              value={values.baseUrl}
              onChange={(e) => set('baseUrl', e.target.value)}
              placeholder={BASE_URL_PLACEHOLDERS[values.provider] ?? 'https://'}
              error={errors.base_url}
              disabled={disabled}
            />
            {stored && isBedrock && (
              <div>
                <Button variant="secondary" size="sm" onClick={() => set('baseUrl', '')} disabled={disabled}>
                  Use regional endpoint
                </Button>
              </div>
            )}
            {!isIam && (
              <Input
                label="API Key"
                type="password"
                autoComplete="new-password"
                value={values.apiKey}
                onChange={(e) => set('apiKey', e.target.value)}
                placeholder={
                  keyState?.remove
                    ? ''
                    : keyState?.missing
                      ? 'Enter the API key'
                      : keyState?.stored
                        ? 'Leave empty to keep current key'
                        : 'sk-...'
                }
                description={
                  keyState?.remove
                    ? 'The stored key is removed when you save.'
                    : keyState?.stored
                      ? 'Leave empty to keep current key. Enter a new value to replace.'
                      : stored
                        ? 'No key stored. Encrypted at rest, never shown again'
                        : 'Encrypted at rest, never shown again'
                }
                error={keyState?.missing ? keyState.error : errors.api_key}
                disabled={disabled}
              />
            )}
            {keyState?.canRemove && (
              <RemoveKeyOption
                checked={keyState.remove}
                onChange={(checked) => set('removeKeyFor', checked ? keyState.target : '')}
                disabled={disabled}
              />
            )}
            {isBedrock && (
              <BedrockFields
                region={values.region}
                bedrockModelId={values.bedrockModelId}
                auth={values.bedrockAuth}
                roleArn={values.bedrockRoleArn}
                onRegionChange={(v) => set('region', v)}
                onBedrockModelIdChange={(v) => set('bedrockModelId', v)}
                onAuthChange={(v) => set('bedrockAuth', v)}
                onRoleArnChange={(v) => set('bedrockRoleArn', v)}
                regionError={errors.region}
                bedrockModelIdError={errors.bedrock_model_id}
                roleArnError={errors.bedrock_role_arn}
                disabled={disabled}
              />
            )}
            {isAzure && (
              <>
                <Input
                  label="Azure Deployment"
                  value={values.azureDeployment}
                  onChange={(e) => set('azureDeployment', e.target.value)}
                  placeholder="e.g. gpt-4o-deployment"
                  disabled={disabled}
                />
                <Input
                  label="Azure API Version"
                  value={values.azureApiVersion}
                  onChange={(e) => set('azureApiVersion', e.target.value)}
                  placeholder="e.g. 2024-02-01"
                  disabled={disabled}
                />
              </>
            )}
            {!readOnly && (
              <div className="space-y-2">
                <div className="flex flex-wrap items-center gap-3">
                  <Button
                    variant="secondary"
                    size="sm"
                    loading={test.testing}
                    disabled={
                      disabled ||
                      (isBedrock ? !values.region.trim() || !values.bedrockModelId.trim() : !values.baseUrl.trim())
                    }
                    onClick={() => void test.run(values)}
                    aria-describedby={testNeedsKey ? testHintId : undefined}
                  >
                    Test Connection
                  </Button>
                  {test.result && (
                    <span role="status" className={cn('text-sm', test.result.success ? 'text-success' : 'text-error')}>
                      {test.result.success ? '✓' : '✗'} {test.result.message}
                    </span>
                  )}
                </div>
                {testNeedsKey && (
                  <p id={testHintId} className="text-xs text-text-tertiary">
                    Enter the API key above to test this provider and address. The stored key is only used for the saved
                    ones.
                  </p>
                )}
                {test.result?.success && test.result.models && (
                  <TestModelList
                    models={test.result.models}
                    total={test.result.total}
                    truncated={test.result.truncated}
                    onPick={onPickTestModel}
                    disabled={disabled}
                  />
                )}
              </div>
            )}
            {fallback}
          </>
        )}
      </Anchor>

      {!single && (
        <Anchor id="deployments" title="Deployments and routing">
          <Select
            label="Strategy"
            options={STRATEGY_OPTIONS}
            value={values.strategy}
            onChange={(v) => set('strategy', v)}
            disabled={disabled}
          />
          <Input
            label="Max Retries"
            type="number"
            value={values.maxRetries}
            onChange={(e) => set('maxRetries', e.target.value)}
            placeholder="0"
            disabled={disabled}
          />
          {fallback}
          <div className="border-t border-border pt-4">{deployments}</div>
        </Anchor>
      )}

      <Anchor id="limits" title="Limits and prices">
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Input
            label="Input Price per 1M tokens (USD)"
            type="number"
            value={values.inputPrice}
            onChange={(e) => set('inputPrice', e.target.value)}
            placeholder="e.g. 2.50"
            disabled={disabled}
          />
          <Input
            label="Output Price per 1M tokens (USD)"
            type="number"
            value={values.outputPrice}
            onChange={(e) => set('outputPrice', e.target.value)}
            placeholder="e.g. 10.00"
            disabled={disabled}
          />
          <Input
            label="Cached Input Price per 1M tokens (USD)"
            description="Leave empty to bill cached reads at the input price"
            type="number"
            value={values.cachedInputPrice}
            onChange={(e) => set('cachedInputPrice', e.target.value)}
            placeholder="e.g. 0.25"
            disabled={disabled}
          />
          <Input
            label="Cache Write Price per 1M tokens (USD)"
            description="Leave empty to use the input price"
            type="number"
            value={values.cacheWritePrice}
            onChange={(e) => set('cacheWritePrice', e.target.value)}
            placeholder="e.g. 3.75"
            disabled={disabled}
          />
        </div>
        {!readOnly && (
          <PriceListHint
            mode={stored ? 'edit' : 'create'}
            provider={values.provider}
            name={values.name}
            bedrockModelId={isBedrock ? values.bedrockModelId : undefined}
            values={{
              input: values.inputPrice,
              output: values.outputPrice,
              cachedInput: values.cachedInputPrice,
              cacheWrite: values.cacheWritePrice,
            }}
            disabled={disabled}
            onApply={(v) => {
              set('inputPrice', v.input)
              set('outputPrice', v.output)
              set('cachedInputPrice', v.cachedInput)
              set('cacheWritePrice', v.cacheWrite)
            }}
          />
        )}
        <Input
          label="Timeout"
          value={values.timeout}
          onChange={(e) => set('timeout', e.target.value)}
          placeholder="e.g. 30s, 2m, 5m"
          description="Per-model upstream timeout. Empty = use global default."
          disabled={disabled}
        />
        <DropParamsField value={values.dropParams} onChange={(v) => set('dropParams', v)} disabled={disabled} />
      </Anchor>

      <Anchor id="privacy" title="Privacy">
        <div>
          <Select
            label="PII Filter"
            options={PII_FILTER_OPTIONS}
            value={values.piiFilter}
            onChange={(v) => set('piiFilter', v)}
            disabled={disabled}
          />
          <p className="text-xs text-text-tertiary mt-1">
            Controls the PII filter for requests to this model. Default applies network-based rules.
          </p>
        </div>
      </Anchor>

      <Anchor id="health" title="Health">
        {health}
        <FunctionalProbeField
          value={values.functionalProbe}
          onChange={(v) => set('functionalProbe', v)}
          disabled={disabled}
        />
        {isPattern && (
          <ProbeModelField value={values.probeModel} onChange={(v) => set('probeModel', v)} disabled={disabled} />
        )}
      </Anchor>
    </>
  )
}

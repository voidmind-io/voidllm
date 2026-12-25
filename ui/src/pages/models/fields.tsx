import { Button } from '../../components/ui/Button'
import { useMemo } from 'react'
import { Input } from '../../components/ui/Input'
import { Select } from '../../components/ui/Select'
import type { SelectOption } from '../../components/ui/Select'
import { useLicense } from '../../hooks/useLicense'
import { useModels } from '../../hooks/useModels'
import { isPatternName } from '../../lib/modelPattern'
import { cn, loadFailure } from '../../lib/utils'
import { BEDROCK_AUTH_OPTIONS, toBedrockAuth, type BedrockAuth } from './bedrock'
import {
  DROP_PARAM_OPTIONS,
  FUNCTIONAL_PROBE_DEPLOYMENT_OPTIONS,
  FUNCTIONAL_PROBE_HELP,
  FUNCTIONAL_PROBE_OPTIONS,
} from './options'

interface ProbeModelFieldProps {
  value: string
  onChange: (v: string) => void
  disabled?: boolean
}

export function ProbeModelField({ value, onChange, disabled }: ProbeModelFieldProps) {
  return (
    <Input
      label="Probe model"
      value={value}
      onChange={(e) => onChange(e.target.value)}
      placeholder="e.g. claude-haiku-4-5"
      description="Optional. A concrete model id used for health probes of this pattern entry."
      disabled={disabled}
    />
  )
}

interface DropParamsFieldProps {
  value: string[]
  onChange: (next: string[]) => void
  disabled?: boolean
}

/** Multi-select of request parameters to strip before forwarding upstream. */
export function DropParamsField({ value, onChange, disabled }: DropParamsFieldProps) {
  const toggle = (param: string) => {
    onChange(value.includes(param) ? value.filter((p) => p !== param) : [...value, param])
  }
  return (
    <div>
      <span className="block text-sm font-medium text-text-secondary mb-1.5">Drop parameters</span>
      <div className="flex flex-wrap gap-2" role="group" aria-label="Drop parameters">
        {DROP_PARAM_OPTIONS.map((param) => {
          const selected = value.includes(param)
          return (
            <button
              key={param}
              type="button"
              aria-pressed={selected}
              disabled={disabled}
              onClick={() => toggle(param)}
              className={cn(
                'px-2.5 py-1 rounded-full text-xs font-mono border transition-colors disabled:opacity-50',
                selected
                  ? 'bg-accent/20 border-accent text-text-primary'
                  : 'bg-bg-tertiary border-border text-text-secondary hover:border-accent/50',
              )}
            >
              {param}
            </button>
          )
        })}
      </div>
      <p className="text-xs text-text-tertiary mt-1.5">
        Removed from requests before forwarding. Claude 5.5 models: temperature, top_p, top_k.
      </p>
    </div>
  )
}

interface FunctionalProbeFieldProps {
  value: string
  onChange: (value: string) => void
  disabled?: boolean
  /** Deployment rows inherit from the model, so their Default label differs. */
  deployment?: boolean
}

/** Select for the tri-state functional health probe setting of a model or deployment. */
export function FunctionalProbeField({ value, onChange, disabled, deployment }: FunctionalProbeFieldProps) {
  return (
    <div>
      <Select
        label="Functional health probe"
        options={deployment ? FUNCTIONAL_PROBE_DEPLOYMENT_OPTIONS : FUNCTIONAL_PROBE_OPTIONS}
        value={value}
        onChange={onChange}
        disabled={disabled}
      />
      <p className="text-xs text-text-tertiary mt-1">{FUNCTIONAL_PROBE_HELP}</p>
    </div>
  )
}

interface BedrockFieldsProps {
  region: string
  bedrockModelId: string
  auth: BedrockAuth
  roleArn: string
  onRegionChange: (value: string) => void
  onBedrockModelIdChange: (value: string) => void
  onAuthChange: (value: BedrockAuth) => void
  onRoleArnChange: (value: string) => void
  regionError?: string
  bedrockModelIdError?: string
  roleArnError?: string
  disabled?: boolean
}

export function BedrockFields({
  region,
  bedrockModelId,
  auth,
  roleArn,
  onRegionChange,
  onBedrockModelIdChange,
  onAuthChange,
  onRoleArnChange,
  regionError,
  bedrockModelIdError,
  roleArnError,
  disabled,
}: BedrockFieldsProps) {
  return (
    <>
      <Input
        label="AWS Region"
        value={region}
        onChange={(e) => onRegionChange(e.target.value)}
        placeholder="eu-central-1"
        error={regionError}
        disabled={disabled}
      />
      <Input
        label="Bedrock Model ID"
        value={bedrockModelId}
        onChange={(e) => onBedrockModelIdChange(e.target.value)}
        placeholder="eu.anthropic.claude-sonnet-4-5-20250929-v1:0"
        error={bedrockModelIdError}
        disabled={disabled}
      />
      <Select
        label="Authentication"
        options={BEDROCK_AUTH_OPTIONS}
        value={auth}
        onChange={(v) => onAuthChange(toBedrockAuth(v))}
        disabled={disabled}
      />
      {auth === 'iam' && (
        <Input
          label="Role ARN (optional)"
          value={roleArn}
          onChange={(e) => onRoleArnChange(e.target.value)}
          placeholder="arn:aws:iam::123456789012:role/voidllm-bedrock"
          description="Leave empty to use the credentials of the VoidLLM process: environment, profile, IRSA or instance role."
          error={roleArnError}
          disabled={disabled}
        />
      )}
    </>
  )
}

interface FallbackModelFieldProps {
  value: string
  onChange: (value: string) => void
  /** Name and type of the edited model. Only other models of its type are offered. */
  modelName: string
  modelType: string
  disabled?: boolean
  /** Name of a selection that a type change removed. */
  dropped?: string
}

/** Select for the model that requests fail over to, gated by the license. */
export function FallbackModelField({ value, onChange, modelName, modelType, disabled, dropped }: FallbackModelFieldProps) {
  const { data: license } = useLicense()
  const modelList = useModels()
  const modelsData = modelList.data
  const hasFallbackFeature = license?.features.includes('fallback_chains') ?? false

  const options: SelectOption[] = useMemo(() => {
    const allModels = modelsData?.data ?? []
    return [
      { value: '', label: 'None' },
      ...allModels
        .filter((m) => m.name !== modelName && m.type === modelType && !isPatternName(m.name))
        .map((m) => ({ value: m.name, label: m.name })),
    ]
  }, [modelsData, modelName, modelType])

  return (
    <div>
      <Select
        label="Fallback Model"
        options={options}
        value={value}
        onChange={onChange}
        disabled={disabled || !hasFallbackFeature}
        error={loadFailure(modelList, 'Models')}
      />
      {dropped && (
        <p role="status" className="text-xs text-warning mt-1">
          Fallback "{dropped}" was removed: it does not match the model type.
        </p>
      )}
      {!hasFallbackFeature && value && !disabled && (
        <Button variant="secondary" size="sm" className="mt-2" onClick={() => onChange('')}>
          Remove fallback
        </Button>
      )}
      {!hasFallbackFeature && (
        <p className="text-xs text-text-tertiary mt-1">
          Available with an Enterprise license.
        </p>
      )}
      {hasFallbackFeature && license?.fallback_max_depth === 0 && (
        <p className="text-xs text-amber-400 mt-1">
          Fallback is configured but disabled. Set fallback_max_depth in your server config to enable.
        </p>
      )}
      {hasFallbackFeature && (license?.fallback_max_depth ?? 0) > 0 && (
        <p className="text-xs text-text-tertiary mt-1">
          When this model fails, requests automatically retry on the fallback model.
        </p>
      )}
    </div>
  )
}

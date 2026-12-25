import type { Ref } from 'react'
import { Button } from '../../components/ui/Button'
import { Input } from '../../components/ui/Input'
import { Select } from '../../components/ui/Select'
import type { DeploymentErrors, DeploymentValues } from './deploymentForm'
import type { KeyState } from './keyDestination'
import { RemoveKeyOption } from './KeyNotices'
import { BedrockFields, FunctionalProbeField } from './fields'
import { BASE_URL_PLACEHOLDERS, PROVIDER_OPTIONS } from './options'

export interface DeploymentFieldsProps {
  values: DeploymentValues
  onChange: (values: DeploymentValues) => void
  errors: DeploymentErrors
  disabled?: boolean
  /** The deployment exists on the server: empty URL and key keep what is stored. */
  stored?: boolean
  /** Of a stored deployment: its stored key and whether it has to be entered again. */
  keyState?: KeyState
  apiKeyRef?: Ref<HTMLInputElement>
}

/** The inputs of one deployment, the same for new and stored deployments. */
export function DeploymentFields({ values, onChange, errors, disabled, stored = false, keyState, apiKeyRef }: DeploymentFieldsProps) {
  const isAzure = values.provider === 'azure'
  const isBedrock = values.provider === 'bedrock'
  const isIam = isBedrock && values.bedrockAuth === 'iam'
  const set = <K extends keyof DeploymentValues>(field: K, value: DeploymentValues[K]) =>
    onChange({ ...values, [field]: value })

  return (
    <>
      <Input
        label="Name"
        value={values.name}
        onChange={(e) => set('name', e.target.value)}
        placeholder="e.g. primary"
        error={errors.name}
        disabled={disabled}
        autoFocus
      />
      <Select
        label="Provider"
        options={PROVIDER_OPTIONS}
        value={values.provider}
        onChange={(v) => {
          // A key and, for a new deployment, a URL belong to the provider they were typed for.
          if (v !== values.provider) {
            onChange({ ...values, provider: v, apiKey: '', baseUrl: stored ? values.baseUrl : '' })
          }
        }}
        error={errors.provider}
        disabled={disabled}
      />
      <Input
        label="Base URL"
        value={values.baseUrl}
        onChange={(e) => set('baseUrl', e.target.value)}
        placeholder={BASE_URL_PLACEHOLDERS[values.provider] ?? 'https://'}
        error={errors.base_url}
        description={stored && !isBedrock ? 'Leave empty to keep current' : undefined}
        disabled={disabled}
      />
      {isBedrock && stored && (
        <div>
          <Button variant="secondary" size="sm" onClick={() => set('baseUrl', '')} disabled={disabled}>
            Use regional endpoint
          </Button>
        </div>
      )}
      {!isIam && (
        <Input
          ref={apiKeyRef}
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
                  ? 'Leave empty to keep current'
                  : 'sk-...'
          }
          description={
            keyState?.remove
              ? 'The stored key is removed when you save.'
              : keyState?.stored
                ? 'Leave empty to keep current key'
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
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <Input
          label="Weight"
          type="number"
          value={values.weight}
          onChange={(e) => set('weight', e.target.value)}
          placeholder="1"
          disabled={disabled}
        />
        <Input
          label="Priority"
          type="number"
          value={values.priority}
          onChange={(e) => set('priority', e.target.value)}
          placeholder="0"
          disabled={disabled}
        />
      </div>
      <FunctionalProbeField
        value={values.functionalProbe}
        onChange={(v) => set('functionalProbe', v)}
        disabled={disabled}
        deployment
      />
    </>
  )
}

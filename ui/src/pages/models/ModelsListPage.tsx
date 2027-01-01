import { useMemo, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { PriceReviewDialog } from '../../components/features/PriceReviewDialog'
import { Badge } from '../../components/ui/Badge'
import { Banner } from '../../components/ui/Banner'
import { Button } from '../../components/ui/Button'
import { ModelsLoadError } from '../../components/features/ModelsLoadError'
import { ConfirmDialog } from '../../components/ui/Dialog'
import { PageHeader } from '../../components/ui/PageHeader'
import { PatternBadge } from '../../components/ui/PatternBadge'
import { ReasonTooltip } from '../../components/ui/ReasonTooltip'
import { StatCard } from '../../components/ui/StatCard'
import { Table } from '../../components/ui/Table'
import type { Column } from '../../components/ui/Table'
import { Toggle } from '../../components/ui/Toggle'
import { useMe } from '../../hooks/useMe'
import { useDeleteDeployment, useDeleteModel, useModels, useToggleModel } from '../../hooks/useModels'
import type { DeploymentResponse, ModelResponse } from '../../hooks/useModels'
import { usePriceSuggestions, usePricingCatalogInfo } from '../../hooks/usePricing'
import { useToast } from '../../hooks/useToast'
import { isPatternName } from '../../lib/modelPattern'
import { isKnownProvider, providerBadgeVariant } from '../../lib/providers'
import { deleteBlockedReason } from './deleteRule'
import { HealthBadge } from './HealthBadge'
import { modelHealth } from './health'
import { IconActivity, IconLayers, IconPauseCircle, IconPencil, IconTrash } from './icons'
import { providerLabels, typeBadgeVariant, typeLabels } from './options'
import { useHealthByName } from './useHealthByName'

export default function ModelsListPage() {
  const [deleteModelId, setDeleteModelId] = useState<string | null>(null)
  const [expandedModels, setExpandedModels] = useState<Set<string>>(new Set())
  const [deleteDeployment, setDeleteDeployment] = useState<{ modelId: string; deploymentId: string } | null>(null)

  const { data: models, isLoading, isError, error, refetch } = useModels()
  const healthByName = useHealthByName()
  const navigate = useNavigate()
  const { data: me } = useMe()
  const isSystemAdmin = me?.is_system_admin === true
  const { data: suggestionData } = usePriceSuggestions(isSystemAdmin)
  const { data: catalogInfo } = usePricingCatalogInfo(isSystemAdmin)
  const [showPriceReview, setShowPriceReview] = useState(false)
  const deleteModel = useDeleteModel()
  const toggleModel = useToggleModel()
  const deleteDeploymentMutation = useDeleteDeployment()
  const { toast } = useToast()

  const allModels = models?.data ?? []
  const listFailed = isError && !models
  const activeCount = allModels.filter((m) => m.is_active).length
  const inactiveCount = allModels.length - activeCount

  const suggestions = useMemo(
    () => (Array.isArray(suggestionData?.data) ? suggestionData.data : []),
    [suggestionData],
  )
  // Wildcard entries without a price have no list price, so they are counted apart.
  const patternCount = suggestions.filter((s) => s.pattern).length
  const unpricedSuggestionIds = useMemo(
    () => new Set(suggestions.filter((s) => s.reason === 'unpriced' && !s.pattern).map((s) => s.model_id)),
    [suggestions],
  )
  const unpricedCount = unpricedSuggestionIds.size
  const differsCount = suggestions.length - patternCount - unpricedCount

  const unpricedText =
    unpricedCount > 0
      ? `${unpricedCount} ${unpricedCount === 1 ? 'model has' : 'models have'} no price and a list price is available`
      : undefined
  const differsText =
    differsCount > 0
      ? `${differsCount} ${differsCount === 1 ? 'model differs' : 'models differ'} from the current list price`
      : undefined
  const patternText =
    patternCount > 0
      ? `${patternCount} wildcard ${patternCount === 1 ? 'entry has' : 'entries have'} no price and no list price`
      : undefined
  const [bannerTitle, ...bannerDetails] = [unpricedText, differsText, patternText].filter(
    (text): text is string => text !== undefined,
  )

  const columns: Column<ModelResponse>[] = [
    {
      key: 'name',
      header: 'Name',
      render: (row) => (
        <span className="inline-flex items-center gap-2">
          <Link to={`/models/${row.id}`} className="font-mono text-text-primary text-sm hover:text-accent hover:underline">
            {row.name}
          </Link>
          {row.is_pattern && <PatternBadge />}
          {!isPatternName(row.name) && unpricedSuggestionIds.has(row.id) && (
            <span
              title="List price available"
              aria-label="List price available"
              role="img"
              className="text-accent"
            >
              <svg className="h-3.5 w-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2} aria-hidden="true">
                <path strokeLinecap="round" strokeLinejoin="round" d="M12 6v12m-3-2.8.9.9c1.2.9 3 .9 4.2 0 1.2-1 1.2-2.5 0-3.4-.6-.5-1.4-.7-2.1-.9-.7-.2-1.5-.4-2.1-.9-1.2-1-1.2-2.5 0-3.4 1.2-.9 3-.9 4.2 0l.9.9" />
              </svg>
            </span>
          )}
        </span>
      ),
    },
    {
      key: 'provider',
      header: 'Provider',
      render: (row) => {
        const depCount = row.deployments?.length ?? 0
        if (depCount > 0) {
          return (
            <div className="flex items-center gap-2">
              <Badge variant="info">{depCount} deployments</Badge>
              {row.strategy && <Badge variant="muted">{row.strategy}</Badge>}
            </div>
          )
        }
        const key = isKnownProvider(row.provider) ? row.provider : 'custom'
        return (
          <Badge variant={providerBadgeVariant[key]}>
            {providerLabels[key]}
          </Badge>
        )
      },
    },
    {
      key: 'type',
      header: 'Type',
      render: (row) => (
        <Badge variant={typeBadgeVariant[row.type] ?? 'muted'}>
          {typeLabels[row.type] ?? row.type ?? 'Chat'}
        </Badge>
      ),
    },
    {
      key: 'health',
      header: 'Health',
      render: (row) => <HealthBadge info={modelHealth(row, healthByName)} />,
    },
    {
      key: 'aliases',
      header: 'Aliases',
      render: (row) => {
        const list = row.aliases ?? []
        if (list.length === 0) return <span className="text-text-tertiary">-</span>
        return (
          <div className="flex flex-wrap gap-1">
            {list.map((a) => (
              <Badge key={a} variant="muted">{a}</Badge>
            ))}
          </div>
        )
      },
    },
    {
      key: 'max_context_tokens',
      header: 'Context',
      render: (row) =>
        row.max_context_tokens > 0 ? (
          <span className="text-text-secondary">
            {row.max_context_tokens.toLocaleString()}
          </span>
        ) : (
          <span className="text-text-tertiary">-</span>
        ),
    },
    {
      key: 'source',
      header: 'Source',
      render: (row) => (
        <Badge variant={row.source === 'yaml' ? 'muted' : 'default'}>
          {row.source}
        </Badge>
      ),
    },
    {
      key: 'is_active',
      header: 'Status',
      render: (row) => (
        <Toggle
          aria-label={`Toggle ${row.name} active`}
          checked={row.is_active}
          onChange={(activate) =>
            toggleModel.mutate(
              { modelId: row.id, activate },
              {
                onError: (err) => {
                  toast({
                    variant: 'error',
                    message:
                      err instanceof Error
                        ? err.message
                        : 'Failed to update model status',
                  })
                },
              },
            )
          }
          disabled={toggleModel.isPending && toggleModel.variables?.modelId === row.id}
          size="sm"
        />
        ),
    },
    {
      key: 'actions',
      header: '',
      align: 'right',
      render: (row) => {
        const isApi = row.source === 'api'
        const blocked = deleteBlockedReason(row)
        return (
          <div className="flex items-center justify-end gap-1">
            {isApi && !row.deployments?.length && row.strategy && (
              <Link
                to={`/models/${row.id}#deployments`}
                state={{ addDeployment: true }}
                title="Add deployment"
                aria-label="Add deployment"
                className="p-1.5 rounded-md text-text-tertiary hover:text-accent hover:bg-accent/10 transition-colors"
              >
                <svg className="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2} aria-hidden="true">
                  <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
                </svg>
              </Link>
            )}
            {isApi && (
              <Link
                to={`/models/${row.id}`}
                title="Edit model"
                aria-label="Edit model"
                className="p-1.5 rounded-md text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors"
              >
                <IconPencil />
              </Link>
            )}
            {blocked ? (
              <ReasonTooltip reason={blocked}>
                {(describedBy) => (
                  <button
                    type="button"
                    aria-disabled="true"
                    aria-describedby={describedBy}
                    aria-label="Delete model"
                    className="p-1.5 rounded-md text-text-tertiary opacity-40 cursor-not-allowed focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
                  >
                    <IconTrash />
                  </button>
                )}
              </ReasonTooltip>
            ) : (
              <button
                type="button"
                onClick={() => setDeleteModelId(row.id)}
                disabled={deleteModel.isPending && deleteModelId === row.id}
                title="Delete model"
                aria-label="Delete model"
                className="p-1.5 rounded-md text-text-tertiary hover:text-error hover:bg-error/10 transition-colors disabled:opacity-40"
              >
                <IconTrash />
              </button>
            )}
          </div>
        )
      },
    },
  ]

  function handleDelete() {
    if (!deleteModelId) return
    // A refetch while the dialog was open may have locked the model.
    const target = allModels.find((m) => m.id === deleteModelId)
    if (target && deleteBlockedReason(target)) {
      setDeleteModelId(null)
      return
    }
    deleteModel.mutate(deleteModelId, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'Model deleted' })
        setDeleteModelId(null)
      },
      onError: (err) => {
        toast({
          variant: 'error',
          message: err instanceof Error ? err.message : 'Failed to delete model',
        })
        setDeleteModelId(null)
      },
    })
  }

  function handleDeleteDeployment() {
    if (!deleteDeployment) return
    deleteDeploymentMutation.mutate(
      { modelId: deleteDeployment.modelId, deploymentId: deleteDeployment.deploymentId },
      {
        onSuccess: () => {
          toast({ variant: 'success', message: 'Deployment deleted' })
          setDeleteDeployment(null)
        },
        onError: (err) => {
          toast({
            variant: 'error',
            message: err instanceof Error ? err.message : 'Failed to delete deployment',
          })
          setDeleteDeployment(null)
        },
      },
    )
  }

  return (
    <>
      <PageHeader
        title="Models"
        description="System model registry"
        actions={
          <Button onClick={() => navigate('/models/new')}>Add Model</Button>
        }
      />

      {isSystemAdmin && suggestions.length > 0 && (
        <div className="mb-6 flex flex-col gap-3 sm:flex-row sm:items-center">
          <Banner
            className="flex-1"
            variant="info"
            title={bannerTitle}
            description={bannerDetails.length > 0 ? bannerDetails.join('. ') : undefined}
          />
          <Button variant="secondary" onClick={() => setShowPriceReview(true)}>
            Review
          </Button>
        </div>
      )}

      {listFailed ? (
        <ModelsLoadError error={error} onRetry={() => void refetch()} />
      ) : (
        <>
        {/* Stat cards */}
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-4 mb-6">
          <StatCard
            label="Total Models"
            value={isLoading ? '-' : allModels.length}
            icon={<IconLayers />}
            iconColor="purple"
          />
          <StatCard
            label="Active"
            value={isLoading ? '-' : activeCount}
            icon={<IconActivity />}
            iconColor="green"
          />
          <StatCard
            label="Inactive"
            value={isLoading ? '-' : inactiveCount}
            icon={<IconPauseCircle />}
            iconColor="yellow"
          />
        </div>

        <Table<ModelResponse>
          columns={columns}
          data={allModels}
          keyExtractor={(row) => row.id}
          loading={isLoading}
          emptyMessage="No models configured"
          expandedKeys={expandedModels}
          onToggleExpand={(key) => {
            setExpandedModels((prev) => {
              const next = new Set(prev)
              if (next.has(key)) next.delete(key)
              else next.add(key)
              return next
            })
          }}
          renderExpandedRow={(row) => {
            if (!row.deployments?.length) return null
            const isApi = row.source === 'api'
            return (
              <div className="py-3" style={{ paddingLeft: 'calc(2rem + 1rem + 1rem)' }}>
                {row.deployments?.length ? (
                  <table className="min-w-full">
                    <thead>
                      <tr className="border-b border-border/40">
                        <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Deployment</th>
                        <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Provider</th>
                        <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Health</th>
                        <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Base URL</th>
                        <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Weight</th>
                        <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Priority</th>
                        {isApi && (
                          <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-right">Actions</th>
                        )}
                      </tr>
                    </thead>
                    <tbody>
                      {row.deployments.map((dep: DeploymentResponse) => (
                        <tr key={dep.id} className="border-b border-border/20 last:border-b-0">
                          <td className="px-3 py-2 text-sm">
                            <span className="font-mono text-text-secondary">{dep.name}</span>
                          </td>
                          <td className="px-3 py-2 text-sm">
                            <Badge
                              variant={providerBadgeVariant[dep.provider as keyof typeof providerBadgeVariant] ?? 'muted'}
                            >
                              {providerLabels[dep.provider as keyof typeof providerLabels] ?? dep.provider}
                            </Badge>
                          </td>
                          <td className="px-3 py-2 text-sm">
                            <HealthBadge info={healthByName.get(`${row.name}/${dep.name}`)} />
                          </td>
                          <td className="px-3 py-2 text-sm">
                            <span className="text-xs text-text-tertiary font-mono">{dep.base_url}</span>
                          </td>
                          <td className="px-3 py-2 text-sm text-text-secondary">{dep.weight}</td>
                          <td className="px-3 py-2 text-sm text-text-secondary">{dep.priority}</td>
                          {isApi && (
                            <td className="px-3 py-2 text-sm text-right">
                              <div className="flex items-center justify-end gap-1">
                                <Link
                                  to={`/models/${row.id}#deployments`}
                                  state={{ editDeployment: dep.id }}
                                  title="Edit deployment"
                                  aria-label="Edit deployment"
                                  className="p-1 rounded text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors"
                                >
                                  <IconPencil />
                                </Link>
                                <button
                                  type="button"
                                  onClick={() => setDeleteDeployment({ modelId: row.id, deploymentId: dep.id })}
                                  title="Delete deployment"
                                  aria-label="Delete deployment"
                                  className="p-1 rounded text-text-tertiary hover:text-error hover:bg-error/10 transition-colors"
                                >
                                  <IconTrash />
                                </button>
                              </div>
                            </td>
                          )}
                        </tr>
                      ))}
                    </tbody>
                  </table>
                ) : null}
                {isApi && (
                  <div className="mt-2">
                    <Link
                      to={`/models/${row.id}#deployments`}
                      state={{ addDeployment: true }}
                      className="text-xs text-accent hover:text-accent/80 transition-colors"
                    >
                      + Add Deployment
                    </Link>
                  </div>
                )}
              </div>
            )
          }}
        />
        </>
      )}

      {showPriceReview && (
        <PriceReviewDialog
          open
          onClose={() => setShowPriceReview(false)}
          suggestions={suggestions}
          snapshotDate={suggestionData?.snapshot_date ?? ''}
          info={catalogInfo}
        />
      )}

      <ConfirmDialog
        open={deleteModelId !== null}
        onClose={() => setDeleteModelId(null)}
        onConfirm={handleDelete}
        title="Delete Model"
        description="Are you sure you want to delete this model? This action cannot be undone."
        confirmLabel="Delete"
        loading={deleteModel.isPending}
      />

      <ConfirmDialog
        open={deleteDeployment !== null}
        onClose={() => setDeleteDeployment(null)}
        onConfirm={handleDeleteDeployment}
        title="Delete Deployment"
        description="Are you sure you want to delete this deployment?"
        confirmLabel="Delete"
        loading={deleteDeploymentMutation.isPending}
      />
    </>
  )
}

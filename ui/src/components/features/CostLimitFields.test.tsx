import { useState } from 'react'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { CostLimitFields } from './CostLimitFields'

let features: string[] = ['cost_reports']
let unpriced: string[] = []
let catalogPriced: string[] = []

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
}

beforeEach(() => {
  features = ['cost_reports']
  unpriced = []
  catalogPriced = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      if (url.includes('/license')) return json({ edition: 'x', valid: true, features })
      if (url.includes('/budgets/status')) {
        return json({ currency: 'EUR', cost_enforced: true, unpriced_models: unpriced, catalog_priced_models: catalogPriced, budgets: [], warnings: [] })
      }
      return json({ id: 'u1', email: 'a@b.c', display_name: 'A', role: 'org_admin', is_system_admin: false, currency: 'EUR' })
    }),
  )
})

function Harness({ storedDaily, storedMonthly }: { storedDaily?: string; storedMonthly?: string }) {
  const [daily, setDaily] = useState('')
  const [monthly, setMonthly] = useState('')
  return (
    <CostLimitFields
      dailyValue={daily}
      monthlyValue={monthly}
      onDailyChange={setDaily}
      onMonthlyChange={setMonthly}
      storedDaily={storedDaily}
      storedMonthly={storedMonthly}
    />
  )
}

function renderFields(props: { storedDaily?: string; storedMonthly?: string } = {}) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <Harness {...props} />
    </QueryClientProvider>,
  )
}

describe('CostLimitFields', () => {
  it('renders editable inputs with the currency from the current user', async () => {
    renderFields()
    const daily = await screen.findByLabelText('Daily Cost Limit (EUR)')
    expect(daily).toBeEnabled()
    expect(screen.getByLabelText('Monthly Cost Limit (EUR)')).toBeEnabled()
    expect(screen.queryByText(/require.* license|without a .* license/)).not.toBeInTheDocument()
  })

  it('shows an inline error for invalid input', async () => {
    renderFields()
    const daily = await screen.findByLabelText(/Daily Cost Limit/)
    await waitFor(() => expect(daily).toBeEnabled())
    await userEvent.type(daily, 'abc')
    expect(daily).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByRole('alert')).toBeInTheDocument()
  })

  it('accepts comma decimals without error', async () => {
    renderFields()
    const daily = await screen.findByLabelText(/Daily Cost Limit/)
    await waitFor(() => expect(daily).toBeEnabled())
    await userEvent.type(daily, '12,5')
    expect(daily).not.toHaveAttribute('aria-invalid')
  })

  it('is disabled with a lock note when cost_reports is missing', async () => {
    features = ['audit_logs']
    renderFields()
    await waitFor(() => expect(screen.getByLabelText(/Daily Cost Limit/)).toBeDisabled())
    expect(screen.getByLabelText(/Monthly Cost Limit/)).toBeDisabled()
    expect(await screen.findByText('Cost limits require a Pro or Enterprise license')).toBeInTheDocument()
  })

  it('shows "configured, not enforced" for stored limits without a license', async () => {
    features = []
    renderFields({ storedDaily: '25.00', storedMonthly: '0.00' })
    expect(await screen.findByText('Configured, not enforced without a Pro or Enterprise license')).toBeInTheDocument()
  })

  it('stays locked while the license is loading', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.includes('/license')) return new Promise<Response>(() => {})
        return json({ id: 'u1', email: 'a@b.c', display_name: 'A', role: 'org_admin', is_system_admin: false, currency: 'EUR' })
      }),
    )
    renderFields({ storedDaily: '25.00' })
    expect(screen.getByLabelText(/Daily Cost Limit/)).toBeDisabled()
    expect(screen.getByLabelText(/Monthly Cost Limit/)).toBeDisabled()
    expect(screen.getByText('Loading license...')).toBeInTheDocument()
    expect(screen.queryByText(/not enforced/)).not.toBeInTheDocument()
  })

  it('does not request budget status with polling for the currency', async () => {
    renderFields()
    await screen.findByLabelText('Daily Cost Limit (EUR)')
    const urls = vi.mocked(fetch).mock.calls.map((c) => String(c[0]))
    expect(urls.filter((u) => u.includes('/budgets/status')).length).toBeLessThanOrEqual(1)
  })

  it('lists unpriced models', async () => {
    unpriced = ['llama3', 'mistral']
    renderFields()
    expect(
      await screen.findByText('Requests to these models count as 0 toward cost limits: llama3, mistral'),
    ).toBeInTheDocument()
  })

  it('names five unpriced models and counts the rest', async () => {
    unpriced = ['m1', 'm2', 'm3', 'm4', 'm5', 'm6', 'm7']
    renderFields()
    expect(
      await screen.findByText('Requests to these models count as 0 toward cost limits: m1, m2, m3, m4, m5 and 2 more'),
    ).toBeInTheDocument()
  })

  it('shows no unpriced note when every model is priced', async () => {
    renderFields()
    await screen.findByLabelText(/Daily Cost Limit/)
    expect(screen.queryByText(/count as 0/)).not.toBeInTheDocument()
  })

  it('shows a neutral note for catalog-priced models', async () => {
    catalogPriced = ['claude-*']
    renderFields()
    expect(await screen.findByText(/wildcard entries without a set price are priced per request from the official list prices: claude-\*\. a model the list does not cover is rejected/i)).toBeInTheDocument()
    expect(screen.queryByText(/count as 0/)).not.toBeInTheDocument()
  })
})

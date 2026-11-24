import { render, screen, within } from '@testing-library/react'
import { describe, it, expect } from 'vitest'
import { BudgetSection, BudgetWarningBanners } from './DashboardPage'
import type { BudgetEntry, BudgetStatus } from '../hooks/useBudgetStatus'

const orgTokens: BudgetEntry = {
  scope: 'org',
  scope_id: 'o1',
  name: 'Acme',
  metric: 'tokens',
  window: 'daily',
  limit: '1000',
  used: '250',
  percent: 25,
  resets_at: '2026-11-25T00:00:00Z',
}
const orgCost: BudgetEntry = {
  ...orgTokens,
  metric: 'cost',
  window: 'monthly',
  limit: '100.00',
  used: '95.50',
  percent: 95.5,
  resets_at: '2026-12-01T00:00:00Z',
}
const teamCost: BudgetEntry = { ...orgCost, scope: 'team', scope_id: 't1', name: 'Backend', window: 'daily', percent: 85 }

function status(overrides: Partial<BudgetStatus> = {}): BudgetStatus {
  return {
    currency: 'USD',
    cost_enforced: true,
    unpriced_models: [],
    budgets: [orgTokens, orgCost, teamCost],
    warnings: [orgCost, teamCost],
    ...overrides,
  }
}

describe('BudgetSection', () => {
  it('renders nothing without budgets', () => {
    const { container } = render(<BudgetSection status={status({ budgets: [], warnings: [] })} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('groups bars by scope and formats tokens and cost', () => {
    render(<BudgetSection status={status()} />)
    expect(screen.getByText('Acme')).toBeInTheDocument()
    expect(screen.getByText('Backend')).toBeInTheDocument()
    expect(screen.getByText('250 / 1,000')).toBeInTheDocument()
    expect(screen.getAllByText(/\$95\.50 \/ \$100\.00/).length).toBeGreaterThan(0)
  })

  it('shows the reset time in UTC', () => {
    render(<BudgetSection status={status({ budgets: [orgTokens], warnings: [] })} />)
    expect(screen.getByText(/Resets .*\(UTC\)/)).toBeInTheDocument()
  })

  it('exposes progress values', () => {
    render(<BudgetSection status={status({ budgets: [orgTokens], warnings: [] })} />)
    const bar = screen.getByRole('progressbar')
    expect(bar).toHaveAttribute('aria-valuenow', '25')
  })

  it('marks cost budgets as not enforced without a license', () => {
    render(<BudgetSection status={status({ cost_enforced: false, budgets: [orgTokens, orgCost] })} />)
    expect(screen.getAllByText('not enforced')).toHaveLength(1)
  })

  it('caps the bar at 100 percent', () => {
    render(<BudgetSection status={status({ budgets: [{ ...orgTokens, percent: 140 }] })} />)
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '100')
  })
})

describe('BudgetWarningBanners', () => {
  it('renders nothing without warnings', () => {
    const { container } = render(<BudgetWarningBanners warnings={[]} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('names scope, metric and window for each warning', () => {
    const { container } = render(<BudgetWarningBanners warnings={[orgCost, teamCost]} />)
    const text = container.textContent ?? ''
    expect(text).toContain('Organization Acme: Monthly cost budget at 96% used')
    expect(text).toContain('Team Backend: Daily cost budget at 85% used')
    expect(within(container).getAllByRole('alert').length).toBeGreaterThan(0)
  })

  it('labels cost warnings as not enforced and renders them as info', () => {
    const { container } = render(<BudgetWarningBanners warnings={[orgCost]} costEnforced={false} />)
    expect(container.textContent).toContain('(not enforced)')
    expect(within(container).queryByRole('alert')).not.toBeInTheDocument()
  })

  it('keeps token warnings as warnings when cost is not enforced', () => {
    const { container } = render(
      <BudgetWarningBanners warnings={[{ ...orgTokens, percent: 80 }]} costEnforced={false} />,
    )
    expect(container.textContent).not.toContain('not enforced')
  })
})

describe('BudgetSection token formatting', () => {
  it('keeps token values above MAX_SAFE_INTEGER exact', () => {
    render(
      <BudgetSection
        status={status({ budgets: [{ ...orgTokens, limit: '9007199254740993', used: '1' }], warnings: [] })}
      />,
    )
    expect(screen.getByText('1 / 9,007,199,254,740,993')).toBeInTheDocument()
  })
})

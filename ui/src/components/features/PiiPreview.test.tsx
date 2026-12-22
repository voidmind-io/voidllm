import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect } from 'vitest'
import { PiiPreview } from './PiiPreview'

const reps = [
  { pseudonym: 'PII_NM_ab12', type: 'NAME', original: 'Peter Müller' },
  { pseudonym: 'PII_LC_cd34', type: 'LOCATION', original: '東京' },
]
const text = 'PII_NM_ab12 flew to PII_LC_cd34 😀'

describe('PiiPreview', () => {
  it('highlights originals with a text label and tooltip', () => {
    render(<PiiPreview text={text} replacements={reps} />)
    const marks = screen.getAllByTestId('pii-highlight')
    expect(marks).toHaveLength(2)
    expect(marks[0]).toHaveTextContent('Peter Müller')
    expect(marks[0]).toHaveTextContent('NAME')
    expect(marks[1]).toHaveTextContent('PLACE')
    expect(marks[0]).toHaveAttribute('tabindex', '0')
    const tip = document.getElementById(marks[0].getAttribute('aria-describedby') ?? '')
    expect(tip).toHaveAttribute('role', 'tooltip')
    expect(tip).toHaveTextContent('Peter Müller → PII_NM_ab12')
    expect(tip).toHaveTextContent('a person name')
  })

  it('switches to the provider view with chips', async () => {
    render(<PiiPreview text={text} replacements={reps} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Provider sees' }))
    const chips = screen.getAllByTestId('pii-chip')
    expect(chips.map((c) => c.textContent)).toEqual(['PII_NM_ab12', 'PII_LC_cd34'])
    expect(screen.queryByTestId('pii-highlight')).toBeNull()
  })

  it('shows the truncated note', () => {
    render(<PiiPreview text={text} replacements={reps} truncated />)
    expect(screen.getByText('Too many replacements to show all')).toBeInTheDocument()
  })

  it('notes when nothing was detected', () => {
    render(<PiiPreview text="plain" replacements={[]} />)
    expect(screen.getByText('No sensitive values detected.')).toBeInTheDocument()
  })

  it('exposes tabs with keyboard support and a tabpanel', async () => {
    render(<PiiPreview text={text} replacements={reps} />)
    const you = screen.getByRole('tab', { name: 'You' })
    expect(you).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByRole('tabpanel')).toBeInTheDocument()
    you.focus()
    await userEvent.keyboard('{ArrowRight}')
    const provider = screen.getByRole('tab', { name: 'Provider sees' })
    expect(provider).toHaveAttribute('aria-selected', 'true')
    expect(provider).toHaveFocus()
  })

  it('renders a coverage warning', () => {
    render(<PiiPreview text={text} replacements={reps} warning="PII partial: 1 of the possible targets" />)
    expect(screen.getByText('PII partial: 1 of the possible targets')).toBeInTheDocument()
  })

  it('renders the tooltip through a body portal with fixed positioning and reveals it on focus', async () => {
    render(
      <div data-testid="host">
        <PiiPreview text={text} replacements={reps} />
      </div>,
    )
    const mark = screen.getAllByTestId('pii-highlight')[0]
    const tip = document.getElementById(mark.getAttribute('aria-describedby') ?? '') as HTMLElement
    expect(tip.parentElement).toBe(document.body)
    expect(screen.getByTestId('host')).not.toContainElement(tip)
    expect(tip.style.position).toBe('fixed')
    expect(tip.className).toContain('invisible')
    mark.focus()
    await waitFor(() => expect(tip.className).not.toContain('invisible'))
    mark.blur()
    await waitFor(() => expect(tip.className).toContain('invisible'))
  })

  it('lets long pseudonyms and originals wrap', () => {
    const long = 'PII_EM_' + 'a'.repeat(120)
    render(
      <PiiPreview
        text={`mail ${long}`}
        replacements={[{ pseudonym: long, type: 'EMAIL', original: 'x'.repeat(100) + '@example.com' }]}
      />,
    )
    expect(screen.getByTestId('pii-preview').className).toContain('overflow-wrap:anywhere')
    expect(screen.getByTestId('pii-preview').className).toContain('min-w-0')
    expect(screen.getByTestId('pii-highlight').className).toContain('overflow-wrap:anywhere')
  })
})

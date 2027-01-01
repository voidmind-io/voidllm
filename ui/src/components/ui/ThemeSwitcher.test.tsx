import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ThemeSwitcher } from './ThemeSwitcher'
import { THEME_STORAGE_KEY, ThemeProvider } from '../../lib/theme'

function renderSwitcher(opts: { compact?: boolean; initial?: 'dark' | 'light' | 'system' } = {}) {
  return render(
    <ThemeProvider initialPreference={opts.initial ?? 'dark'}>
      <ThemeSwitcher compact={opts.compact} />
    </ThemeProvider>,
  )
}

beforeEach(() => {
  localStorage.clear()
  document.documentElement.removeAttribute('data-theme')
  document.documentElement.style.colorScheme = ''
  vi.stubGlobal('matchMedia', () => ({
    matches: false,
    media: '(prefers-color-scheme: dark)',
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  }))
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('ThemeSwitcher', () => {
  it('renders an accessible three-option radiogroup with the current value checked', () => {
    renderSwitcher()
    const group = screen.getByRole('radiogroup', { name: 'Theme' })
    expect(group).toBeInTheDocument()
    const radios = screen.getAllByRole('radio')
    expect(radios.map((r) => r.getAttribute('value'))).toEqual(['dark', 'light', 'system'])
    expect(screen.getByRole('radio', { name: 'Dark' })).toBeChecked()
    expect(screen.getByRole('radio', { name: 'Light' })).not.toBeChecked()
    expect(screen.getByRole('radio', { name: 'System' })).not.toBeChecked()
  })

  it('has only the active radio in the tab order', () => {
    renderSwitcher({ initial: 'light' })
    expect(screen.getByRole('radio', { name: 'Light' })).toHaveAttribute('tabindex', '0')
    expect(screen.getByRole('radio', { name: 'Dark' })).toHaveAttribute('tabindex', '-1')
    expect(screen.getByRole('radio', { name: 'System' })).toHaveAttribute('tabindex', '-1')
  })

  it('clicking an option updates the provider and persists without calling the API', async () => {
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
    renderSwitcher()

    await userEvent.click(screen.getByRole('radio', { name: 'Light' }))
    expect(screen.getByRole('radio', { name: 'Light' })).toBeChecked()
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')
    expect(document.documentElement.dataset.theme).toBe('light')
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('arrow keys move selection and focus through the group', async () => {
    renderSwitcher()
    const dark = screen.getByRole('radio', { name: 'Dark' })
    dark.focus()

    await userEvent.keyboard('{ArrowRight}')
    expect(screen.getByRole('radio', { name: 'Light' })).toBeChecked()
    expect(screen.getByRole('radio', { name: 'Light' })).toHaveFocus()

    await userEvent.keyboard('{ArrowDown}')
    expect(screen.getByRole('radio', { name: 'System' })).toBeChecked()

    await userEvent.keyboard('{ArrowRight}')
    expect(screen.getByRole('radio', { name: 'Dark' })).toBeChecked()

    await userEvent.keyboard('{ArrowLeft}')
    expect(screen.getByRole('radio', { name: 'System' })).toBeChecked()
  })

  it('Home and End jump to the first and last option', async () => {
    renderSwitcher()
    screen.getByRole('radio', { name: 'Dark' }).focus()

    await userEvent.keyboard('{End}')
    expect(screen.getByRole('radio', { name: 'System' })).toBeChecked()
    await userEvent.keyboard('{Home}')
    expect(screen.getByRole('radio', { name: 'Dark' })).toBeChecked()
  })

  it('does not move on unrelated keys', async () => {
    renderSwitcher()
    const dark = screen.getByRole('radio', { name: 'Dark' })
    dark.focus()
    await userEvent.keyboard('a')
    expect(dark).toBeChecked()
  })

  it('compact hides the legend visually but keeps the group named', () => {
    renderSwitcher({ compact: true })
    const group = screen.getByRole('radiogroup', { name: 'Theme' })
    expect(group).toBeInTheDocument()
    const legend = group.closest('fieldset')?.querySelector('legend')
    expect(legend).toHaveClass('sr-only')
  })

  it('full shows a visible legend', () => {
    renderSwitcher({ compact: false })
    const legend = screen.getByRole('radiogroup', { name: 'Theme' })
      .closest('fieldset')
      ?.querySelector('legend')
    expect(legend).toBeVisible()
    expect(legend).not.toHaveClass('sr-only')
  })

  it('icons are decorative', () => {
    const { container } = renderSwitcher()
    const svgs = container.querySelectorAll('svg')
    expect(svgs.length).toBe(3)
    svgs.forEach((svg) => expect(svg).toHaveAttribute('aria-hidden', 'true'))
  })

})

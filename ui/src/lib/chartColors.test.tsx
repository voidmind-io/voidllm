import { act, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { getChartColors, readChartColors, useChartColors } from './chartColors'

afterEach(() => {
  document.documentElement.removeAttribute('data-theme')
  document.documentElement.removeAttribute('style')
})

describe('readChartColors', () => {
  it('reads token values from the root and falls back when a token is missing', () => {
    const root = document.documentElement
    root.style.setProperty('--color-accent', '#8b5cf6')
    root.style.setProperty('--color-bg-tertiary', '#1a1a24')
    root.style.setProperty('--color-text-primary', '#e2e8f0')
    root.style.setProperty('--color-text-secondary', '#a1afc4')
    root.style.setProperty('--color-text-tertiary', '#8494a8')
    root.style.setProperty('--color-success', '#22c55e')
    root.style.setProperty('--color-error', '#ef4444')
    root.style.setProperty('--color-warning', '#f59e0b')
    root.style.setProperty('--color-border', 'rgba(255,255,255,.1)')
    // Intentionally omit info and completion to exercise fallbacks.

    const colors = readChartColors()
    expect(colors.accent).toBe('#8b5cf6')
    expect(colors.track).toBe('#1a1a24')
    expect(colors.grid).toBe('rgba(255,255,255,.1)')
    expect(colors.tooltipBg).toBe('#1a1a24')
    expect(colors.info).toBeTruthy()
  })
})

describe('getChartColors', () => {
  it('returns the tokens computed by the current theme', () => {
    document.documentElement.style.color = '#e2e8f0'
    expect(getChartColors().accent).toBeTruthy()
  })
})

function Probe() {
  const colors = useChartColors()
  return <span data-testid="accent">{colors.accent}</span>
}

describe('useChartColors', () => {
  it('re-reads on data-theme changes and stops observing on unmount', async () => {
    const root = document.documentElement
    root.setAttribute('data-theme', 'dark')
    root.style.setProperty('--color-accent', '#8b5cf6')
    const disconnect = vi.spyOn(MutationObserver.prototype, 'disconnect')

    const { unmount } = render(<Probe />)
    expect(screen.getByTestId('accent')).toHaveTextContent('#8b5cf6')

    act(() => {
      root.style.setProperty('--color-accent', '#7c3aed')
      root.setAttribute('data-theme', 'light')
    })
    expect(await screen.findByText('#7c3aed')).toBeInTheDocument()

    unmount()
    expect(disconnect).toHaveBeenCalled()
    disconnect.mockRestore()
  })
})

import { useEffect, useRef, useState } from 'react'

/** Concrete colors for chart primitives, read from the active theme tokens. */
export interface ChartColors {
  accent: string
  tertiary: string
  primary: string
  secondary: string
  muted: string
  success: string
  error: string
  warning: string
  info: string
  track: string
  grid: string
  tooltipBg: string
}

const FALLBACK: ChartColors = {
  accent: '#8b5cf6',
  tertiary: '#8494a8',
  primary: '#e2e8f0',
  secondary: '#a1afc4',
  muted: '#6b7280',
  success: '#22c55e',
  error: '#ef4444',
  warning: '#f59e0b',
  info: '#3b82f6',
  track: '#1a1a24',
  grid: 'rgba(255,255,255,0.05)',
  tooltipBg: '#1a1a24',
}

/** Reads the theme tokens from the document root, with safe fallbacks when unset. */
export function readChartColors(): ChartColors {
  if (typeof document === 'undefined') return FALLBACK
  const style = getComputedStyle(document.documentElement)
  const read = (name: string, fallback: string) => style.getPropertyValue(name).trim() || fallback
  return {
    accent: read('--color-accent', FALLBACK.accent),
    tertiary: read('--color-text-tertiary', FALLBACK.tertiary),
    primary: read('--color-text-primary', FALLBACK.primary),
    secondary: read('--color-text-secondary', FALLBACK.secondary),
    muted: read('--color-text-tertiary', FALLBACK.muted),
    success: read('--color-success', FALLBACK.success),
    error: read('--color-error', FALLBACK.error),
    warning: read('--color-warning', FALLBACK.warning),
    info: read('--color-info', FALLBACK.info),
    track: read('--color-bg-tertiary', FALLBACK.track),
    grid: read('--color-border', FALLBACK.grid),
    tooltipBg: read('--color-bg-tertiary', FALLBACK.tooltipBg),
  }
}

/** Reads the chart colors for one render, such as a page building a series. */
export function getChartColors(): ChartColors {
  return readChartColors()
}

/** Chart colors that re-read whenever the applied theme changes. */
export function useChartColors(): ChartColors {
  const [colors, setColors] = useState<ChartColors>(() => readChartColors())
  const latest = useRef(colors)

  useEffect(() => {
    const root = document.documentElement
    const refresh = () => {
      const next = readChartColors()
      const prev = latest.current
      const changed = (Object.keys(next) as (keyof ChartColors)[]).some((key) => next[key] !== prev[key])
      if (changed) {
        latest.current = next
        setColors(next)
      }
    }
    refresh()
    if (typeof MutationObserver === 'undefined') return
    const observer = new MutationObserver(refresh)
    observer.observe(root, {
      attributes: true,
      attributeFilter: ['data-theme', 'style', 'class'],
    })
    return () => observer.disconnect()
  }, [])

  return colors
}

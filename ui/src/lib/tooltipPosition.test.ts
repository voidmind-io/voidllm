import { describe, it, expect } from 'vitest'
import { computeTooltipPlacement } from './tooltipPosition'

const bounds = { left: 0, top: 0, right: 800, bottom: 600 }
const tip = { width: 240, height: 60 }

describe('computeTooltipPlacement', () => {
  it('prefers below, aligned to the anchor left edge', () => {
    const p = computeTooltipPlacement({ left: 100, top: 100, right: 160, bottom: 120 }, tip, bounds)
    expect(p).toMatchObject({ left: 100, top: 124, vertical: 'below', horizontal: 'left' })
  })

  it('flips to right-aligned and stays inside the container near the right edge', () => {
    const p = computeTooltipPlacement({ left: 760, top: 100, right: 790, bottom: 120 }, tip, bounds)
    expect(p.horizontal).toBe('right')
    expect(p.left + tip.width).toBeLessThanOrEqual(bounds.right - 8)
    expect(p.left).toBeGreaterThanOrEqual(8)
  })

  it('clamps to the left margin when the anchor sits at the left edge and right-aligned would overflow', () => {
    const p = computeTooltipPlacement({ left: -50, top: 100, right: 10, bottom: 120 }, tip, bounds)
    expect(p.left).toBeGreaterThanOrEqual(8)
  })

  it('flips above when there is no room below', () => {
    const p = computeTooltipPlacement({ left: 100, top: 560, right: 160, bottom: 580 }, tip, bounds)
    expect(p.vertical).toBe('above')
    expect(p.top + tip.height).toBeLessThanOrEqual(560)
  })

  it('handles a container narrower than the tooltip', () => {
    const p = computeTooltipPlacement({ left: 20, top: 100, right: 50, bottom: 120 }, tip, { left: 0, top: 0, right: 200, bottom: 600 })
    expect(p.left).toBe(8)
  })
})

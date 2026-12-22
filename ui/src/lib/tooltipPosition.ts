export interface Box {
  left: number
  top: number
  right: number
  bottom: number
}

export interface TooltipPlacement {
  left: number
  top: number
  vertical: 'below' | 'above'
  horizontal: 'left' | 'right'
}

/**
 * Computes a fixed-position tooltip location. Prefers below the anchor and
 * aligned to its left edge; flips to right-aligned when it would overflow the
 * bounds on the right, and above when there is no room below. The result is
 * always clamped inside the bounds (minus the margin).
 */
export function computeTooltipPlacement(
  anchor: Box,
  tip: { width: number; height: number },
  bounds: Box,
  margin = 8,
  gap = 4,
): TooltipPlacement {
  const minLeft = bounds.left + margin
  const maxLeft = Math.max(minLeft, bounds.right - margin - tip.width)

  let horizontal: 'left' | 'right' = 'left'
  let left = anchor.left
  if (left + tip.width > bounds.right - margin) {
    horizontal = 'right'
    left = anchor.right - tip.width
  }
  left = Math.min(Math.max(left, minLeft), maxLeft)

  const spaceBelow = bounds.bottom - margin - anchor.bottom - gap
  const spaceAbove = anchor.top - gap - (bounds.top + margin)
  const vertical = spaceBelow >= tip.height || spaceBelow >= spaceAbove ? 'below' : 'above'
  const top = vertical === 'below' ? anchor.bottom + gap : anchor.top - gap - tip.height

  return { left, top, vertical, horizontal }
}

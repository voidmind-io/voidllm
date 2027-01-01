import { useCallback, useId, useLayoutEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { computeTooltipPlacement } from '../../lib/tooltipPosition'
import { cn } from '../../lib/utils'

/** Distance in px that the text keeps from the edges of the screen. */
const SCREEN_MARGIN = 8

export interface ReasonTooltipProps {
  reason: string
  /**
   * Renders the locked control. It must stay focusable, so mark it with
   * aria-disabled instead of disabled, and pass describedBy to aria-describedby.
   */
  children: (describedBy: string) => ReactNode
}

/** Says why a control is locked: on hover, on keyboard focus, on tap and to screen readers. */
export function ReasonTooltip({ reason, children }: ReasonTooltipProps) {
  const tipId = useId()
  const anchorRef = useRef<HTMLSpanElement>(null)
  const tipRef = useRef<HTMLSpanElement>(null)
  // Tracked apart: one of them ending must not hide the text while the other lasts.
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const open = hovered || focused
  const [pos, setPos] = useState<{ left: number; top: number } | null>(null)

  const reposition = useCallback(() => {
    const anchor = anchorRef.current
    const tip = tipRef.current
    if (!anchor || !tip) return
    const { left, top } = computeTooltipPlacement(
      anchor.getBoundingClientRect(),
      { width: tip.offsetWidth, height: tip.offsetHeight },
      { left: 0, top: 0, right: window.innerWidth, bottom: window.innerHeight },
      SCREEN_MARGIN,
      // No gap, so that the pointer can move onto the text without closing it.
      0,
    )
    setPos({ left, top })
  }, [])

  useLayoutEffect(() => {
    if (!open) return
    reposition()
    const close = () => {
      setHovered(false)
      setFocused(false)
    }
    // On window, which the event reaches after the overlay layers on document:
    // an Escape that closed one of them arrives here as handled.
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented) close()
    }
    // A tap elsewhere does not move the focus or the pointer on every device.
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node
      if (!anchorRef.current?.contains(target) && !tipRef.current?.contains(target)) close()
    }
    window.addEventListener('keydown', onKeyDown)
    document.addEventListener('pointerdown', onPointerDown)
    window.addEventListener('resize', reposition)
    window.addEventListener('scroll', reposition, true)
    return () => {
      window.removeEventListener('keydown', onKeyDown)
      document.removeEventListener('pointerdown', onPointerDown)
      window.removeEventListener('resize', reposition)
      window.removeEventListener('scroll', reposition, true)
    }
  }, [open, reposition])

  return (
    <span
      ref={anchorRef}
      className="inline-flex"
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      onFocus={() => setFocused(true)}
      onBlur={() => setFocused(false)}
      // Brings the text back after Escape. Some touch browsers do not focus a tapped button.
      onClick={() => {
        if (anchorRef.current?.contains(document.activeElement)) setFocused(true)
        else setHovered(true)
      }}
    >
      {children(tipId)}
      {createPortal(
        <span
          ref={tipRef}
          id={tipId}
          role="tooltip"
          style={{
            position: 'fixed',
            left: pos?.left ?? 0,
            top: pos?.top ?? 0,
            maxWidth: `min(20rem, calc(100vw - ${2 * SCREEN_MARGIN}px))`,
          }}
          className={cn(
            'z-50 block w-max rounded-md border border-border bg-bg-tertiary px-3 py-2 text-left text-xs text-text-primary shadow-lg',
            open && pos ? 'visible' : 'invisible',
          )}
        >
          {reason}
        </span>,
        document.body,
      )}
    </span>
  )
}

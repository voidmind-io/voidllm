import { useEffect, useEffectEvent } from 'react'
import type { RefObject } from 'react'
import { lockScroll, pushLayer } from '../lib/overlay'

export interface OverlayOptions {
  onEscape: () => void
  /** Element that keeps the Tab key while the overlay is on top. */
  containerRef?: RefObject<HTMLElement | null>
  /** Stops the page behind from scrolling. */
  locksScroll?: boolean
}

/** Registers an overlay for as long as `open` is true. */
export function useOverlay(open: boolean, { onEscape, containerRef, locksScroll = false }: OverlayOptions) {
  const escape = useEffectEvent(onEscape)
  // Registered once per opening, so that a re-render does not move it to the top.
  useEffect(() => {
    if (!open) return
    const unlock = locksScroll ? lockScroll() : undefined
    const release = pushLayer({
      onEscape: () => escape(),
      container: containerRef && (() => containerRef.current),
    })
    return () => {
      release()
      unlock?.()
    }
  }, [open, containerRef, locksScroll])
}

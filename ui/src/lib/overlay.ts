/**
 * What lies on top of the page: dialogs, the navigation drawer, open menus.
 * Escape belongs to the topmost layer only, Tab to the topmost one that holds
 * focus, and the page stays locked for as long as any layer asks for it.
 */

export interface OverlayLayer {
  /** Called for Escape while this layer is on top. */
  onEscape: () => void
  /** Keeps Tab inside the returned element, also while a menu is open above. */
  container?: () => HTMLElement | null
}

const layers: OverlayLayer[] = []
let locks = 0
let overflowBeforeLock = ''

/** Locks page scrolling until the returned release has been called. */
export function lockScroll(): () => void {
  if (locks++ === 0) {
    overflowBeforeLock = document.body.style.overflow
    document.body.style.overflow = 'hidden'
  }
  return () => {
    if (--locks === 0) document.body.style.overflow = overflowBeforeLock
  }
}

/** What Tab can reach inside the element: nothing hidden from it or disabled. */
export function focusable(container: HTMLElement): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>('button, [href], input, select, textarea, [tabindex]')].filter(
    (element) => element.tabIndex >= 0 && !element.matches(':disabled'),
  )
}

/** The element that focus belongs to: that of the topmost layer holding it. */
function focusHolder(): HTMLElement | null {
  return layers.findLast((layer) => layer.container)?.container?.() ?? null
}

/** Moves focus into the topmost layer that holds it, if there is one. */
export function focusTopLayer(): void {
  const container = focusHolder()
  if (container) focusable(container)[0]?.focus()
}

function keepTabInside(e: KeyboardEvent, container: HTMLElement) {
  const items = focusable(container)
  if (!items.length) return
  const first = items[0]
  const last = items[items.length - 1]
  const outside = !container.contains(document.activeElement)
  if (e.shiftKey && (outside || document.activeElement === first)) {
    e.preventDefault()
    last.focus()
  } else if (!e.shiftKey && (outside || document.activeElement === last)) {
    e.preventDefault()
    first.focus()
  }
}

function onKeyDown(e: KeyboardEvent) {
  const top = layers[layers.length - 1]
  // A control that handled the key itself has moved focus on purpose.
  if (!top || e.defaultPrevented) return
  if (e.key === 'Escape') {
    e.preventDefault()
    top.onEscape()
  } else if (e.key === 'Tab') {
    const container = focusHolder()
    if (container) keepTabInside(e, container)
  }
}

/** Puts a layer on top until the returned release has been called. */
export function pushLayer(layer: OverlayLayer): () => void {
  if (layers.length === 0) document.addEventListener('keydown', onKeyDown)
  layers.push(layer)
  return () => {
    layers.splice(layers.indexOf(layer), 1)
    if (layers.length === 0) document.removeEventListener('keydown', onKeyDown)
  }
}

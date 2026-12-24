const listeners = new Set<() => void>()

/** Registers for navigations that were held back to ask the user something. */
export function onNavigationBlocked(listener: () => void): () => void {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

/** Tells the layout that the navigation just requested does not happen yet. */
export function announceNavigationBlocked(): void {
  listeners.forEach((listener) => listener())
}

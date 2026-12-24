/**
 * Writes text to the clipboard, or rejects if that is not possible.
 * navigator.clipboard only exists in secure contexts, so over plain HTTP this
 * falls back to the copy command. Call it directly from a user action.
 */
export async function copyText(text: string): Promise<void> {
  if (!text) throw new Error('Nothing to copy')
  if (navigator.clipboard) {
    try {
      await navigator.clipboard.writeText(text)
      return
    } catch {
      // Denied: the copy command below may still work.
    }
  }
  if (!copyWithCommand(text)) throw new Error('Copying is not possible in this browser')
}

function copyWithCommand(text: string): boolean {
  let written = false
  const onCopy = (e: ClipboardEvent) => {
    if (!e.clipboardData) return
    e.clipboardData.setData('text/plain', text)
    e.preventDefault()
    written = true
  }
  const focused = document.activeElement
  const selection = window.getSelection()
  const selected = Array.from({ length: selection?.rangeCount ?? 0 }, (_, i) => selection!.getRangeAt(i).cloneRange())
  // Some browsers only run the command while something is selected. The holder
  // is off-screen and hidden from screen readers, but can still be selected.
  const holder = document.createElement('span')
  holder.textContent = text
  holder.setAttribute('aria-hidden', 'true')
  Object.assign(holder.style, { position: 'fixed', top: '0', left: '-9999px', whiteSpace: 'pre', userSelect: 'text' })
  try {
    document.body.appendChild(holder)
    document.addEventListener('copy', onCopy)
    selection?.selectAllChildren(holder)
    return document.execCommand('copy') && written
  } catch {
    return false
  } finally {
    document.removeEventListener('copy', onCopy)
    holder.remove()
    // Put the user back where they were, so the text can be copied by hand.
    if (focused instanceof HTMLElement && document.activeElement !== focused) {
      focused.focus({ preventScroll: true })
    }
    selection?.removeAllRanges()
    selected.forEach((range) => selection?.addRange(range))
  }
}

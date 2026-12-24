/**
 * Writes text to the clipboard, or rejects if that is not possible.
 * navigator.clipboard only exists in secure contexts, so over plain HTTP this
 * falls back to the copy command. Call it directly from a user action.
 */
export async function copyText(text: string): Promise<void> {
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
  // Some browsers only run the command while something is selected. Selecting
  // does not move the focus, so an open dialog is not disturbed.
  const holder = document.createElement('span')
  holder.textContent = text
  document.body.appendChild(holder)
  document.addEventListener('copy', onCopy)
  try {
    window.getSelection()?.selectAllChildren(holder)
    return document.execCommand('copy') && written
  } catch {
    return false
  } finally {
    document.removeEventListener('copy', onCopy)
    holder.remove()
  }
}

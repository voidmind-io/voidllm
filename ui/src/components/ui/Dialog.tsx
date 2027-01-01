import React, { useEffect, useId, useRef, useState } from 'react'
import ReactDOM from 'react-dom'
import { useOverlay } from '../../hooks/useOverlay'
import { focusable } from '../../lib/overlay'
import { cn } from '../../lib/utils'
import { Button } from './Button'

export interface DialogProps {
  open: boolean
  onClose: () => void
  title: string
  children: React.ReactNode
  footer?: React.ReactNode
  className?: string
  /**
   * False keeps Escape and a click on the backdrop from closing the dialog and
   * removes the X button, so that only the dialog's own buttons close it. For
   * content that cannot be shown again.
   */
  dismissible?: boolean
  /** Disables the X button, e.g. while a save is in flight. */
  closeDisabled?: boolean
}

export function Dialog({
  open,
  onClose,
  title,
  children,
  footer,
  className,
  dismissible = true,
  closeDisabled = false,
}: DialogProps) {
  const titleId = useId()
  const panelRef = useRef<HTMLDivElement>(null)
  const previousFocusRef = useRef<Element | null>(null)

  useOverlay(open, {
    onEscape: () => {
      if (dismissible) onClose()
    },
    containerRef: panelRef,
    locksScroll: true,
  })

  // What had the focus when the dialog was opened. Read while rendering: a field
  // inside with autoFocus takes the focus before any effect runs.
  const [opening, setOpening] = useState(() => ({ open, focused: open ? document.activeElement : null }))
  if (opening.open !== open) setOpening({ open, focused: open ? document.activeElement : null })

  // Focus management: save previous focus, focus first focusable on open, restore on close.
  // Without waiting for a frame, so that focus does not move under someone who already types.
  useEffect(() => {
    if (!open) {
      if (previousFocusRef.current instanceof HTMLElement) previousFocusRef.current.focus()
      previousFocusRef.current = null
      return
    }
    const panel = panelRef.current
    if (!panel) return
    if (panel.contains(document.activeElement)) {
      // A field inside that already has focus (autoFocus) keeps it.
      previousFocusRef.current ??= opening.focused
    } else {
      previousFocusRef.current = document.activeElement
      // The dialog itself when nothing in it can take focus.
      ;(focusable(panel)[0] ?? panel).focus()
    }
    // For a dialog that is removed while open.
    return () => {
      // Focus that something else holds stays there. That is also so when only the
      // effect runs again on a dialog that stays (StrictMode): the focus is in it.
      if (document.activeElement !== document.body) return
      const opener = previousFocusRef.current
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus()
    }
  }, [open, opening.focused])

  if (!open) return null

  const handleBackdropMouseDown = (e: React.MouseEvent<HTMLDivElement>) => {
    if (dismissible && e.target === e.currentTarget) onClose()
  }

  return ReactDOM.createPortal(
    <div
      /* bg-black/60 is the modal backdrop: allow-listed in both themes */
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm"
      onMouseDown={handleBackdropMouseDown}
    >
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        className="focus:outline-none rounded-2xl shadow-2xl max-w-xl w-full mx-4 p-6 border-t border-accent/15 max-h-[90dvh] flex flex-col"
        style={{ background: 'color-mix(in srgb, var(--color-bg-secondary) 90%, transparent)', backdropFilter: 'blur(20px)', WebkitBackdropFilter: 'blur(20px)' }}
      >
        <div className="flex items-center justify-between mb-4">
          <h2 id={titleId} className="text-lg font-semibold text-text-primary">
            {title}
          </h2>
          {dismissible && (
            <button
              onClick={onClose}
              disabled={closeDisabled}
              className="text-text-tertiary hover:text-text-primary transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              aria-label="Close"
            >
              <svg
                className="h-5 w-5"
                fill="none"
                viewBox="0 0 24 24"
                stroke="currentColor"
                strokeWidth={2}
              >
                <path
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  d="M6 18L18 6M6 6l12 12"
                />
              </svg>
            </button>
          )}
        </div>

        <div
          className={cn('flex-1 overflow-y-auto', className)}
          style={{ scrollbarWidth: 'thin', scrollbarColor: 'var(--color-border) transparent' }}
        >{children}</div>

        {footer != null && <div className="mt-6">{footer}</div>}
      </div>
    </div>,
    document.body,
  )
}

export interface ConfirmDialogProps {
  open: boolean
  onClose: () => void
  title: string
  description: string
  confirmLabel?: string
  loading?: boolean
  onConfirm: () => void
}

export function ConfirmDialog({
  open,
  onClose,
  title,
  description,
  confirmLabel = 'Delete',
  loading = false,
  onConfirm,
}: ConfirmDialogProps) {
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={title}
      footer={
        <div className="flex justify-end gap-3">
          <Button variant="secondary" onClick={onClose} disabled={loading}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={onConfirm} loading={loading}>
            {confirmLabel}
          </Button>
        </div>
      }
    >
      <p className="text-sm text-text-secondary">{description}</p>
    </Dialog>
  )
}

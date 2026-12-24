/** Says why a typed API key is gone. */
export function KeyClearedNote() {
  return (
    <p role="status" className="text-xs text-warning">
      The endpoint changed on the server while you were typing. The entered key was cleared; enter it again.
    </p>
  )
}

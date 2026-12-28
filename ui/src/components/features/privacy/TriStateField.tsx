// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useId } from 'react'
import { Badge } from '../../ui/Badge'
import { cn } from '../../../lib/utils'
import { lockLabel } from './policyForm'

export interface TriStateFieldProps {
  label: string
  help: string
  /** Stored or edited value; undefined means inherited. */
  value: boolean | undefined
  inherited: boolean
  onChange: (value: boolean | undefined) => void
  /** Level that fixes the field, which disables it. */
  lockedBy?: 'global' | 'org'
  /** False for team scope, where a setting can only be turned on. */
  allowOff: boolean
  /** Explains why a stored value cannot be changed by this user. */
  keptReason?: string
  /** The value the server holds, as opposed to an unsaved edit. */
  storedValue: boolean | undefined
  /** The edit to Off cannot be saved because the field got locked. */
  dropped: boolean
  /** Whether this user may remove a value stored on a locked field. */
  canResetLocked: boolean
}

const onOff = (value: boolean) => (value ? 'On' : 'Off')

/** A setting that is inherited, explicitly on or explicitly off. */
export function TriStateField({
  label,
  help,
  value,
  inherited,
  onChange,
  lockedBy,
  allowOff,
  keptReason,
  canResetLocked,
  storedValue,
  dropped,
}: TriStateFieldProps) {
  const name = useId()
  const helpId = useId()
  const disabled = lockedBy !== undefined || keptReason !== undefined
  const options: { text: string; option: boolean | undefined }[] = [
    { text: `Inherited (${onOff(inherited)})`, option: undefined },
    { text: 'On', option: true },
    ...(allowOff ? [{ text: 'Off', option: false }] : []),
  ]
  // A locked field shows what applies, whatever is stored.
  const selected = lockedBy !== undefined ? undefined : value

  return (
    <fieldset aria-describedby={helpId} className="flex flex-wrap items-start justify-between gap-3">
      <legend className="sr-only">{label}</legend>
      <div className="min-w-0 flex-1 basis-64">
        <div className="flex flex-wrap items-center gap-2">
          <span aria-hidden="true" className="text-sm font-medium text-text-primary">
            {label}
          </span>
          {lockedBy !== undefined ? (
            <Badge variant="muted">{lockLabel(lockedBy)}</Badge>
          ) : (
            <Badge variant={value === undefined ? 'muted' : 'default'}>
              {value === undefined ? 'Inherited' : 'Set here'}
            </Badge>
          )}
        </div>
        <p id={helpId} className="mt-1 text-xs text-text-tertiary">
          {help}
          {keptReason !== undefined && lockedBy === undefined ? ` ${keptReason}` : ''}
        </p>
        {dropped && lockedBy !== undefined && (
          <p role="alert" className="mt-1 text-xs text-error">
            Your change to Off cannot be saved: this setting is now {lockLabel(lockedBy).toLowerCase()}.
          </p>
        )}
        {lockedBy !== undefined && storedValue !== undefined && value !== undefined && (
          <p className="mt-1 text-xs text-warning">
            {storedValue
              ? 'A value is stored here (On). The level above turns it on anyway, but the stored value keeps protecting if that level is relaxed later.'
              : 'A value is stored here (Off). It has no effect while the lock is in place and applies again if the lock is lifted.'}{' '}
            {canResetLocked && (
              <button
                type="button"
                onClick={() => onChange(undefined)}
                aria-label={`Reset ${label} to inherited`}
                className="rounded text-accent hover:underline focus:outline-none focus:ring-2 focus:ring-accent disabled:opacity-50"
              >
                Reset to inherited
              </button>
            )}
          </p>
        )}
      </div>
      <div className="inline-flex gap-1 rounded-lg bg-bg-tertiary p-1">
        {options.map(({ text, option }) => (
          <label
            key={text}
            className={cn(
              'rounded-md px-3 py-1.5 text-sm font-medium has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-accent',
              selected === option ? 'bg-bg-secondary text-text-primary shadow-sm' : 'text-text-tertiary',
              disabled ? 'cursor-not-allowed opacity-50' : 'cursor-pointer hover:text-text-secondary',
            )}
          >
            <input
              type="radio"
              className="sr-only"
              name={name}
              checked={selected === option}
              disabled={disabled}
              onChange={() => onChange(option)}
            />
            {text}
          </label>
        ))}
      </div>
    </fieldset>
  )
}

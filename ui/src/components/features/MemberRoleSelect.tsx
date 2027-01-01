import { useId } from 'react'
import { useUser } from '../../hooks/useUsers'
import { Select, type SelectProps } from '../ui/Select'

export interface MemberRoleSelectProps
  extends Pick<SelectProps, 'options' | 'value' | 'onChange' | 'disabled'> {
  userId: string
}

/** The role picker of a member table row, named after the person of the row. */
export function MemberRoleSelect({ userId, ...select }: MemberRoleSelectProps) {
  const nameId = useId()
  // The same query as the user cell of the row, so nothing more is requested.
  const { data: user } = useUser(userId)

  return (
    <>
      <span id={nameId} hidden>
        Role of {user?.display_name || user?.email || 'this member'}
      </span>
      <Select labelledBy={nameId} {...select} />
    </>
  )
}

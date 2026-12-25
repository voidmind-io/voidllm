// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { Banner } from '../../ui/Banner'

export function NoModelNotice() {
  return (
    <Banner
      variant="warning"
      title="Model-based recognition is not set up on this instance"
      description="The name recognition settings currently have no effect."
    />
  )
}

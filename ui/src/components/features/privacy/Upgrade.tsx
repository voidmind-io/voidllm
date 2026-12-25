// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { UpgradePrompt } from '../../ui/UpgradePrompt'

export function Upgrade() {
  return (
    <UpgradePrompt
      title="Privacy"
      description="Per-organization and per-team PII policies and statistics require a Pro or Enterprise license."
    />
  )
}

// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin

import "time"

// PIIReportRange exposes piiReportRange to the tests.
var PIIReportRange = piiReportRange

// SetPIIReportCaps replaces the list and CSV row bounds of one handler.
func (h *Handler) SetPIIReportCaps(items, rows int) {
	h.piiReportItemCap, h.piiReportRowCap = items, rows
}

// SetPIIReportClock replaces the report clock of one handler.
func (h *Handler) SetPIIReportClock(now func() time.Time) { h.piiReportClock = now }

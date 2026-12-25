// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin

import "testing"

// A handler without test overrides bounds the report as documented.
func TestPIIReportCaps_Production(t *testing.T) {
	t.Parallel()
	h := &Handler{}
	if h.piiReportMaxList() != 500 || h.piiReportMaxRows() != 100_000 {
		t.Errorf("caps = %d lists, %d rows", h.piiReportMaxList(), h.piiReportMaxRows())
	}
}

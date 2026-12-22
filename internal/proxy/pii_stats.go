package proxy

import (
	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/pii"
)

// recordPIIForwarded counts a request that went upstream under PII
// anonymization: one request as masked or clean, and every replaced value under
// its type. It records numbers only.
func recordPIIForwarded(counts pii.TypeCounts) {
	if counts.Total() == 0 {
		metrics.PIIRequestsTotal.WithLabelValues("clean").Inc()
		return
	}
	metrics.PIIRequestsTotal.WithLabelValues("masked").Inc()
	for t, n := range counts {
		if n > 0 {
			metrics.PIIDetectionsTotal.WithLabelValues(pii.Type(t).String()).Add(float64(n))
		}
	}
}

// recordPIIBlocked counts a request refused by the PII policy.
func recordPIIBlocked() {
	metrics.PIIRequestsTotal.WithLabelValues("blocked").Inc()
}

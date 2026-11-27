package telemetry

import (
	"testing"
	"time"
)

func BenchmarkFixedHistogramObserve(b *testing.B) {
	h := NewFixedHistogram()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.Observe(125 * time.Microsecond)
	}
}

func BenchmarkRuntimeSamplerRead(b *testing.B) {
	s := NewRuntimeSampler()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = s.Sample()
	}
}

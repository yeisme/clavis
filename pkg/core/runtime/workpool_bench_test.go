package runtime

import (
	"context"
	"testing"
)

func BenchmarkWorkPoolSubmitDo(b *testing.B) {
	pool := NewWorkPool(WorkPoolOptions{
		InteractiveConcurrency: 4,
		IOConcurrency:          4,
		BackgroundConcurrency:  2,
		QueueCapacity:          [3]int{256, 256, 256},
	})
	defer func() { _ = pool.Close(context.Background()) }()

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := pool.Do(ctx, LaneInteractive, "noop", func(context.Context) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWorkPoolSingleflight(b *testing.B) {
	pool := NewWorkPool(WorkPoolOptions{
		InteractiveConcurrency: 2,
		IOConcurrency:          4,
		BackgroundConcurrency:  2,
	})
	defer func() { _ = pool.Close(context.Background()) }()

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, _, err := pool.DoSingleflight(ctx, LaneIO, "shared-key", func(context.Context) (any, error) {
				return 1, nil
			}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

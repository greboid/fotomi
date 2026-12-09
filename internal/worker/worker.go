// Package worker runs pools that process queued asset IDs.
package worker

import (
	"context"
	"log/slog"
	"sync"
)

// Start adds max(n, 1) goroutines to wg that call fn for each ID until ctx is done.
// Errors are logged with msg unless ctx has been cancelled.
func Start(ctx context.Context, wg *sync.WaitGroup, n int, queue <-chan string, msg string, fn func(context.Context, string) error) {
	for range max(n, 1) {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case id := <-queue:
					if err := fn(ctx, id); err != nil && ctx.Err() == nil {
						slog.Error(msg, "asset", id, "error", err)
					}
				}
			}
		})
	}
}

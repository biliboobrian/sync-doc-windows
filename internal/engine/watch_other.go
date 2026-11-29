//go:build !windows

package engine

import "context"

// Watch is a no-op outside Windows: the engine still syncs on remote changes
// (long-poll) and every few minutes.
func Watch(ctx context.Context, root string, changed func()) { <-ctx.Done() }

func hideFile(string) {}

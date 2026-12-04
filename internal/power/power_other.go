//go:build !windows

package power

import "context"

// KeepAwake is a no-op on platforms where display sleep is not managed here.
func KeepAwake(ctx context.Context) { <-ctx.Done() }

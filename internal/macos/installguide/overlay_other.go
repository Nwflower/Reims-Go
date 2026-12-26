//go:build !windows

package installguide

import "context"

// Run keeps the guide registered until the manager cancels it. Platforms
// without the Windows VM-window overlay still need that lifetime so poll and
// permission-denial restore can observe an active guide.
func Run(ctx context.Context, _ Guide) error {
	if ctx == nil {
		return nil
	}
	<-ctx.Done()
	return nil
}

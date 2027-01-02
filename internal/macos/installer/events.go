package installer

import "github.com/Nwflower/reims-go/internal/host"

// Kind is what an Update reports.
type Kind = host.Kind

const (
	KindStep     = host.KindStep
	KindProgress = host.KindProgress
	KindNote     = host.KindNote
)

type Update = host.Update

func percentOf(done, total int64) float64 {
	if total <= 0 {
		return -1
	}
	if done > total {
		done = total
	}
	return float64(done) * 100 / float64(total)
}

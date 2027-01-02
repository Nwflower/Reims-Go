package host

import "github.com/Nwflower/reims-go/internal/host/paging"

// StartMarginGB is the commit memory a VM needs beyond its guest RAM: QEMU's own
// allocations and the graphics path. Conservative; refine with measurements.
const StartMarginGB = 1.0

// memoryChoices are the sizes the UI offers (GB).
var memoryChoices = []float64{4, 6, 8, 12, 16, 24, 32, 48, 64}

type PagingFile = paging.PagingFile

// CommitHeadroom returns the reachable Windows commit limit and available
// commit charge, adding expandable paging-file capacity on top of current
// values. Windows expands system-managed or min/max-sized paging files on
// demand when a commit exceeds the current limit, capped by each file's
// maximum size and its volume's free space minus the disk reserve;
// fixed-size or disabled paging files add zero growth.
func CommitHeadroom(limitGB, availGB float64, files []PagingFile) (reachableLimitGB, reachableAvailGB float64) {
	growth := PagingFileGrowthGB(files)
	return limitGB + growth, availGB + growth
}

func PagingFileGrowthGB(files []PagingFile) float64 { return paging.PagingFileGrowthGB(files) }

const (
	// recommendedRAMShare leaves most of the host's memory to the host: its own
	// programs and the VM's engine and graphics need it besides guest RAM.
	recommendedRAMShare = 0.4
	// maxRecommendedMemoryGB caps the default on large hosts; users can pick more.
	maxRecommendedMemoryGB = 16.0
)

// RecommendedMemoryGB is the default memory of a new VM: the largest offered
// size that fits in 40% of physical RAM, in 16 GB, and in the commit memory
// Windows can still grant (minus StartMarginGB and 2 GB headroom for the
// host). At least 4. The wizard mirrors it in frontend/src/lib/format.ts.
func RecommendedMemoryGB(rep Report) float64 {
	limit := min(rep.TotalRAMGB*recommendedRAMShare, maxRecommendedMemoryGB)
	if rep.CommitAvailGB > 0 {
		if c := rep.CommitAvailGB - StartMarginGB - 2; c < limit {
			limit = c
		}
	}
	best := memoryChoices[0]
	for _, m := range memoryChoices {
		if m <= limit {
			best = m
		}
	}
	return best
}

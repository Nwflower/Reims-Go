// Package paging estimates available commit headroom from Windows paging files.
package paging

import "strings"

// pagingFileDiskReserveGB is the free space left on a paging file's volume
// when estimating how far the file can still grow.
const pagingFileDiskReserveGB = 2.0

// PagingFile is one paging file as Windows reports it, plus the free space of
// the volume it lives on.
type PagingFile struct {
	Volume       string  // e.g. `C:\`; files on one volume share its free space
	CurrentGB    float64 // current size
	MaxGB        float64 // largest size Windows may grow it to
	VolumeFreeGB float64
}

// PagingFileGrowthGB is how much the paging files can still grow in total.
func PagingFileGrowthGB(files []PagingFile) float64 {
	volumeLeft := map[string]float64{}
	total := 0.0
	for _, f := range files {
		vol := strings.ToUpper(f.Volume)
		left, seen := volumeLeft[vol]
		if !seen {
			left = f.VolumeFreeGB - pagingFileDiskReserveGB
		}
		grow := f.MaxGB - f.CurrentGB
		if grow > left {
			grow = left
		}
		if grow <= 0 {
			volumeLeft[vol] = left
			continue
		}
		volumeLeft[vol] = left - grow
		total += grow
	}
	return total
}

package host

import "testing"

func TestProbePagingFilesLive(t *testing.T) {
	files, err := ProbePagingFiles()
	if err != nil {
		t.Fatalf("ProbePagingFiles: %v", err)
	}
	for _, f := range files {
		if f.Volume == "" || f.CurrentGB <= 0 || f.MaxGB < 0 || f.VolumeFreeGB < 0 {
			t.Errorf("implausible paging file %+v", f)
		}
		t.Logf("%s current %.1f GB max %.1f GB volume free %.1f GB", f.Volume, f.CurrentGB, f.MaxGB, f.VolumeFreeGB)
	}
	limit, avail, growth, ok := probeCommitGB()
	if !ok || limit <= 0 || avail < 0 || avail > limit || growth < 0 {
		t.Fatalf("probeCommitGB = %.1f, %.1f, %.1f, %v", limit, avail, growth, ok)
	}
	t.Logf("reachable commit limit %.1f GB, can grant %.1f GB, paging file growth %.1f GB", limit, avail, growth)
}

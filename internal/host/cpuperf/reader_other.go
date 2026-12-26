//go:build !windows

package cpuperf

func newReader() func() (float64, bool) {
	return func() (float64, bool) { return 0, false }
}

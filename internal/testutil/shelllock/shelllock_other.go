//go:build !windows

package shelllock

func Acquire() (func(), error) {
	return func() {}, nil
}

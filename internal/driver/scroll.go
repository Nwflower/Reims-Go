package driver

import (
	"context"
	"time"
)

const (
	maxScrollNotches    = 120
	scrollNotchInterval = 15 * time.Millisecond
)

// SendScrollNotches turns a console scroll into tablet wheel reports. Delta is
// positive downwards while the wheel is positive upwards, and macOS only follows
// a wheel that reports one notch at a time.
func SendScrollNotches(ctx context.Context, delta int, send func(notch int32) error) error {
	notch, steps := int32(-1), delta
	if steps < 0 {
		notch, steps = 1, -steps
	}
	for i := range min(steps, maxScrollNotches) {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(scrollNotchInterval):
			}
		}
		if err := send(notch); err != nil {
			return err
		}
	}
	return nil
}

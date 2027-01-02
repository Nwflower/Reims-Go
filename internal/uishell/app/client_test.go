package app

import (
	"context"
	"errors"
	"testing"

	"github.com/Nwflower/reims-go/internal/coreipc"
)

func TestCanceledProxy(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a := WithContext(ctx, &coreipc.Conn{}, nil)
	if _, err := a.PickFile("", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

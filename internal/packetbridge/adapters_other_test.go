//go:build !windows && !linux

package packetbridge

import (
	"context"
	"errors"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestListAdaptersWithoutPacketCapture(t *testing.T) {
	adapters, err := ListAdapters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(adapters) != 0 {
		t.Fatalf("adapters = %#v", adapters)
	}
	var coded *i18n.CodedError
	if err := Available(); !errors.As(err, &coded) || coded.Code != "E_NETWORK_PACKET_WINDOWS_ONLY" {
		t.Fatalf("Available() = %v", err)
	}
}

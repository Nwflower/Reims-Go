package driver

import (
	"context"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestSidecarDriverCreatePlanCapabilityGate(t *testing.T) {
	withoutCap := NewSidecarDriver(plugin.GuestDriverContribution{
		ID:           "vendor.driver.no-plan",
		Capabilities: []string{CapHosted},
	}, nil)
	if _, ok := CreatePlanProviderOf(withoutCap); ok {
		t.Fatal("CreatePlanProviderOf must reject SidecarDriver without CapCreatePlan")
	}
	if _, err := withoutCap.(*SidecarDriver).CreatePlan(context.Background(), CreatePlanInput{
		Host: host.Report{WHPX: host.WHPXReady},
	}); err == nil || !strings.Contains(err.Error(), "does not support create plans") {
		t.Fatalf("expected capability rejection error, got %v", err)
	}

	withCap := NewSidecarDriver(plugin.GuestDriverContribution{
		ID:           "vendor.driver.with-plan",
		Capabilities: []string{CapHosted, CapCreatePlan},
	}, nil)
	if _, ok := CreatePlanProviderOf(withCap); !ok {
		t.Fatal("CreatePlanProviderOf must accept SidecarDriver declaring CapCreatePlan")
	}
}

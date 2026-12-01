// Package networkbridge 管理 Windows 原生网桥；虚拟机配置仍由 reims-ctl 写入。
package networkbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

type Adapter struct {
	Index       int    `json:"index"`
	GUID        string `json:"guid"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Speed       string `json:"speed"`
	Physical    bool   `json:"physical"`
	Wireless    bool   `json:"wireless"`
	Tap         bool   `json:"tap"`
	Bridge      bool   `json:"bridge"`
	Bridged     bool   `json:"bridged"`
	BridgeGUID  string `json:"bridge_guid"`
}

type Report struct {
	Adapters        []Adapter `json:"adapters"`
	BridgeGUID      string    `json:"bridge_guid"`
	BridgeName      string    `json:"bridge_name"`
	UplinkGUID      string    `json:"uplink_guid"`
	TapName         string    `json:"tap_name"`
	Ready           bool      `json:"ready"`
	LiveBackend     string    `json:"live_backend"`
	Problem         string    `json:"problem"`
	Managed         bool      `json:"managed"`
	RecoveryPending bool      `json:"recovery_pending"`
	Notes           []string  `json:"notes"`
}

type Request struct {
	Action     string   `json:"action"`
	Owner      string   `json:"owner"`
	TapName    string   `json:"tap_name"`
	UplinkGUID string   `json:"uplink_guid"`
	KnownTaps  []string `json:"known_taps"`
	BusyTaps   []string `json:"busy_taps"`
	DriverDir  string   `json:"driver_dir"`
	PID        int      `json:"pid"`
	ResultPath string   `json:"result_path,omitempty"`
	KeepTap    bool     `json:"keep_tap,omitempty"`
	RemoveTap  bool     `json:"remove_tap,omitempty"`
}

type Result struct {
	Report  Report              `json:"report"`
	Error   string              `json:"error"`
	Failure *networkmsg.Failure `json:"failure,omitempty"`
}

func OwnerID(vmDir string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.ReplaceAll(vmDir, "/", "\\"))))
	return hex.EncodeToString(h[:12])
}

func TapName(vmDir string) string { return "Reims-" + OwnerID(vmDir)[:12] }

func Inspect(ctx context.Context, tap string, pid int) (Report, error) {
	return run(ctx, Request{Action: "inspect", TapName: tap, PID: pid}, false)
}

func Apply(ctx context.Context, req Request) (Report, error) {
	if req.Action != "ensure" && req.Action != "release" {
		return Report{}, networkmsg.Error("bridge_action_invalid", nil)
	}
	if len(req.Owner) != 24 {
		return Report{}, networkmsg.Error("bridge_owner_invalid", nil)
	}
	return run(ctx, req, true)
}

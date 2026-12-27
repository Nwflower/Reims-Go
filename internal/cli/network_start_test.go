package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

func TestExplicitCurrentDataRootCanHandoff(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	if !canHandoffDataRoot(root) || !canHandoffDataRoot(filepath.Join(root, ".")) {
		t.Fatal("显式指定相同数据目录不应绕过管理器")
	}
	other := filepath.Join(root, "other")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	if canHandoffDataRoot(other) {
		t.Fatal("不应将其他数据目录交给当前管理器")
	}
}

func TestDirectBridgeStartAndResumeAreRejected(t *testing.T) {
	dir := t.TempDir()
	if err := reims.SaveNetworkRecord(dir, reims.NetworkRecord{Mode: "bridge"}); err != nil {
		t.Fatal(err)
	}
	if err := checkDirectBridge(dir, "custom", "-netdev stream,id=reimsbridge0 -device virtio-net-pci,netdev=,netdev=reimsbridge0"); err == nil {
		t.Fatal("invalid managed bridge classified as custom")
	}
	if err := checkDirectBridge(dir, "custom", "-netdev user,id=other -device virtio-net-pci,netdev=other"); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"bridge", "nat", "off"} {
		err := requireDirectNetwork(driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, DriverData: map[string]any{"network_mode": mode}})
		if (err != nil) != (mode == "bridge") {
			t.Errorf("直接启动 %s: %v", mode, err)
		}
	}
	if err := requireDirectNetwork(driver.VMInfo{DriverID: "example.other", DriverData: map[string]any{"network_mode": "bridge"}}); err != nil {
		t.Fatalf("不应限制其他驱动自己的桥接实现: %v", err)
	}
}

func TestDirectStartRefusesPluginNetworks(t *testing.T) {
	if err := checkDirectBridge(t.TempDir(), "provider", ""); err == nil {
		t.Fatal("插件网络只能由管理器接管，命令行不得直接启动")
	}
	dir := t.TempDir()
	if err := reims.SaveNetworkRecord(dir, reims.NetworkRecord{Version: 1, Mode: "provider", Provider: "vendor.proxy/socks"}); err != nil {
		t.Fatal(err)
	}
	// 记录仍指向插件网络时，即使配置又开启了内置网络也不得改走 NAT 启动。
	if err := checkDirectBridge(dir, "nat", ""); err == nil {
		t.Fatal("插件网络记录存在时不得以 NAT 直接启动")
	}
}

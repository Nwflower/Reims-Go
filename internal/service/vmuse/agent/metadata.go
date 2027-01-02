// Package agent bridges VM Use to the driver and plugin registries.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

const ownershipFile = ".reims-go-computer-use"

type Ownership struct {
	Version  int    `json:"version"`
	PluginID string `json:"plugin_id"`
	VMKey    string `json:"vm_key"`
	// SourceVM is the driver-qualified key of the VM the clone was taken from.
	// A clone has no vm settings of its own (login password, SSH user), so
	// secret and username lookups fall back to the source while it is still
	// authorized. Older markers omit it and simply have no fallback.
	SourceVM string `json:"source_vm,omitempty"`
}

func WriteOwnership(vmDir, pluginID, vmKey, sourceVM string) error {
	vmDir = strings.TrimSpace(vmDir)
	pluginID = strings.TrimSpace(pluginID)
	vmKey = strings.TrimSpace(vmKey)
	sourceVM = strings.TrimSpace(sourceVM)
	if vmDir == "" || pluginID == "" || vmKey == "" {
		return errors.New("temporary VM ownership metadata is incomplete")
	}
	data, err := json.Marshal(Ownership{Version: 1, PluginID: pluginID, VMKey: vmKey, SourceVM: sourceVM})
	if err != nil {
		return err
	}
	path := filepath.Join(vmDir, ownershipFile)
	file, err := os.CreateTemp(vmDir, ownershipFile+".tmp-")
	if err != nil {
		return fmt.Errorf("stage temporary VM ownership marker: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if _, err := file.Write(append(data, '\n')); err != nil {
		_ = file.Close()
		return fmt.Errorf("write temporary VM ownership marker: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync temporary VM ownership marker: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temporary VM ownership marker: %w", err)
	}
	if err := os.Link(tempPath, path); err != nil {
		return fmt.Errorf("publish temporary VM ownership marker: %w", err)
	}
	return nil
}

func RemoveOwnership(vmDir string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	_ = os.Remove(filepath.Join(vmDir, ownershipFile))
}

// ReadOwnership reads the marker the host wrote when it cloned a VM
// for a plugin. The marker, not the VM name, is what makes a VM a plugin's
// temporary clone, so a plugin may name its clones freely.
func ReadOwnership(vm driver.VMInfo) (Ownership, bool) {
	if vm.Directory == "" {
		return Ownership{}, false
	}
	raw, err := os.ReadFile(filepath.Join(vm.Directory, ownershipFile))
	if err != nil {
		return Ownership{}, false
	}
	var marker Ownership
	if json.Unmarshal(raw, &marker) != nil || marker.Version != 1 || marker.PluginID == "" || marker.VMKey != vm.Ref().Key() {
		return Ownership{}, false
	}
	return marker, true
}

func PersistOwnership(vm driver.VMInfo, pluginID, vmKey, sourceVM string) error {
	if vm.Directory == "" {
		return errors.New("temporary clone directory is unavailable")
	}
	if err := WriteOwnership(vm.Directory, pluginID, vmKey, sourceVM); err != nil {
		return err
	}
	marker, ok := ReadOwnership(vm)
	if !ok || marker.PluginID != pluginID || marker.SourceVM != strings.TrimSpace(sourceVM) {
		return errors.New("temporary VM ownership marker could not be verified")
	}
	return nil
}

func View(vm driver.VMInfo, accessEnabled, owned bool, phase string, sshUser func() string) pluginproto.VMView {
	view := pluginproto.VMView{
		VM:         vm.Ref().Key(),
		Name:       vm.Name,
		DriverID:   vm.DriverID,
		State:      vm.State,
		Authorized: accessEnabled,
		Phase:      phase,
		Owned:      owned,
	}
	if vm.CPUs > 0 {
		view.CPUs = vm.CPUs
	}
	if vm.Memory != "" {
		view.Memory = vm.Memory
	}
	if vm.DiskSummary != "" {
		view.DiskSummary = vm.DiskSummary
	}
	if accessEnabled && vm.SSHPort > 0 {
		view.SSHPort = vm.SSHPort
	}
	if len(vm.Capabilities) > 0 {
		view.Capabilities = append([]string(nil), vm.Capabilities...)
	}
	if accessEnabled {
		if username := sshUser(); username != "" {
			view.SSHUsername = username
		}
		if len(vm.Endpoints) > 0 {
			eps := make([]pluginproto.VMEndpoint, 0, len(vm.Endpoints))
			for _, ep := range vm.Endpoints {
				eps = append(eps, pluginproto.VMEndpoint{
					Kind:   ep.Kind,
					Host:   ep.Host,
					Port:   ep.Port,
					User:   ep.User,
					Distro: ep.Distro,
					VM:     ep.VM,
					Serial: ep.Serial,
					Ready:  ep.Ready,
				})
			}
			view.Endpoints = eps
		}
	}
	return view
}

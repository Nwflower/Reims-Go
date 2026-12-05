package applevz

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

func (b resourceBounds) validate(cfg vmConfig) error {
	if cfg.CPUs < b.MinCPU || cfg.CPUs > b.MaxCPU {
		return fmt.Errorf("this guest and host require %d–%d vCPUs", b.MinCPU, b.MaxCPU)
	}
	if uint64(cfg.MemoryMiB) < b.MinRAM || uint64(cfg.MemoryMiB) > b.MaxRAM {
		return fmt.Errorf("this guest and host require %d–%d MiB RAM", b.MinRAM, b.MaxRAM)
	}
	return nil
}

func (vm instance) applyGuestMinimum(bounds resourceBounds) (resourceBounds, error) {
	raw, err := readSmallFile(vm.path(machineDirectory, "requirements.json"))
	if errors.Is(err, os.ErrNotExist) {
		return bounds, nil // VMs installed before Nivfold may not have these metadata.
	}
	if err != nil {
		return bounds, err
	}
	var minimum struct {
		Version int    `json:"version"`
		CPU     int    `json:"minimum_cpu_count"`
		RAM     uint64 `json:"minimum_memory_mib"`
	}
	if err := json.Unmarshal(raw, &minimum); err != nil || minimum.Version != 1 || minimum.CPU < 1 || minimum.RAM < 1 {
		return bounds, errors.New("invalid or incompatible Nivfold guest requirements")
	}
	bounds.MinCPU = max(bounds.MinCPU, minimum.CPU)
	bounds.MinRAM = max(bounds.MinRAM, minimum.RAM)
	if bounds.MinCPU > bounds.MaxCPU || bounds.MinRAM > bounds.MaxRAM {
		return bounds, errors.New("the guest's minimum CPU or memory exceeds this host's limit")
	}
	return bounds, nil
}

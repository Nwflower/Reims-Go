// Package processid binds local leases to a specific process lifetime.
package processid

import (
	"errors"
	"os"
	"runtime"
)

type Identity struct {
	PID             uint32 `json:"pid"`
	CreateTime100ns int64  `json:"create_time_100ns"`
	// Linux identities are boot-relative. Only the raw ticks and boot ID
	// determine identity. The 100ns field is a compatibility projection.
	Format     string `json:"identity_format,omitempty"`
	StartTicks int64  `json:"start_ticks,omitempty"`
	BootID     string `json:"boot_id,omitempty"`
}

func Current() (Identity, error) {
	pid := uint32(os.Getpid())
	ct, err := creationTime(pid)
	if err != nil {
		return Identity{}, err
	}
	if ct <= 0 {
		return Identity{}, errors.New("cannot determine process start time")
	}
	return currentIdentity(pid, ct)
}

// Alive only reports false without an error for a confirmed exit or PID reuse.
func (id Identity) Alive() (bool, error) {
	if id.PID == 0 || id.CreateTime100ns <= 0 {
		return false, errors.New("invalid process identity")
	}
	if runtime.GOOS != "linux" && (id.Format != "" || id.StartTicks != 0 || id.BootID != "") {
		return false, errors.New("unknown process identity format")
	}
	return alive(id)
}

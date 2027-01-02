package processid

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

const linuxFormat = "linux-proc-ticks-v1"

var bootUUID = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

func bootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if !bootUUID.MatchString(id) {
		return "", errors.New("invalid Linux boot ID")
	}
	return id, nil
}

func currentIdentity(pid uint32, ticks int64) (Identity, error) {
	boot, err := bootID()
	if err != nil {
		return Identity{}, err
	}
	return Identity{PID: pid, Format: linuxFormat, BootID: boot, StartTicks: ticks, CreateTime100ns: ticks * 100_000}, nil
}

func alive(id Identity) (bool, error) {
	if id.PID > 1<<31-1 || id.Format != linuxFormat || !bootUUID.MatchString(id.BootID) || id.StartTicks <= 0 || id.CreateTime100ns != id.StartTicks*100_000 {
		return false, errors.New("unknown or inconsistent Linux process identity")
	}
	boot, err := bootID()
	if err != nil || boot != id.BootID {
		return false, err
	}
	ticks, err := creationTime(id.PID)
	return ticks == id.StartTicks, err
}

func creationTime(pid uint32) (int64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// comm may itself contain spaces and parentheses. Field 22 is starttime
	// in Linux USER_HZ (100 ticks/sec on supported Linux architectures).
	end := strings.LastIndexByte(string(data), ')')
	fields := strings.Fields(string(data[end+1:]))
	if end < 0 || len(fields) <= 19 {
		return 0, errors.New("malformed /proc stat")
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return 0, nil
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return 0, err
	}
	if ticks <= 0 {
		return 0, errors.New("invalid Linux process start ticks")
	}
	return ticks, nil
}

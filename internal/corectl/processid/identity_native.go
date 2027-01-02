//go:build !linux

package processid

func currentIdentity(pid uint32, ct int64) (Identity, error) {
	return Identity{PID: pid, CreateTime100ns: ct}, nil
}

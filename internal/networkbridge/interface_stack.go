package networkbridge

type interfaceStackRow struct {
	Higher uint32
	Lower  uint32
}

// Windows 桥协议的勾选状态只是配置；接口堆栈中存在完整路径才说明内部端口已绑定。
func stackHasPath(rows []interfaceStackRow, lower, higher uint32) bool {
	if lower == 0 || higher == 0 {
		return false
	}
	seen := map[uint32]bool{}
	pending := []uint32{lower}
	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]
		if current == higher {
			return true
		}
		if seen[current] {
			continue
		}
		seen[current] = true
		for _, row := range rows {
			if row.Lower == current {
				pending = append(pending, row.Higher)
			}
		}
	}
	return false
}

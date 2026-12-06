package host

import "math/bits"

// Non-cache usage is anonymous memory less purgeable pages, plus wired
// memory and the physical pages occupied by the compressor. File-backed
// cache is not counted as used here; this is an estimate, not memory pressure.
func darwinMemoryBytes(total, pageSize, anonymous, purgeable, wired, compressed uint64) (uint64, bool) {
	if total == 0 || pageSize == 0 {
		return 0, false
	}
	anonymous -= min(anonymous, purgeable)
	pages, carry := bits.Add64(anonymous, wired, 0)
	if carry != 0 {
		return 0, false
	}
	pages, carry = bits.Add64(pages, compressed, 0)
	if carry != 0 || pages > total/pageSize {
		return 0, false
	}
	return pages * pageSize, true
}

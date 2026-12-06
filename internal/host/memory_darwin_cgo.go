//go:build darwin && cgo

package host

/*
#include <mach/mach.h>
#include <mach/mach_host.h>
#include <unistd.h>

static int reims_memory_stats(vm_statistics64_data_t *stats) {
	mach_port_t host = mach_host_self();
	mach_msg_type_number_t count = HOST_VM_INFO64_COUNT;
	kern_return_t result = host_statistics64(host, HOST_VM_INFO64, (host_info64_t)stats, &count);
	mach_port_deallocate(mach_task_self(), host);
	return result == KERN_SUCCESS && count >= HOST_VM_INFO64_REV1_COUNT;
}
*/
import "C"

func darwinUsedMemory(total uint64) (uint64, bool) {
	var stats C.vm_statistics64_data_t
	if C.reims_memory_stats(&stats) == 0 {
		return 0, false
	}
	return darwinMemoryBytes(total, uint64(C.getpagesize()), uint64(stats.internal_page_count),
		uint64(stats.purgeable_count), uint64(stats.wire_count), uint64(stats.compressor_page_count))
}

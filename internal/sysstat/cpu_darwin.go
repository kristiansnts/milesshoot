//go:build darwin && cgo

package sysstat

/*
#include <mach/mach.h>
#include <mach/mach_host.h>

static int cpu_ticks(unsigned long long *busy, unsigned long long *total) {
	static mach_port_t host = 0;
	if (!host) host = mach_host_self();
	host_cpu_load_info_data_t info;
	mach_msg_type_number_t count = HOST_CPU_LOAD_INFO_COUNT;
	if (host_statistics(host, HOST_CPU_LOAD_INFO, (host_info_t)&info, &count) != KERN_SUCCESS) return 0;
	unsigned long long u = info.cpu_ticks[CPU_STATE_USER], s = info.cpu_ticks[CPU_STATE_SYSTEM],
		n = info.cpu_ticks[CPU_STATE_NICE], i = info.cpu_ticks[CPU_STATE_IDLE];
	*busy = u + s + n;
	*total = u + s + n + i;
	return 1;
}
*/
import "C"

func readTicks() (ticks, bool) {
	var busy, total C.ulonglong
	if C.cpu_ticks(&busy, &total) == 0 {
		return ticks{}, false
	}
	return ticks{busy: uint64(busy), total: uint64(total)}, true
}

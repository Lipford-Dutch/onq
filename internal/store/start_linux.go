package store

import (
	"bytes"
	"fmt"
	"os"
	"strings"
)

// processStart says when process pid started, or "" when the system does not
// say. It is the boot's id, since the kernel counts from boot, this process's
// pid namespace, since pid is an id in it, and the start time.
func processStart(pid int) string {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	ns, _ := os.Readlink("/proc/self/ns/pid") // "" when hidden
	// The second field is the program's name in parentheses, which may hold
	// spaces and parentheses; the start time is field 22.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 {
		return ""
	}
	return strings.TrimSpace(string(boot)) + "/" + ns + "/" + fields[19]
}

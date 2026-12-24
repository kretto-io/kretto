package system

import (
	"fmt"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// ApplyGoMemoryLimit sets GOMEMLIMIT to 90% of the cgroup limit
func ApplyGoMemoryLimit() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}

	limit := cgroupMemoryLimit()
	if limit <= 0 {
		return
	}

	value := limit * 9 / 10
	debug.SetMemoryLimit(value)

	fmt.Fprintf(os.Stderr, "[gomemlimit]: GOMEMLIMIT=%dMiB, limit %dMiB\n", value>>20, limit>>20)
}

func cgroupMemoryLimit() int64 {
	// cgroup v2
	if b, err := os.ReadFile("/sys/fs/cgroup/memory.max"); err == nil {
		if n, ok := parseBytes(strings.TrimSpace(string(b))); ok {
			return n
		}
	}

	// cgroup v1
	if b, err := os.ReadFile("/sys/fs/cgroup/memory/memory.limit_in_bytes"); err == nil {
		if n, ok := parseBytes(strings.TrimSpace(string(b))); ok {
			return n
		}
	}

	return 0
}

func parseBytes(s string) (int64, bool) {
	if s == "" || s == "max" {
		// No limit
		return 0, false
	}

	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}

	return n, true
}

//go:build linux

package spooledtempfile

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Overridable in tests:
var (
	cgv2UsagePath = "/sys/fs/cgroup/memory.current"
	cgv2HighPath  = "/sys/fs/cgroup/memory.high"
	cgv2MaxPath   = "/sys/fs/cgroup/memory.max"
	cgv2StatPath  = "/sys/fs/cgroup/memory.stat"

	cgv1UsagePath = "/sys/fs/cgroup/memory/memory.usage_in_bytes"
	cgv1LimitPath = "/sys/fs/cgroup/memory/memory.limit_in_bytes"
	cgv1StatPath  = "/sys/fs/cgroup/memory/memory.stat"

	procMeminfoPath = "/proc/meminfo"
)

// getSystemMemoryUsedFraction returns used/limit for the container if
// cgroup limits are set; otherwise falls back to host /proc/meminfo.
//
// For cgroups, "used" is the working set: usage minus inactive file cache, the
// same figure kubelet uses for eviction (container_memory_working_set_bytes).
// Raw usage includes page cache, which the kernel only reclaims near the limit,
// so a container that writes files steadily would otherwise read as ~100% used.
var getSystemMemoryUsedFraction = func() (float64, error) {
	probes := []func() (float64, bool, error){
		cgroupV2UsedFraction,
		cgroupV1UsedFraction,
	}

	for _, p := range probes {
		if frac, ok, err := p(); err != nil {
			return 0, err
		} else if ok {
			return frac, nil
		}
	}

	return hostMeminfoUsedFraction()
}

func cgroupV2UsedFraction() (frac float64, ok bool, err error) {
	usage, uok, err := readUint64FileIfExists(cgv2UsagePath)
	if err != nil {
		return 0, false, err
	}
	if !uok {
		return 0, false, nil // not cgroup v2 (or not accessible)
	}

	// Try memory.high first
	highStr, hok, err := readStringFileIfExists(cgv2HighPath)
	if err != nil {
		return 0, false, err
	}

	var high, max uint64
	var haveHigh bool
	if hok {
		hs := strings.TrimSpace(highStr)
		if hs != "" && hs != "max" {
			if v, e := strconv.ParseUint(hs, 10, 64); e == nil && v > 0 {
				high, haveHigh = v, true
			}
		}
	}

	// Always read memory.max as fallback (and for sanity checks)
	maxStr, mok, err := readStringFileIfExists(cgv2MaxPath)
	if err != nil {
		return 0, false, err
	}
	var haveMax bool
	if mok {
		ms := strings.TrimSpace(maxStr)
		if ms != "" && ms != "max" {
			if v, e := strconv.ParseUint(ms, 10, 64); e == nil && v > 0 {
				max, haveMax = v, true
			}
		}
	}

	// Choose denominator: prefer valid 'high' unless it is >= max.
	var limit uint64
	switch {
	case haveHigh && haveMax && high < max:
		limit = high
	case haveMax:
		limit = max
	case haveHigh:
		limit = high
	default:
		return 0, false, nil // no effective limit
	}

	usage = workingSet(usage, cgv2StatPath, "inactive_file")
	return float64(usage) / float64(limit), true, nil
}

func cgroupV1UsedFraction() (frac float64, ok bool, err error) {
	usage, uok, err := readUint64FileIfExists(cgv1UsagePath)
	if err != nil {
		return 0, false, err
	}

	limit, lok, err := readUint64FileIfExists(cgv1LimitPath)
	if err != nil {
		return 0, false, err
	}
	if !uok || !lok || limit == 0 {
		return 0, false, nil
	}

	// Some kernels report a huge limit (e.g., ~max uint64) to mean "no limit"
	if limit > (1 << 60) { // heuristic ~ 1 exabyte
		return 0, false, nil
	}

	// total_inactive_file is hierarchical (includes child cgroups), matching usage_in_bytes.
	usage = workingSet(usage, cgv1StatPath, "total_inactive_file")

	return float64(usage) / float64(limit), true, nil
}

// workingSet returns usage minus the inactive file cache reported under key in
// the memory.stat file at statPath, clamped at 0. Inactive file pages are the
// first the kernel reclaims under pressure, so they contribute little to OOM risk
// (dirty pages among them are freed once written back; the kernel throttles writers
// rather than letting them accumulate).
// If memory.stat cannot be read or lacks the key, usage is returned unchanged:
// that is the previous (more conservative) behaviour, never a less safe one.
func workingSet(usage uint64, statPath, key string) uint64 {
	stat, err := readKeyValueFile(statPath)
	if err != nil {
		return usage
	}
	inactive, ok := stat[key]
	if !ok {
		return usage
	}
	if inactive >= usage {
		return 0
	}
	return usage - inactive
}

// readKeyValueFile parses a file of "<key> <value>" lines (cgroup memory.stat)
// or "<key>: <value> [unit]" lines (/proc/meminfo). Keys are returned without the
// trailing colon; lines whose value is not a uint64 are skipped.
func readKeyValueFile(path string) (map[string]uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open %s: %v", path, err)
	}
	defer f.Close()

	kv := make(map[string]uint64)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		kv[strings.TrimSuffix(fields[0], ":")] = v
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scanner error reading %s: %v", path, err)
	}
	return kv, nil
}

func hostMeminfoUsedFraction() (float64, error) {
	mi, err := readKeyValueFile(procMeminfoPath)
	if err != nil {
		return 0, err
	}

	// Values are in kB; the unit cancels in the fraction. Missing keys read as 0.
	memTotal, memAvailable := mi["MemTotal"], mi["MemAvailable"]
	memFree, buffers, cached := mi["MemFree"], mi["Buffers"], mi["Cached"]
	if memTotal == 0 {
		return 0, fmt.Errorf("could not find MemTotal in /proc/meminfo")
	}

	var used uint64
	if memAvailable > 0 {
		used = memTotal - memAvailable
	} else {
		approxAvailable := memFree + buffers + cached
		used = memTotal - approxAvailable
	}

	return float64(used) / float64(memTotal), nil
}

func readUint64FileIfExists(path string) (val uint64, ok bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, err
	}

	// v2 may use "max"; caller handles that as not-ok
	v, perr := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if perr != nil {
		return 0, false, nil
	}

	return v, true, nil
}

func readStringFileIfExists(path string) (string, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}

	return string(data), true, nil
}

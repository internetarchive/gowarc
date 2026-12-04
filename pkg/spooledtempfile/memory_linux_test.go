//go:build linux

package spooledtempfile

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// --- helpers ---

type savedPaths struct {
	v2Usage, v2High, v2Max, v2Stat string
	v1Usage, v1Limit, v1Stat       string
	meminfo                        string
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func saveAndRedirectPaths(t *testing.T, base string) (restore func()) {
	t.Helper()

	old := savedPaths{
		v2Usage: cgv2UsagePath, v2High: cgv2HighPath, v2Max: cgv2MaxPath, v2Stat: cgv2StatPath,
		v1Usage: cgv1UsagePath, v1Limit: cgv1LimitPath, v1Stat: cgv1StatPath,
		meminfo: procMeminfoPath,
	}

	// Point to files under base; tests will create only what they need.
	cgv2UsagePath = filepath.Join(base, "sys/fs/cgroup/memory.current")
	cgv2HighPath = filepath.Join(base, "sys/fs/cgroup/memory.high")
	cgv2MaxPath = filepath.Join(base, "sys/fs/cgroup/memory.max")
	cgv2StatPath = filepath.Join(base, "sys/fs/cgroup/memory.stat")
	cgv1UsagePath = filepath.Join(base, "sys/fs/cgroup/memory/memory.usage_in_bytes")
	cgv1LimitPath = filepath.Join(base, "sys/fs/cgroup/memory/memory.limit_in_bytes")
	cgv1StatPath = filepath.Join(base, "sys/fs/cgroup/memory/memory.stat")
	procMeminfoPath = filepath.Join(base, "proc/meminfo")

	return func() {
		cgv2UsagePath, cgv2HighPath, cgv2MaxPath, cgv2StatPath = old.v2Usage, old.v2High, old.v2Max, old.v2Stat
		cgv1UsagePath, cgv1LimitPath, cgv1StatPath = old.v1Usage, old.v1Limit, old.v1Stat
		procMeminfoPath = old.meminfo
	}
}

// --- cgroup v2 ---

func TestCgroupV2_UsesHighWhenStricterThanMax(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	// usage=400
	writeFile(t, dir, "sys/fs/cgroup/memory.current", "400")
	// high=800, max=1000 -> use high, frac = 0.5
	writeFile(t, dir, "sys/fs/cgroup/memory.high", "800")
	writeFile(t, dir, "sys/fs/cgroup/memory.max", "1000")

	frac, ok, err := cgroupV2UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !ok {
		t.Fatalf("expected ok")
	}
	if got, want := frac, 0.5; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestCgroupV2_FallbackToMaxWhenHighIsMax(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory.current", "300")
	writeFile(t, dir, "sys/fs/cgroup/memory.high", "max") // unset
	writeFile(t, dir, "sys/fs/cgroup/memory.max", "600")  // use this

	frac, ok, err := cgroupV2UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !ok {
		t.Fatalf("expected ok")
	}
	if got, want := frac, 0.5; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestCgroupV2_FallbackToMaxWhenHighInvalid(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory.current", "256")
	writeFile(t, dir, "sys/fs/cgroup/memory.high", "not-a-number")
	writeFile(t, dir, "sys/fs/cgroup/memory.max", "512")

	frac, ok, err := cgroupV2UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !ok {
		t.Fatalf("expected ok")
	}
	if got, want := frac, 0.5; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestCgroupV2_UseMaxWhenHighGTE_Max(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory.current", "900")
	writeFile(t, dir, "sys/fs/cgroup/memory.high", "1000") // >= max
	writeFile(t, dir, "sys/fs/cgroup/memory.max", "1000")

	frac, ok, err := cgroupV2UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !ok {
		t.Fatalf("expected ok")
	}
	if got, want := frac, 0.9; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestCgroupV2_OnlyHighSet(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory.current", "50")
	writeFile(t, dir, "sys/fs/cgroup/memory.high", "100")
	// no max file

	frac, ok, err := cgroupV2UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !ok {
		t.Fatalf("expected ok")
	}
	if got, want := frac, 0.5; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestCgroupV2_NoLimitsOrUsageFile(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	// usage missing -> ok=false (not cgroup v2 / not accessible)
	_, ok, err := cgroupV2UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ok {
		t.Fatalf("expected ok=false when usage missing")
	}

	// Now create usage but high=max and no max => no effective limit
	writeFile(t, dir, "sys/fs/cgroup/memory.current", "123")
	writeFile(t, dir, "sys/fs/cgroup/memory.high", "max")
	frac, ok, err := cgroupV2UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ok {
		t.Fatalf("expected ok=false with no effective limit, got ok and frac=%v", frac)
	}
}

// --- cgroup working set (usage minus inactive file cache) ---

// Shaped like the reported Zeno pod (5 GiB limit, memory.current near the limit,
// mostly page cache from WARC writes); the active/inactive split is illustrative.
// Only the part that is not inactive file cache counts.
func TestCgroupV2_SubtractsInactiveFile(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	// uint64, not int: these byte counts overflow int on 32-bit platforms.
	const mib uint64 = 1 << 20
	writeFile(t, dir, "sys/fs/cgroup/memory.current", strconv.FormatUint(5000*mib, 10))
	writeFile(t, dir, "sys/fs/cgroup/memory.max", strconv.FormatUint(5120*mib, 10))
	writeFile(t, dir, "sys/fs/cgroup/memory.stat", strings.Join([]string{
		"inactive_file_extra 1", // before the real key: must not match as a prefix
		"anon " + strconv.FormatUint(450*mib, 10),
		"file " + strconv.FormatUint(4400*mib, 10),
		"active_file " + strconv.FormatUint(600*mib, 10),
		"inactive_file " + strconv.FormatUint(3800*mib, 10),
		"",
	}, "\n"))

	frac, ok, err := cgroupV2UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !ok {
		t.Fatalf("expected ok")
	}
	if got, want := frac, float64(1200)/5120; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
	if frac >= DefaultMaxRAMUsageFraction {
		t.Fatalf("frac=%v should be below the default threshold %v", frac, DefaultMaxRAMUsageFraction)
	}
}

func TestCgroupV2_InactiveFileWithHighDenominator(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory.current", "800")
	writeFile(t, dir, "sys/fs/cgroup/memory.high", "800")
	writeFile(t, dir, "sys/fs/cgroup/memory.max", "1000")
	writeFile(t, dir, "sys/fs/cgroup/memory.stat", "anon 200\ninactive_file 600\n")

	frac, ok, err := cgroupV2UsedFraction()
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got, want := frac, 0.25; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestCgroupV2_InactiveFileClampedAtZero(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	// The files are read separately, so inactive_file can exceed a stale usage reading.
	writeFile(t, dir, "sys/fs/cgroup/memory.current", "100")
	writeFile(t, dir, "sys/fs/cgroup/memory.max", "1000")
	writeFile(t, dir, "sys/fs/cgroup/memory.stat", "inactive_file 150\n")

	frac, ok, err := cgroupV2UsedFraction()
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if frac != 0 {
		t.Fatalf("frac=%v want=0", frac)
	}
}

func TestCgroupV2_StatMissingOrMalformedUsesRawUsage(t *testing.T) {
	cases := map[string]string{
		"no stat file":  "",
		"key absent":    "anon 100\nfile 500\n",
		"value invalid": "inactive_file nope\n",
	}
	for name, stat := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			restore := saveAndRedirectPaths(t, dir)
			defer restore()

			writeFile(t, dir, "sys/fs/cgroup/memory.current", "900")
			writeFile(t, dir, "sys/fs/cgroup/memory.max", "1000")
			if stat != "" {
				writeFile(t, dir, "sys/fs/cgroup/memory.stat", stat)
			}

			frac, ok, err := cgroupV2UsedFraction()
			if err != nil || !ok {
				t.Fatalf("ok=%v err=%v", ok, err)
			}
			if got, want := frac, 0.9; got != want {
				t.Fatalf("frac=%v want=%v", got, want)
			}
		})
	}
}

func TestCgroupV1_SubtractsTotalInactiveFile(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory/memory.usage_in_bytes", "400")
	writeFile(t, dir, "sys/fs/cgroup/memory/memory.limit_in_bytes", "400")
	// v1 reports both the local and the hierarchical (total_) value; use the latter.
	writeFile(t, dir, "sys/fs/cgroup/memory/memory.stat",
		"rss 50\ninactive_file 10\ntotal_rss 100\ntotal_inactive_file 300\n")

	frac, ok, err := cgroupV1UsedFraction()
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got, want := frac, 0.25; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestCgroupV1_StatMissingUsesRawUsage(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory/memory.usage_in_bytes", "300")
	writeFile(t, dir, "sys/fs/cgroup/memory/memory.limit_in_bytes", "400")
	// no memory.stat

	frac, ok, err := cgroupV1UsedFraction()
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got, want := frac, 0.75; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

// Through the entry point the spool check uses: the working set applies only
// when the cgroup has a limit; without one, /proc/meminfo decides.
func TestGetSystemMemoryUsedFraction_WorkingSetOnlyWithLimit(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory.current", "900")
	writeFile(t, dir, "sys/fs/cgroup/memory.max", "max")
	writeFile(t, dir, "sys/fs/cgroup/memory.stat", "inactive_file 600\n")
	writeFile(t, dir, "proc/meminfo", "MemTotal: 1000 kB\nMemAvailable: 250 kB\n")

	frac, err := getSystemMemoryUsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got, want := frac, 0.75; got != want {
		t.Fatalf("no limit: frac=%v want=%v (from meminfo)", got, want)
	}

	writeFile(t, dir, "sys/fs/cgroup/memory.max", "1000")
	frac, err = getSystemMemoryUsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got, want := frac, 0.3; got != want {
		t.Fatalf("with limit: frac=%v want=%v ((900-600)/1000)", got, want)
	}
}

// --- cgroup v1 ---

func TestCgroupV1_NormalFraction(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory/memory.usage_in_bytes", "200")
	writeFile(t, dir, "sys/fs/cgroup/memory/memory.limit_in_bytes", "400")

	frac, ok, err := cgroupV1UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !ok {
		t.Fatalf("expected ok")
	}
	if got, want := frac, 0.5; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestCgroupV1_HugeLimitMeansNoLimit(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	writeFile(t, dir, "sys/fs/cgroup/memory/memory.usage_in_bytes", "42")
	// > 1<<60
	writeFile(t, dir, "sys/fs/cgroup/memory/memory.limit_in_bytes", strconv.FormatUint((1<<60)+1, 10))

	_, ok, err := cgroupV1UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ok {
		t.Fatalf("expected ok=false for huge limit (no limit)")
	}
}

func TestCgroupV1_MissingFilesOrZeroLimit(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	// Only usage present -> not ok
	writeFile(t, dir, "sys/fs/cgroup/memory/memory.usage_in_bytes", "7")
	_, ok, err := cgroupV1UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ok {
		t.Fatalf("expected ok=false when limit missing")
	}

	// Now add zero limit -> not ok
	writeFile(t, dir, "sys/fs/cgroup/memory/memory.limit_in_bytes", "0")
	_, ok, err = cgroupV1UsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ok {
		t.Fatalf("expected ok=false for zero limit")
	}
}

// --- /proc/meminfo fallback ---

func TestHostMeminfo_UsesMemAvailableWhenPresent(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	// MemTotal and MemAvailable are in kB
	meminfo := strings.Join([]string{
		"MemTotal:       1000000 kB",
		"MemAvailable:    250000 kB",
		"Buffers:          10000 kB",
		"Cached:           20000 kB",
		"MemFree:          50000 kB",
	}, "\n")
	writeFile(t, dir, "proc/meminfo", meminfo)

	frac, err := hostMeminfoUsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	// used = total - available = 1000000 - 250000 = 750000 => 0.75
	if got, want := frac, 0.75; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestHostMeminfo_FallbackWithoutMemAvailable(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	meminfo := strings.Join([]string{
		"MemTotal:  1000000 kB",
		"MemFree:     100000 kB",
		"Buffers:      50000 kB",
		"Cached:      150000 kB",
	}, "\n")
	writeFile(t, dir, "proc/meminfo", meminfo)

	frac, err := hostMeminfoUsedFraction()
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	// approxAvailable = 100000 + 50000 + 150000 = 300000
	// used = 1000000 - 300000 = 700000 => 0.7
	if got, want := frac, 0.7; got != want {
		t.Fatalf("frac=%v want=%v", got, want)
	}
}

func TestHostMeminfo_Errors(t *testing.T) {
	dir := t.TempDir()
	restore := saveAndRedirectPaths(t, dir)
	defer restore()

	// Missing file
	if _, err := hostMeminfoUsedFraction(); err == nil {
		t.Fatalf("expected error when /proc/meminfo missing")
	}

	// Present but missing MemTotal
	writeFile(t, dir, "proc/meminfo", "MemFree: 1 kB\n")
	if _, err := hostMeminfoUsedFraction(); err == nil {
		t.Fatalf("expected error when MemTotal missing")
	}
}

// --- read helpers ---

func TestReadUint64FileIfExists(t *testing.T) {
	dir := t.TempDir()

	// Missing -> ok=false, err=nil
	if _, ok, err := readUint64FileIfExists(filepath.Join(dir, "nope")); err != nil || ok {
		t.Fatalf("expected ok=false, err=nil for missing file; got ok=%v err=%v", ok, err)
	}

	// Present & valid
	p := writeFile(t, dir, "n.txt", "123\n")
	v, ok, err := readUint64FileIfExists(p)
	if err != nil || !ok || v != 123 {
		t.Fatalf("got v=%d ok=%v err=%v; want 123,true,nil", v, ok, err)
	}

	// Present & invalid -> ok=false, err=nil
	p = writeFile(t, dir, "bad.txt", "not-a-number")
	if _, ok, err := readUint64FileIfExists(p); err != nil || ok {
		t.Fatalf("expected ok=false, err=nil for invalid number; got ok=%v err=%v", ok, err)
	}
}

func TestReadStringFileIfExists(t *testing.T) {
	dir := t.TempDir()

	if _, ok, err := readStringFileIfExists(filepath.Join(dir, "nope")); err != nil || ok {
		t.Fatalf("expected ok=false, err=nil for missing file; got ok=%v err=%v", ok, err)
	}

	p := writeFile(t, dir, "s.txt", " hello \n")
	s, ok, err := readStringFileIfExists(p)
	if err != nil || !ok || strings.TrimSpace(s) != "hello" {
		t.Fatalf("got s=%q ok=%v err=%v; want 'hello',true,nil", s, ok, err)
	}
}

func TestReadKeyValueFile(t *testing.T) {
	dir := t.TempDir()

	if _, err := readKeyValueFile(filepath.Join(dir, "nope")); err == nil {
		t.Fatalf("expected error for missing file")
	}

	// memory.stat and /proc/meminfo line formats, plus lines to skip.
	p := writeFile(t, dir, "kv", strings.Join([]string{
		"inactive_file 300",
		"total_inactive_file 900",
		"MemTotal:       16384 kB",
		"HugePages_Total:    0",
		"bad notanumber",
		"lonely",
		"",
	}, "\n"))
	got, err := readKeyValueFile(p)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	want := map[string]uint64{
		"inactive_file":       300,
		"total_inactive_file": 900,
		"MemTotal":            16384,
		"HugePages_Total":     0,
	}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for k, v := range want {
		if gv, ok := got[k]; !ok || gv != v {
			t.Fatalf("key %q: got %v (present=%v) want %v", k, gv, ok, v)
		}
	}
}

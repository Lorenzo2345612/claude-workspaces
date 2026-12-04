package main

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// Machine-wide CPU, memory and disk use for the app's on-screen meter (the overlay in the top
// right corner). Under WSL these are the VM's numbers: what Linux sees, not Windows.

type sysStats struct {
	OK        bool    `json:"ok"`
	CPU       float64 `json:"cpu"` // percent of all cores since the previous call
	Cores     int     `json:"cores"`
	MemUsed   uint64  `json:"memUsed"` // bytes, MemTotal - MemAvailable
	MemTotal  uint64  `json:"memTotal"`
	SwapUsed  uint64  `json:"swapUsed"`
	DiskUsed  uint64  `json:"diskUsed"` // bytes on /, as df counts them
	DiskTotal uint64  `json:"diskTotal"`
	Load      string  `json:"load"`
}

// The CPU percentage is a difference between two /proc/stat samples; the previous one is kept
// here, so the first call after start reports 0.
var cpuPrev struct {
	sync.Mutex
	idle, total uint64
}

func readSysStats() sysStats {
	var s sysStats
	idle, total, cores, ok := readCPUTimes()
	if !ok {
		return s // not Linux: no /proc
	}
	s.OK = true
	s.Cores = cores
	cpuPrev.Lock()
	if cpuPrev.total > 0 && total > cpuPrev.total {
		dt, di := total-cpuPrev.total, idle-cpuPrev.idle
		s.CPU = 100 * float64(dt-di) / float64(dt)
	}
	cpuPrev.idle, cpuPrev.total = idle, total
	cpuPrev.Unlock()

	mem := readMeminfo()
	s.MemTotal = mem["MemTotal"]
	if avail := mem["MemAvailable"]; avail <= s.MemTotal {
		s.MemUsed = s.MemTotal - avail
	}
	if free := mem["SwapFree"]; free <= mem["SwapTotal"] {
		s.SwapUsed = mem["SwapTotal"] - free
	}

	var fs syscall.Statfs_t
	if syscall.Statfs("/", &fs) == nil {
		bs := uint64(fs.Bsize)
		s.DiskTotal = uint64(fs.Blocks) * bs
		// Used like df: blocks taken, not counting the ones reserved for root as free.
		s.DiskUsed = (uint64(fs.Blocks) - uint64(fs.Bfree)) * bs
	}

	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(b)); len(f) >= 3 {
			s.Load = strings.Join(f[:3], " ")
		}
	}
	return s
}

// readCPUTimes returns the aggregated idle (idle + iowait) and total jiffies of /proc/stat, and
// how many cpuN lines it has.
func readCPUTimes() (idle, total uint64, cores int, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0, 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "cpu") {
			break // the cpu lines come first
		}
		if line[3] != ' ' {
			cores++
			continue
		}
		for i, v := range strings.Fields(line)[1:] {
			n, _ := strconv.ParseUint(v, 10, 64)
			if i >= 8 {
				break // guest and guest_nice are already inside user and nice
			}
			total += n
			if i == 3 || i == 4 {
				idle += n
			}
		}
		ok = true
	}
	return idle, total, cores, ok
}

// readMeminfo returns /proc/meminfo in bytes.
func readMeminfo() map[string]uint64 {
	m := map[string]uint64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, found := strings.Cut(sc.Text(), ":")
		if !found {
			continue
		}
		fields := strings.Fields(v)
		if len(fields) == 0 {
			continue
		}
		n, _ := strconv.ParseUint(fields[0], 10, 64)
		m[k] = n * 1024
	}
	return m
}

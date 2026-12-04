package main

import (
	"runtime"
	"testing"
)

func TestReadSysStats(t *testing.T) {
	if runtime.GOOS != "linux" {
		if readSysStats().OK {
			t.Fatal("ok without /proc")
		}
		return
	}
	readSysStats() // first sample: CPU has nothing to compare with yet
	for i := 0; i < 2e7; i++ {
		_ = i * i
	}
	s := readSysStats()
	if !s.OK || s.Cores < 1 {
		t.Fatalf("no stats: %+v", s)
	}
	if s.CPU < 0 || s.CPU > 100 {
		t.Errorf("cpu out of range: %v", s.CPU)
	}
	if s.MemTotal == 0 || s.MemUsed == 0 || s.MemUsed > s.MemTotal {
		t.Errorf("memory: %d of %d", s.MemUsed, s.MemTotal)
	}
	if s.DiskTotal == 0 || s.DiskUsed > s.DiskTotal {
		t.Errorf("disk: %d of %d", s.DiskUsed, s.DiskTotal)
	}
	if s.Load == "" {
		t.Error("no load average")
	}
}

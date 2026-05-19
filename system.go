package main

// SystemCollector reads CPU utilisation and memory from /proc.
//
// Design: file descriptors for /proc/stat and /proc/meminfo are opened
// once at startup and reused. Each collection is a Seek(0,0) + buffered
// read — ~2 µs total. No subprocess, no external binary.
//
// CPU: delta between consecutive jiffie snapshots gives wall-clock
// utilisation over the collection interval without any floating-point
// accumulation error.

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type SystemCollector struct {
	statF   *os.File
	memF    *os.File
	prevCPU cpuJiffies
	buf     [4096]byte // stack-allocated read scratch; never escapes
}

type cpuJiffies struct {
	user, nice, sys, idle, iowait, irq, softirq uint64
}

func (j cpuJiffies) total() uint64 {
	return j.user + j.nice + j.sys + j.idle + j.iowait + j.irq + j.softirq
}

// busy excludes idle and iowait so we measure active CPU time only.
func (j cpuJiffies) busy() uint64 { return j.total() - j.idle - j.iowait }

func NewSystemCollector() (*SystemCollector, error) {
	statF, err := os.Open("/proc/stat")
	if err != nil {
		return nil, fmt.Errorf("open /proc/stat: %w", err)
	}
	memF, err := os.Open("/proc/meminfo")
	if err != nil {
		statF.Close()
		return nil, fmt.Errorf("open /proc/meminfo: %w", err)
	}
	c := &SystemCollector{statF: statF, memF: memF}
	// Prime the baseline so the first delta is valid.
	c.prevCPU, _ = c.readCPU()
	return c, nil
}

func (c *SystemCollector) Name() string            { return "system" }
func (c *SystemCollector) Interval() time.Duration { return 5 * time.Second }

func (c *SystemCollector) Collect(dst []Sample) []Sample {
	now := time.Now().UnixNano()

	// CPU: rate = Δbusy / Δtotal between this tick and the previous one.
	if cur, err := c.readCPU(); err == nil {
		dt := float64(cur.total() - c.prevCPU.total())
		db := float64(cur.busy() - c.prevCPU.busy())
		if dt > 0 {
			dst = appendSample(dst, "cpu_utilization_pct", (db/dt)*100.0, Gauge, now)
		}
		c.prevCPU = cur
	}

	// Memory.
	if total, avail, err := c.readMem(); err == nil {
		dst = appendSample(dst, "mem_total_bytes", float64(total), Gauge, now)
		dst = appendSample(dst, "mem_available_bytes", float64(avail), Gauge, now)
		if total > 0 {
			dst = appendSample(dst, "mem_used_pct",
				float64(total-avail)/float64(total)*100.0, Gauge, now)
		}
	}

	return dst
}

func (c *SystemCollector) readCPU() (cpuJiffies, error) {
	if _, err := c.statF.Seek(0, 0); err != nil {
		return cpuJiffies{}, err
	}
	sc := bufio.NewScanner(c.statF)
	sc.Buffer(c.buf[:], len(c.buf))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 8 {
			break
		}
		p := func(i int) uint64 { v, _ := strconv.ParseUint(f[i], 10, 64); return v }
		return cpuJiffies{
			user: p(1), nice: p(2), sys: p(3),
			idle: p(4), iowait: p(5), irq: p(6), softirq: p(7),
		}, nil
	}
	return cpuJiffies{}, sc.Err()
}

func (c *SystemCollector) readMem() (total, avail uint64, err error) {
	if _, err = c.memF.Seek(0, 0); err != nil {
		return
	}
	sc := bufio.NewScanner(c.memF)
	sc.Buffer(c.buf[:], len(c.buf))
	found := 0
	for sc.Scan() && found < 2 {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			total = v * 1024 // /proc/meminfo reports kB
			found++
		case "MemAvailable:":
			avail = v * 1024
			found++
		}
	}
	return total, avail, sc.Err()
}

func (c *SystemCollector) Close() error {
	c.statF.Close()
	c.memF.Close()
	return nil
}

package metrics

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// counters is one reading of the host's /proc: totals that two readings
// turn into rates, and levels.
type counters struct {
	cpuBusy, cpuTotal   uint64
	memTotal, memAvail  uint64
	load1               float64
	diskRead, diskWrite uint64               // bytes, whole disks only
	net                 map[string][2]uint64 // rx, tx bytes by interface
}

// procReader reads counters from a proc file system (normally /proc).
type procReader struct{ root string }

func (p procReader) read() (counters, error) {
	var c counters
	stat, err := os.ReadFile(filepath.Join(p.root, "stat"))
	if err != nil {
		return c, err
	}
	if err := parseStat(stat, &c); err != nil {
		return c, err
	}
	if b, err := os.ReadFile(filepath.Join(p.root, "meminfo")); err == nil {
		parseMeminfo(b, &c)
	}
	if b, err := os.ReadFile(filepath.Join(p.root, "loadavg")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			c.load1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	if b, err := os.ReadFile(filepath.Join(p.root, "diskstats")); err == nil {
		parseDiskstats(b, &c, p.root)
	}
	if b, err := os.ReadFile(filepath.Join(p.root, "net", "dev")); err == nil {
		c.net = parseNetDev(b)
	}
	return c, nil
}

func parseStat(b []byte, c *counters) error {
	for line := range bytes.Lines(b) {
		f := strings.Fields(string(line))
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		var vals []uint64
		for _, x := range f[1:] {
			v, _ := strconv.ParseUint(x, 10, 64)
			vals = append(vals, v)
		}
		// user nice system idle iowait irq softirq steal guest guest_nice;
		// guest time is already counted in user and nice.
		for i, v := range vals {
			if i < 8 {
				c.cpuTotal += v
			}
		}
		idle := vals[3]
		if len(vals) > 4 {
			idle += vals[4]
		}
		c.cpuBusy = c.cpuTotal - idle
		return nil
	}
	return errors.New("no cpu line in stat")
}

func parseMeminfo(b []byte, c *counters) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			c.memTotal = v * 1024
		case "MemAvailable:":
			c.memAvail = v * 1024
		}
	}
}

// parseDiskstats sums whole disks (sda, nvme0n1, vda), not their
// partitions or virtual devices, so nothing is counted twice.
func parseDiskstats(b []byte, c *counters, root string) {
	for line := range bytes.Lines(b) {
		f := strings.Fields(string(line))
		if len(f) < 10 {
			continue
		}
		name := f[2]
		if !wholeDisk(name, root) {
			continue
		}
		rd, _ := strconv.ParseUint(f[5], 10, 64)
		wr, _ := strconv.ParseUint(f[9], 10, 64)
		c.diskRead += rd * 512
		c.diskWrite += wr * 512
	}
}

func wholeDisk(name, procRoot string) bool {
	for _, p := range []string{"loop", "ram", "dm-", "zram", "sr", "md"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	// /sys/block lists whole disks; fall back to a name check without it.
	sys := filepath.Join(filepath.Dir(procRoot), "sys", "block")
	if procRoot == "/proc" {
		sys = "/sys/block"
	}
	if _, err := os.Stat(sys); err == nil {
		_, err := os.Stat(filepath.Join(sys, name))
		return err == nil
	}
	last := name[len(name)-1]
	if strings.HasPrefix(name, "nvme") || strings.HasPrefix(name, "mmcblk") {
		return !strings.Contains(name[4:], "p")
	}
	return last < '0' || last > '9'
}

// parseNetDev reads interfaces that reach outside: not loopback, Docker
// bridges or container ends.
func parseNetDev(b []byte) map[string][2]uint64 {
	out := map[string][2]uint64{}
	for line := range bytes.Lines(b) {
		name, rest, ok := strings.Cut(string(line), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "ifb") {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(f[0], 10, 64)
		tx, _ := strconv.ParseUint(f[8], 10, 64)
		out[name] = [2]uint64{rx, tx}
	}
	return out
}

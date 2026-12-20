//go:build linux

package sysstat

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

func readTicks() (ticks, bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return ticks{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return ticks{}, false
	}
	fields := strings.Fields(sc.Text()) // cpu user nice system idle iowait irq softirq steal ...
	if len(fields) < 5 || fields[0] != "cpu" {
		return ticks{}, false
	}
	var t ticks
	for i, s := range fields[1:] {
		if i >= 8 {
			break
		}
		v, _ := strconv.ParseUint(s, 10, 64)
		t.total += v
		if i != 3 && i != 4 { // idle & iowait = menganggur
			t.busy += v
		}
	}
	return t, true
}

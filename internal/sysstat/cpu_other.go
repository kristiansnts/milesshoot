//go:build !linux && !windows && !(darwin && cgo)

package sysstat

func readTicks() (ticks, bool) { return ticks{}, false }

package sysstat

import (
	"runtime"
	"testing"
	"time"
)

func TestPercent(t *testing.T) {
	if p := percent(ticks{10, 100}, ticks{60, 200}); p != 50 {
		t.Fatalf("p=%d", p)
	}
	if p := percent(ticks{10, 100}, ticks{10, 100}); p != -1 {
		t.Fatalf("tanpa selisih harus -1, dapat %d", p)
	}
}

func TestReadTicks(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip()
	}
	a, ok := readTicks()
	if !ok {
		t.Fatal("gagal membaca CPU")
	}
	time.Sleep(300 * time.Millisecond)
	b, _ := readTicks()
	if p := percent(a, b); p < 0 || p > 100 {
		t.Fatalf("persen di luar rentang: %d (a=%+v b=%+v)", p, a, b)
	}
}

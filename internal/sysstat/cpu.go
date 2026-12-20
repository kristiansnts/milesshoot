// Package sysstat membaca kondisi mesin (persen CPU terpakai) untuk ditampilkan di UI.
package sysstat

import (
	"sync"
	"time"
)

// ticks: waktu CPU kumulatif seluruh core sejak boot (satuan bebas, cuma dipakai selisihnya).
type ticks struct{ busy, total uint64 }

var (
	once sync.Once
	mu   sync.Mutex
	pct  = -1
)

// Start mulai mengukur CPU di latar tiap `every`. Aman dipanggil berkali-kali.
func Start(every time.Duration) {
	once.Do(func() {
		go func() {
			prev, ok := readTicks()
			for range time.Tick(every) {
				cur, ok2 := readTicks()
				if ok && ok2 {
					set(percent(prev, cur))
				}
				prev, ok = cur, ok2
			}
		}()
	})
}

// CPUPercent: persen CPU seluruh sistem terpakai (0–100) pada pengukuran terakhir; -1 = belum/tidak tersedia.
func CPUPercent() int {
	mu.Lock()
	defer mu.Unlock()
	return pct
}

func set(v int) {
	mu.Lock()
	pct = v
	mu.Unlock()
}

func percent(a, b ticks) int {
	if b.total <= a.total || b.busy < a.busy {
		return -1
	}
	p := int((b.busy - a.busy) * 100 / (b.total - a.total))
	if p > 100 {
		p = 100
	}
	return p
}

package core

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// Counts() dijaga bertahap; harus selalu sama dengan hitungan manual atas semua record.
func TestCountsIncremental(t *testing.T) {
	dir := t.TempDir()
	s := LoadStore(dir)
	s.Add(&Record{MD5: "a", Path: "/a", Status: "pending"})
	s.Add(&Record{MD5: "b", Path: "/b", Status: "pending"})
	s.Add(&Record{MD5: "c", Path: "/c", Status: "failed"})
	s.Update("a", func(r *Record) { r.Status = "uploading" })
	s.Update("a", func(r *Record) { r.Status = "done" })
	s.Add(&Record{MD5: "b", Path: "/b", Status: "duplicate"}) // timpa record lama
	s.Remove("c")

	want := Counts{Total: 2, Done: 1, Duplicate: 1}
	if got := s.Counts(); got != want {
		t.Fatalf("counts=%+v want %+v", got, want)
	}

	s.Add(&Record{MD5: "d", Path: "/d", Status: "uploading"})
	s.Flush()
	got := LoadStore(dir).Counts() // "uploading" yang tersimpan kembali jadi pending saat dimuat
	if want := (Counts{Total: 3, Done: 1, Duplicate: 1, Pending: 1}); got != want {
		t.Fatalf("setelah muat ulang counts=%+v want %+v", got, want)
	}
}

// Tombol "Coba lagi yang gagal" dulu membuat aplikasi macet (Update di dalam ForEach).
func TestRetryFailedNoDeadlock(t *testing.T) {
	s := LoadStore(t.TempDir())
	s.Add(&Record{MD5: "a", Path: "/a", Status: "failed", Attempts: 3})
	q := &UploadQueue{store: s, emit: NopEmitter{}, trigger: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { q.RetryFailed(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RetryFailed macet")
	}
	if r := s.Get("a"); r.Status != "pending" || r.Attempts != 0 {
		t.Fatalf("record=%+v", r)
	}
}

type countEmitter struct {
	mu      sync.Mutex
	changes int
}

func (c *countEmitter) Emit(ev string, _ any) {
	if ev == "change" {
		c.mu.Lock()
		c.changes++
		c.mu.Unlock()
	}
}
func (c *countEmitter) Log(string, string) {}
func (c *countEmitter) n() int             { c.mu.Lock(); defer c.mu.Unlock(); return c.changes }

// Ratusan perubahan beruntun = sedikit event "change", dan perubahan terakhir tetap terkirim.
func TestChangeCoalesced(t *testing.T) {
	em := &countEmitter{}
	q := &UploadQueue{emit: em}
	for i := 0; i < 500; i++ {
		q.changed()
	}
	if em.n() != 1 {
		t.Fatalf("event pertama harus langsung terkirim, dapat %d", em.n())
	}
	time.Sleep(changeEvery + 200*time.Millisecond)
	if em.n() != 2 {
		t.Fatalf("sisa perubahan harus terkirim satu kali di ujung jeda, dapat %d", em.n())
	}
}

type lineEmitter struct{ lines []string }

func (l *lineEmitter) Emit(string, any)      {}
func (l *lineEmitter) Log(level, msg string) { l.lines = append(l.lines, level) }

// Log hanya menyimpan Terunggah/peringatan/error; "info" cuma lolos saat mode debug.
func TestLogFilter(t *testing.T) {
	debug := false
	le := &lineEmitter{}
	me := NewMultiEmitter(le)
	me.Allow = func(level string) bool { return level != "info" || debug }
	for _, lv := range []string{"info", "ok", "warn", "error"} {
		me.Log(lv, "x")
	}
	debug = true
	me.Log("info", "x")
	if got := strings.Join(le.lines, ","); got != "ok,warn,error,info" {
		t.Fatalf("lolos=%s", got)
	}
}

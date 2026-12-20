package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreMigratesJSON(t *testing.T) {
	dir := t.TempDir()
	old := []*Record{
		{MD5: "a", Path: "/w/a.jpg", Name: "a.jpg", Status: "done", DoneAt: 5, RemoteID: "r1"},
		{MD5: "b", Path: "/w/b.jpg", Name: "b.jpg", Status: "uploading"},
		{MD5: "c", Path: "/w/c.jpg", Name: "c.jpg", Status: "failed", Error: "x"},
	}
	b, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(dir, "riwayat.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	s := LoadStore(dir)
	if _, err := os.Stat(filepath.Join(dir, "riwayat.json.bak")); err != nil {
		t.Fatal("riwayat.json harus disimpan sebagai .bak")
	}
	if _, err := os.Stat(filepath.Join(dir, "riwayat.json")); !os.IsNotExist(err) {
		t.Fatal("riwayat.json lama harus sudah dipindah")
	}
	if r := s.Get("a"); r == nil || r.RemoteID != "r1" || r.Status != "done" {
		t.Fatalf("a=%+v", r)
	}
	if r := s.Get("b"); r == nil || r.Status != "pending" {
		t.Fatalf("uploading harus kembali pending, b=%+v", r)
	}
	if want := (Counts{Total: 3, Done: 1, Pending: 1, Failed: 1}); s.Counts() != want {
		t.Fatalf("counts=%+v", s.Counts())
	}
	// Buka ulang: tidak memigrasi lagi, data tetap.
	s.Flush()
	s2 := LoadStore(dir)
	if !s2.Has("a") || !s2.KnownPath("/w/c.jpg") || s2.Counts().Total != 3 {
		t.Fatalf("setelah buka ulang: counts=%+v", s2.Counts())
	}
}

func TestStoreActiveAndCold(t *testing.T) {
	dir := t.TempDir()
	s := LoadStore(dir)
	s.Add(&Record{MD5: "a", Path: "/w/a.jpg", Status: "pending"})
	if len(activeMD5s(s)) != 1 {
		t.Fatal("pending harus ada di memori")
	}
	s.Update("a", func(r *Record) { r.Status = "done"; r.Path = "/w/Sudah upload/a.jpg"; r.DoneAt = 10 })
	if len(activeMD5s(s)) != 0 {
		t.Fatal("done harus keluar dari memori")
	}
	if s.KnownPath("/w/a.jpg") {
		t.Fatal("path lama harus dilepas setelah file dipindah")
	}
	if !s.KnownPath("/w/Sudah upload/a.jpg") || !s.Has("a") {
		t.Fatal("record done harus tetap dikenali dari database")
	}
	// Record selesai bisa diaktifkan lagi (mis. coba ulang) dan kembali ke memori.
	s.Update("a", func(r *Record) { r.Status = "pending" })
	if len(activeMD5s(s)) != 1 {
		t.Fatal("pending lagi harus kembali ke memori")
	}
	s.Update("a", func(r *Record) { r.Status = "done"; r.DoneAt = 20 })
	s.Add(&Record{MD5: "b", Path: "/w/Sudah upload/b.jpg", Status: "done", DoneAt: 30})
	s.Add(&Record{MD5: "c", Path: "/lain/c.jpg", Status: "done", DoneAt: 5})

	if got := s.RecentDone(2); len(got) != 2 || got[0].MD5 != "b" || got[1].MD5 != "a" {
		t.Fatalf("RecentDone=%+v", got)
	}
	if got := s.StatusUnder("/w"); got["done"] != 2 || len(got) != 1 {
		t.Fatalf("StatusUnder=%v", got)
	}
	if !s.Remove("c") || s.Has("c") || s.Counts().Total != 2 {
		t.Fatalf("Remove gagal, counts=%+v", s.Counts())
	}
	if n := len(s.All()); n != 2 {
		t.Fatalf("All=%d", n)
	}
}

// Folder "/w" tidak boleh ikut menghitung "/w2" (awalan nama sama).
func TestStatusUnderPrefix(t *testing.T) {
	s := LoadStore(t.TempDir())
	s.Add(&Record{MD5: "a", Path: filepath.Join("/w", "a.jpg"), Status: "done"})
	s.Add(&Record{MD5: "b", Path: filepath.Join("/w2", "b.jpg"), Status: "done"})
	s.Add(&Record{MD5: "c", Path: filepath.Join("/w", "sub", "c.jpg"), Status: "pending"})
	got := s.StatusUnder("/w/")
	if got["done"] != 1 || got["pending"] != 1 {
		t.Fatalf("StatusUnder=%v", got)
	}
}

func activeMD5s(s *Store) []string {
	var out []string
	s.ForEachActive(func(r *Record) { out = append(out, r.MD5) })
	return out
}

// Cadangan riwayat.json.bak: disimpan 7 hari sejak migrasi, lalu dihapus saat aplikasi dibuka.
func TestStoreBackupExpires(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "riwayat.json")
	if err := os.WriteFile(old, []byte(`[{"md5":"a","path":"/w/a.jpg","status":"done"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	// riwayat.json lama yang terakhir ditulis sebulan lalu tidak boleh langsung terhapus.
	month := time.Now().Add(-30 * 24 * time.Hour)
	os.Chtimes(old, month, month)
	LoadStore(dir).Close()
	bak := old + ".bak"
	if _, err := os.Stat(bak); err != nil {
		t.Fatal("cadangan harus ada tepat setelah migrasi")
	}
	LoadStore(dir).Close()
	if _, err := os.Stat(bak); err != nil {
		t.Fatal("cadangan belum 7 hari, harus tetap ada")
	}
	eight := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(bak, eight, eight)
	LoadStore(dir).Close()
	if _, err := os.Stat(bak); !os.IsNotExist(err) {
		t.Fatal("cadangan lewat 7 hari harus terhapus")
	}
}

func TestStorePrune(t *testing.T) {
	s := LoadStore(t.TempDir())
	day := int64(24 * 60 * 60 * 1000)
	now := nowMs()
	s.Add(&Record{MD5: "old", Path: "/a/old.jpg", Status: "done", DoneAt: now - 100*day})
	s.Add(&Record{MD5: "olddup", Path: "/a/dup.jpg", Status: "duplicate", DoneAt: now - 100*day})
	s.Add(&Record{MD5: "keep", Path: "/w/masih-ada.jpg", Status: "done", DoneAt: now - 100*day})
	s.Add(&Record{MD5: "new", Path: "/a/new.jpg", Status: "done", DoneAt: now - day})
	s.Add(&Record{MD5: "wait", Path: "/a/wait.jpg", Status: "pending"})
	s.Add(&Record{MD5: "fail", Path: "/a/fail.jpg", Status: "failed", DoneAt: 1})
	for i := 0; i < 3000; i++ { // isi supaya VACUUM terlihat mengecilkan file
		s.Add(&Record{MD5: fmt.Sprintf("bulk%d", i), Path: fmt.Sprintf("/a/bulk%d.jpg", i), Status: "done", DoneAt: now - 200*day, Error: strings.Repeat("x", 300)})
	}
	s.Flush()
	before := s.DiskBytes()

	keep := func(p string) bool { return p == "/w/masih-ada.jpg" }
	n, err := s.Prune(now-90*day, keep)
	if err != nil || n != 3002 {
		t.Fatalf("Prune 90 hari: n=%d err=%v", n, err)
	}
	for _, m := range []string{"keep", "new", "wait", "fail"} {
		if !s.Has(m) {
			t.Fatalf("%s tidak boleh terhapus", m)
		}
	}
	if s.Has("old") || s.Has("olddup") {
		t.Fatal("riwayat lama harus terhapus")
	}
	if after := s.DiskBytes(); after >= before {
		t.Fatalf("file harus mengecil setelah dipadatkan: %d → %d", before, after)
	}
	n, _ = s.Prune(0, keep) // "Semua": yang masih di folder pantau tetap aman
	if n != 1 || !s.Has("keep") || s.Has("new") {
		t.Fatalf("Prune semua: n=%d", n)
	}
	if want := (Counts{Total: 3, Done: 1, Pending: 1, Failed: 1}); s.Counts() != want {
		t.Fatalf("counts=%+v", s.Counts())
	}
}

package core

import (
	"path/filepath"
	"testing"
)

// Antrean dari folder sumber lama tidak pernah diambil nextJob (inCurrent=false), jadi tidak
// boleh terhitung sebagai "antre" seolah-olah akan diunggah, dan harus bisa dikosongkan.
func TestStaleQueueFromOldFolder(t *testing.T) {
	dataDir := t.TempDir()
	cur := filepath.Join(t.TempDir(), "eventBaru")
	old := filepath.Join(t.TempDir(), "eventLama")

	eng, err := NewEngine(dataDir, NopEmitter{})
	if err != nil {
		t.Fatal(err)
	}
	eng.Cfg.Set(func(s *Settings) { s.WatchFolder = cur })

	eng.Store.Add(&Record{MD5: "a", Path: filepath.Join(cur, "a.jpg"), Status: "pending"})
	eng.Store.Add(&Record{MD5: "b", Path: filepath.Join(old, "b.jpg"), Status: "pending"})
	eng.Store.Add(&Record{MD5: "c", Path: filepath.Join(old, "c.jpg"), Status: "failed"})
	eng.Store.Add(&Record{MD5: "d", Path: filepath.Join(old, "d.jpg"), Status: "pending", Requeue: true})
	eng.Store.Add(&Record{MD5: "e", Path: filepath.Join(old, "e.jpg"), Status: "done"})

	if got := eng.Status().Stale; got != (StaleCounts{Pending: 1, Failed: 1}) {
		t.Fatalf("stale: mau {Pending:1 Failed:1}, dapat %+v", got)
	}

	if n := eng.ClearStaleQueue(); n != 2 {
		t.Fatalf("ClearStaleQueue: mau 2 dihapus, dapat %d", n)
	}
	c := eng.Store.Counts()
	if c.Pending != 2 || c.Failed != 0 || c.Done != 1 {
		t.Fatalf("setelah dikosongkan: mau pending=2 failed=0 done=1, dapat %+v", c)
	}
	if eng.Store.Has("b") || eng.Store.Has("c") {
		t.Fatal("record folder lama harus terhapus supaya dipindai ulang bila foldernya dipilih lagi")
	}
	if got := eng.Status().Stale; got != (StaleCounts{}) {
		t.Fatalf("stale setelah dikosongkan harus nol, dapat %+v", got)
	}
}

// Folder pantau yang masih dipilih tapi sudah dihapus dari disk: file-nya tidak akan pernah
// ada lagi (run() mengembalikannya ke pending tiap 30 detik selamanya), jadi ikut dianggap lama.
func TestStaleQueueFromDeletedWatchFolder(t *testing.T) {
	dataDir := t.TempDir()
	alive := t.TempDir()
	gone := filepath.Join(t.TempDir(), "sudahDihapus")

	eng, err := NewEngine(dataDir, NopEmitter{})
	if err != nil {
		t.Fatal(err)
	}
	eng.Cfg.Set(func(s *Settings) { s.WatchFolder = gone; s.WatchFolders = []string{alive} })

	eng.Store.Add(&Record{MD5: "a", Path: filepath.Join(alive, "a.jpg"), Status: "pending"})
	eng.Store.Add(&Record{MD5: "b", Path: filepath.Join(gone, "b.jpg"), Status: "pending"})
	eng.Store.Add(&Record{MD5: "c", Path: filepath.Join(gone, "sub", "c.jpg"), Status: "failed"})

	if got := eng.Status().Stale; got != (StaleCounts{Pending: 1, Failed: 1}) {
		t.Fatalf("stale: mau {Pending:1 Failed:1}, dapat %+v", got)
	}
	if n := eng.ClearStaleQueue(); n != 2 {
		t.Fatalf("ClearStaleQueue: mau 2 dihapus, dapat %d", n)
	}
	if c := eng.Store.Counts(); c.Pending != 1 || c.Failed != 0 {
		t.Fatalf("setelah dikosongkan: mau pending=1 failed=0, dapat %+v", c)
	}
}

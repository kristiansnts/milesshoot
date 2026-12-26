package core

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"milesshoot/internal/fotoyu"
	"milesshoot/internal/sysstat"
)

// Engine merangkai seluruh core: config, store, scanner, queue, client FotoYu, processor.
// Tidak bergantung pada Wails/HTTP — UI apa pun (desktop IPC atau server HP) memakainya lewat Emitter.
type Engine struct {
	Cfg     *Config
	Store   *Store
	Proc    *Processor
	Fotoyu  *fotoyu.Client
	Queue   *UploadQueue
	Scanner *Scanner
	Hires   *HiresManager
	Ranking *RankingManager
	emit    *MultiEmitter
}

func NewEngine(dataDir string, emitters ...Emitter) (*Engine, error) {
	cfg, err := LoadConfig(dataDir)
	if err != nil {
		return nil, err
	}
	store, err := OpenStore(dataDir)
	if err != nil {
		return nil, err
	}
	proc := NewProcessor(dataDir)
	// Thumbnail per foto dulu disimpan di <dataDir>/thumbnails tapi tidak pernah ditampilkan;
	// sisa folder lama dibersihkan di latar (bisa puluhan ribu file).
	go func() { _ = os.RemoveAll(filepath.Join(dataDir, "thumbnails")) }()
	fy := fotoyu.New(dataDir)
	me := NewMultiEmitter(emitters...)
	// Log hanya menyimpan hasil (Terunggah), peringatan & error; catatan "info" cuma saat mode debug.
	me.Allow = func(level string) bool { return level != "info" || cfg.Get().Debug }

	uploaders := map[string]Uploader{
		"local":  LocalUploader{},
		"fotoyu": NewFotoyuUploader(fy),
	}
	q := NewQueue(cfg, store, proc, uploaders, me, fy.ActiveUsername)
	sc := NewScanner(ScannerOpts{
		Config:    cfg,
		IsKnown:   q.isKnownPath,
		OnReady:   q.AddFile,
		SkipDir:   func(d string) bool { return InArchive(cfg.Get(), d) },
		IntervalS: func() int { return cfg.Get().ScanIntervalSec },
	})

	e := &Engine{Cfg: cfg, Store: store, Proc: proc, Fotoyu: fy, Queue: q, Scanner: sc, emit: me}
	e.Hires = NewHiresManager(cfg, store, fy, me)
	e.Ranking = NewRankingManager(dataDir, fy, me)
	return e, nil
}

// AddEmitter menyambungkan tujuan event baru (mis. HP yang mulai memantau).
func (e *Engine) AddEmitter(em Emitter) { e.emit.Add(em) }

// Log meneruskan catatan dari komponen luar core (mis. server FTP) ke semua UI.
func (e *Engine) Log(level, msg string) { e.emit.Log(level, msg) }

func (e *Engine) Start() {
	sysstat.Start(2 * time.Second)
	e.Queue.Start()
	e.Scanner.Start()
	e.Hires.StartAutoLoop()
	e.emit.Emit("status", e.Status())
}

func (e *Engine) Stop() {
	e.Scanner.Stop()
	e.Queue.Stop()
	e.Hires.StopAutoLoop()
	e.Store.Flush()
}

// Status: ringkasan lengkap untuk UI (desktop & HP memakai bentuk yang sama).
type Status struct {
	App         string             `json:"app"`
	Paused      bool               `json:"paused"`
	PauseReason string             `json:"pauseReason"`
	PauseMsg    string             `json:"pauseMsg"`
	Counts      Counts             `json:"counts"`
	Scan        ScanSummary        `json:"scan"`
	Account     fotoyu.SessionInfo `json:"account"`
	PerMinute   int                `json:"perMinute"`
	Destination string             `json:"destination"`
	Event       Event              `json:"event"`
	Performance string             `json:"performance"`
	Speed       Speed              `json:"speed"`
	Folders     []FolderStat       `json:"folders"` // progres per folder sumber (cuma berarti saat >1 folder aktif)
	CPU         int                `json:"cpu"`     // persen CPU seluruh sistem terpakai; -1 = belum terukur
	Stale       StaleCounts        `json:"stale"`   // bagian dari Counts yang tertinggal dari folder sumber lama
}

// StaleCounts: record pending/gagal dari folder sumber yang tidak lagi dipantau (tidak akan diunggah).
type StaleCounts struct {
	Pending int `json:"pending"`
	Failed  int `json:"failed"`
}

func (e *Engine) staleCounts(cfg Settings) StaleCounts {
	var sc StaleCounts
	missing := missingRoots(cfg)
	e.Store.ForEachActive(func(r *Record) {
		if !e.Queue.isStale(r, cfg, missing) {
			return
		}
		if r.Status == "pending" {
			sc.Pending++
		} else {
			sc.Failed++
		}
	})
	return sc
}

func (e *Engine) Status() Status {
	cfg := e.Cfg.Get()
	paused, reason, msg := e.Queue.Paused()
	counts := e.Store.Counts()
	stale := e.staleCounts(cfg)
	return Status{
		App:         "milesshoot",
		Paused:      paused,
		PauseReason: reason,
		PauseMsg:    msg,
		Counts:      counts,
		Scan:        e.Scanner.SummarySnapshot(),
		Account:     e.Fotoyu.Session(),
		PerMinute:   e.Queue.SpeedPerMinute(),
		Destination: cfg.Destination,
		Event:       cfg.Event,
		Performance: cfg.Performance,
		Speed:       e.Queue.Speed(counts.Pending + counts.Uploading - stale.Pending),
		Folders:     e.Queue.FolderProgress(),
		CPU:         sysstat.CPUPercent(),
		Stale:       stale,
	}
}

// BroadcastStatus dipanggil berkala / setelah perubahan untuk mendorong status ke semua UI.
func (e *Engine) BroadcastStatus() { e.emit.Emit("status", e.Status()) }

// ClearStaleQueue menghapus antrean dari folder sumber lama (lihat StaleCounts). Record-nya
// dihapus, bukan ditandai, supaya file itu dipindai ulang bila foldernya dipilih lagi.
func (e *Engine) ClearStaleQueue() int {
	cfg := e.Cfg.Get()
	missing := missingRoots(cfg)
	n, err := e.Store.RemoveActive(func(r *Record) bool { return e.Queue.isStale(r, cfg, missing) })
	if err != nil {
		e.Log("error", fmt.Sprintf("Gagal mengosongkan antrean folder lama: %v", err))
		return 0
	}
	if n > 0 {
		e.Log("ok", fmt.Sprintf("Antrean folder lama dikosongkan: %d foto", n))
		e.emit.Emit("change", nil)
	}
	return n
}

// HistoryInfo: ringkasan riwayat untuk Pengaturan → Riwayat.
type HistoryInfo struct {
	Total    int   `json:"total"`    // semua record
	Finished int   `json:"finished"` // selesai + dobel (yang bisa dihapus)
	Bytes    int64 `json:"bytes"`    // ukuran riwayat.db di disk
}

func (e *Engine) HistoryInfo() HistoryInfo {
	c := e.Store.Counts()
	return HistoryInfo{Total: c.Total, Finished: c.Done + c.Duplicate, Bytes: e.Store.DiskBytes()}
}

// PruneHistory menghapus riwayat foto yang sudah selesai/dobel lebih dari `days` hari
// (0 = semua). Record yang file aslinya masih ada di folder pantau (di luar "Sudah upload")
// dipertahankan, supaya file itu tidak dianggap baru lalu diolah & dikirim ulang.
func (e *Engine) PruneHistory(days int) (int, error) {
	if days < 0 {
		return 0, fmt.Errorf("jumlah hari tidak valid: %d", days)
	}
	var before int64
	if days > 0 {
		before = time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	}
	cfg := e.Cfg.Get()
	keep := func(p string) bool {
		return RootFor(cfg, p) != "" && !InArchive(cfg, p) && fileExists(p)
	}
	n, err := e.Store.Prune(before, keep)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		e.Log("ok", fmt.Sprintf("Riwayat dihapus: %d foto", n))
		e.emit.Emit("change", nil)
	}
	return n, nil
}

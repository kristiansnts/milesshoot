package core

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Record: catatan satu foto/video. Kunci = MD5 isi file, jadi file yang sama tak pernah naik dua kali.
// Disimpan di SQLite (riwayat.db); dulu riwayat.json.
type Record struct {
	MD5         string `json:"md5"`
	Path        string `json:"path"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	Kind        string `json:"kind"` // photo|video
	MTime       int64  `json:"mtime"`
	Status      string `json:"status"` // pending|uploading|done|failed|duplicate
	Stage       string `json:"stage,omitempty"`
	Attempts    int    `json:"attempts"`
	LocalTries  int    `json:"localTries,omitempty"`
	Error       string `json:"error,omitempty"`
	Event       string `json:"event,omitempty"`
	Destination string `json:"destination,omitempty"`
	Account     string `json:"account,omitempty"`
	Tree        string `json:"tree,omitempty"`
	Rule        string `json:"rule,omitempty"`
	Dup         string `json:"dup,omitempty"` // own|other|recycle
	RemoteID    string `json:"remoteId,omitempty"`
	Price       int    `json:"price,omitempty"`
	BytesOut    int64  `json:"bytesOut,omitempty"`
	Thumb       bool   `json:"thumb,omitempty"`
	OriOK       bool   `json:"oriOk,omitempty"`
	Requeue     bool   `json:"requeue,omitempty"`
	AddedAt     int64  `json:"addedAt"`
	DoneAt      int64  `json:"doneAt,omitempty"`
	NextAttempt int64  `json:"nextAttemptAt"`
}

// Store: riwayat semua foto di SQLite (<dataDir>/riwayat.db). Foto yang masih "aktif"
// (pending/uploading/failed) juga disimpan di memori supaya antrean bisa dipilih tanpa
// menyentuh disk; foto yang sudah selesai/dobel hanya ada di database, jadi memori tidak
// ikut membengkak seiring bertambahnya event. Setiap perubahan langsung ditulis per baris —
// tidak ada lagi penulisan ulang seluruh riwayat.
type Store struct {
	mu         sync.RWMutex
	db         *sql.DB
	file       string
	active     map[string]*Record // md5 -> record aktif
	activePath map[string]string  // path -> md5, khusus record aktif
	counts     Counts             // dijaga bertahap di Add/Update/Remove
}

const storeSchemaVersion = 1

func isActive(status string) bool {
	return status == "pending" || status == "uploading" || status == "failed"
}

// OpenStore membuka (atau membuat) riwayat.db. Pada pembukaan pertama, isi riwayat.json lama
// dipindahkan ke database dan file lama disimpan sebagai riwayat.json.bak.
func OpenStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.ToSlash(filepath.Join(dataDir, "riwayat.db")) +
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, file: filepath.Join(dataDir, "riwayat.db"), active: map[string]*Record{}, activePath: map[string]string{}}
	if err := s.init(dataDir); err != nil {
		db.Close()
		return nil, fmt.Errorf("riwayat.db: %w", err)
	}
	return s, nil
}

func (s *Store) init(dataDir string) error {
	var ver int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil {
		return err
	}
	if ver > storeSchemaVersion {
		return fmt.Errorf("dibuat oleh versi aplikasi yang lebih baru (skema %d)", ver)
	}
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS records (
			md5     TEXT PRIMARY KEY,
			path    TEXT NOT NULL,
			status  TEXT NOT NULL,
			done_at INTEGER NOT NULL DEFAULT 0,
			data    TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS records_path ON records(path);
		CREATE INDEX IF NOT EXISTS records_status_path ON records(status, path);
		CREATE INDEX IF NOT EXISTS records_done ON records(done_at) WHERE status = 'done';
		PRAGMA user_version = 1;`); err != nil {
		return err
	}
	if ver == 0 {
		if err := s.migrateJSON(dataDir); err != nil {
			return err
		}
	}
	dropOldBackup(dataDir)

	// Muat record aktif ke memori; "uploading" = aplikasi mati saat proses → antre lagi.
	rows, err := s.db.Query(`SELECT data FROM records WHERE status IN ('pending','uploading','failed')`)
	if err != nil {
		return err
	}
	var revived []*Record
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			rows.Close()
			return err
		}
		if r.Status == "uploading" {
			r.Status = "pending"
			r.Stage = ""
			revived = append(revived, r)
		}
		s.active[r.MD5] = r
		s.activePath[r.Path] = r.MD5
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range revived {
		if err := s.write(r); err != nil {
			return err
		}
	}

	rows, err = s.db.Query(`SELECT status, COUNT(*) FROM records GROUP BY status`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return err
		}
		s.counts.add(st, n)
	}
	return rows.Err()
}

// migrateJSON memindahkan riwayat.json (format lama) ke database dalam satu transaksi.
func (s *Store) migrateJSON(dataDir string) error {
	old := filepath.Join(dataDir, "riwayat.json")
	b, err := os.ReadFile(old)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var arr []*Record
	if err := json.Unmarshal(b, &arr); err != nil {
		return fmt.Errorf("riwayat.json rusak, tidak dipindahkan: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(upsertSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range arr {
		if r == nil || r.MD5 == "" {
			continue
		}
		if err := execUpsert(stmt, r); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	log.Printf("riwayat: %d record dipindah dari riwayat.json ke riwayat.db", len(arr))
	if err := os.Rename(old, old+".bak"); err != nil {
		return err
	}
	// Waktu file = saat migrasi, jadi masa simpan cadangan dihitung dari sekarang
	// (bukan dari terakhir kali riwayat.json lama ditulis).
	now := time.Now()
	return os.Chtimes(old+".bak", now, now)
}

// backupKeep: lama riwayat.json.bak disimpan setelah migrasi, sebagai jaring pengaman
// kalau perlu kembali ke versi lama. Setelah itu dihapus saat aplikasi dibuka.
const backupKeep = 7 * 24 * time.Hour

func dropOldBackup(dataDir string) {
	bak := filepath.Join(dataDir, "riwayat.json.bak")
	fi, err := os.Stat(bak)
	if err != nil || time.Since(fi.ModTime()) < backupKeep {
		return
	}
	if err := os.Remove(bak); err != nil {
		log.Printf("riwayat: hapus cadangan lama gagal: %v", err)
		return
	}
	log.Printf("riwayat: cadangan riwayat.json.bak (>%v) dihapus", backupKeep)
}

const upsertSQL = `INSERT INTO records (md5, path, status, done_at, data) VALUES (?, ?, ?, ?, ?)
	ON CONFLICT(md5) DO UPDATE SET path = excluded.path, status = excluded.status,
	done_at = excluded.done_at, data = excluded.data`

type execer interface {
	Exec(args ...any) (sql.Result, error)
}

func execUpsert(stmt execer, r *Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = stmt.Exec(r.MD5, r.Path, r.Status, r.DoneAt, string(b))
	return err
}

func (s *Store) write(r *Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(upsertSQL, r.MD5, r.Path, r.Status, r.DoneAt, string(b))
	return err
}

type rowScanner interface{ Scan(dest ...any) error }

func scanRecord(row rowScanner) (*Record, error) {
	var data string
	if err := row.Scan(&data); err != nil {
		return nil, err
	}
	r := &Record{}
	if err := json.Unmarshal([]byte(data), r); err != nil {
		return nil, err
	}
	return r, nil
}

// load: record lengkap (aktif dari memori, lainnya dari database). Pemanggil memegang s.mu.
func (s *Store) load(md5 string) (*Record, bool) {
	if r, ok := s.active[md5]; ok {
		return r, true
	}
	r, err := scanRecord(s.db.QueryRow(`SELECT data FROM records WHERE md5 = ?`, md5))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("riwayat: baca %s gagal: %v", md5, err)
		}
		return nil, false
	}
	return r, true
}

// place menaruh record di memori bila aktif, atau melepasnya bila sudah selesai. Pemanggil memegang s.mu.
func (s *Store) place(r *Record, oldPath string) {
	if p, ok := s.activePath[oldPath]; ok && p == r.MD5 {
		delete(s.activePath, oldPath)
	}
	if isActive(r.Status) {
		s.active[r.MD5] = r
		s.activePath[r.Path] = r.MD5
	} else {
		delete(s.active, r.MD5)
	}
}

func (s *Store) Has(md5 string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.active[md5]; ok {
		return true
	}
	var one int
	return s.db.QueryRow(`SELECT 1 FROM records WHERE md5 = ?`, md5).Scan(&one) == nil
}

func (s *Store) Get(md5 string) *Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r, ok := s.load(md5); ok {
		cp := *r
		return &cp
	}
	return nil
}

func (s *Store) KnownPath(p string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.activePath[p]; ok {
		return true
	}
	var one int
	return s.db.QueryRow(`SELECT 1 FROM records WHERE path = ? LIMIT 1`, p).Scan(&one) == nil
}

func (s *Store) Add(r *Record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	oldPath := ""
	if old, ok := s.load(r.MD5); ok {
		s.counts.add(old.Status, -1)
		oldPath = old.Path
	}
	if err := s.write(r); err != nil {
		log.Printf("riwayat: simpan %s gagal: %v", r.Name, err)
	}
	s.counts.add(r.Status, 1)
	s.place(r, oldPath)
}

// Update menerapkan perubahan sebagian lalu langsung menyimpannya. Bila path berubah (file
// dipindah ke "Sudah upload"), path lama otomatis tidak dikenal lagi, jadi file BARU bernama
// sama tetap terdeteksi.
func (s *Store) Update(md5 string, patch func(*Record)) *Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.load(md5)
	if !ok {
		return nil
	}
	oldPath, oldStatus := r.Path, r.Status
	patch(r)
	if r.Status != oldStatus {
		s.counts.add(oldStatus, -1)
		s.counts.add(r.Status, 1)
	}
	if err := s.write(r); err != nil {
		log.Printf("riwayat: simpan %s gagal: %v", r.Name, err)
	}
	s.place(r, oldPath)
	cp := *r
	return &cp
}

func (s *Store) Remove(md5 string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.load(md5)
	if !ok {
		return false
	}
	if _, err := s.db.Exec(`DELETE FROM records WHERE md5 = ?`, md5); err != nil {
		log.Printf("riwayat: hapus %s gagal: %v", r.Name, err)
		return false
	}
	delete(s.active, md5)
	if s.activePath[r.Path] == md5 {
		delete(s.activePath, r.Path)
	}
	s.counts.add(r.Status, -1)
	return true
}

// RemoveActive menghapus semua record aktif yang cocok dengan match dalam satu transaksi
// (bisa belasan ribu — Remove per baris terlalu lambat). match dinilai di bawah kunci tulis,
// jadi record yang berubah status sejak dihitung tidak ikut terhapus. match tidak boleh
// memanggil method Store lain.
func (s *Store) RemoveActive(match func(*Record) bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var del []*Record
	for _, r := range s.active {
		if match(r) {
			del = append(del, r)
		}
	}
	if len(del) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`DELETE FROM records WHERE md5 = ?`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, r := range del {
		if _, err := stmt.Exec(r.MD5); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	for _, r := range del {
		delete(s.active, r.MD5)
		if s.activePath[r.Path] == r.MD5 {
			delete(s.activePath, r.Path)
		}
		s.counts.add(r.Status, -1)
	}
	return len(del), nil
}

// All mengembalikan salinan SEMUA record (membaca seluruh database — hindari di jalur sering).
func (s *Store) All() []Record {
	var out []Record
	s.ForEach(func(r *Record) { out = append(out, *r) })
	return out
}

// ForEach menjalankan fn untuk tiap record, termasuk riwayat lama di database. Mahal untuk
// riwayat besar: jalur sering (antrean) memakai ForEachActive. fn tidak boleh memanggil
// method Store lain (kunci sedang dipegang).
func (s *Store) ForEach(fn func(*Record)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.active {
		fn(r)
	}
	s.queryEach(`SELECT data FROM records WHERE status NOT IN ('pending','uploading','failed')`, nil, fn)
}

// ForEachActive: hanya record pending/uploading/failed (dari memori, tanpa menyentuh disk).
// fn tidak boleh memanggil method Store lain (kunci sedang dipegang).
func (s *Store) ForEachActive(fn func(*Record)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.active {
		fn(r)
	}
}

// RecentDone: n unggahan selesai terbaru (DoneAt menurun).
func (s *Store) RecentDone(n int) []Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Record
	s.queryEach(`SELECT data FROM records WHERE status = 'done' ORDER BY done_at DESC LIMIT ?`, []any{n},
		func(r *Record) { out = append(out, *r) })
	return out
}

// StatusUnder menghitung record per status yang path-nya berada di bawah folder root.
// Per status satu hitungan rentang di indeks (status, path) — tanpa membaca isi record.
func (s *Store) StatusUnder(root string) map[string]int {
	lo, hi := pathRange(root)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]int{}
	for _, st := range []string{"pending", "uploading", "failed", "done", "duplicate"} {
		var n int
		err := s.db.QueryRow(`SELECT COUNT(*) FROM records WHERE status = ? AND path >= ? AND path < ?`, st, lo, hi).Scan(&n)
		if err != nil {
			log.Printf("riwayat: hitung folder gagal: %v", err)
			continue
		}
		if n > 0 {
			out[st] = n
		}
	}
	return out
}

// PathsUnder menjalankan fn(path, status) untuk tiap record di bawah folder root.
func (s *Store) PathsUnder(root string, fn func(path, status string)) {
	lo, hi := pathRange(root)
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT path, status FROM records WHERE path >= ? AND path < ?`, lo, hi)
	if err != nil {
		log.Printf("riwayat: baca folder gagal: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var p, st string
		if rows.Scan(&p, &st) == nil {
			fn(p, st)
		}
	}
}

// pathRange: rentang string [lo, hi) yang memuat semua path di bawah root (pakai indeks path).
func pathRange(root string) (string, string) {
	root = strings.TrimRight(filepath.Clean(root), string(filepath.Separator))
	sep := string(filepath.Separator)
	return root + sep, root + string(rune(filepath.Separator)+1)
}

// queryEach: pemanggil memegang s.mu.
func (s *Store) queryEach(q string, args []any, fn func(*Record)) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		log.Printf("riwayat: baca gagal: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			log.Printf("riwayat: record rusak dilewati: %v", err)
			continue
		}
		fn(r)
	}
}

type Counts struct {
	Total     int `json:"total"`
	Pending   int `json:"pending"`
	Uploading int `json:"uploading"`
	Done      int `json:"done"`
	Failed    int `json:"failed"`
	Duplicate int `json:"duplicate"`
}

func (s *Store) Counts() Counts {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.counts
}

func (c *Counts) add(status string, d int) {
	c.Total += d
	switch status {
	case "pending":
		c.Pending += d
	case "uploading":
		c.Uploading += d
	case "done":
		c.Done += d
	case "failed":
		c.Failed += d
	case "duplicate":
		c.Duplicate += d
	}
}

// Prune menghapus riwayat foto yang sudah selesai/dobel dengan DoneAt sebelum beforeMs
// (0 = semua), lalu memadatkan file supaya ruang disk benar-benar kembali. Foto yang masih
// menunggu/gagal tidak pernah tersentuh. keep(path) = true → record itu dipertahankan
// (mis. file aslinya masih ada di folder pantau, supaya tidak terpindai & diunggah ulang).
func (s *Store) Prune(beforeMs int64, keep func(path string) bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.Query(`SELECT md5, path, status FROM records
		WHERE status IN ('done','duplicate') AND (? = 0 OR done_at < ?)`, beforeMs, beforeMs)
	if err != nil {
		return 0, err
	}
	type victim struct{ md5, status string }
	var del []victim
	for rows.Next() {
		var v victim
		var path string
		if err := rows.Scan(&v.md5, &path, &v.status); err != nil {
			rows.Close()
			return 0, err
		}
		if keep == nil || !keep(path) {
			del = append(del, v)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(del) == 0 {
		return 0, nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`DELETE FROM records WHERE md5 = ?`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, v := range del {
		if _, err := stmt.Exec(v.md5); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	for _, v := range del {
		s.counts.add(v.status, -1)
	}
	if _, err := s.db.Exec(`VACUUM`); err != nil {
		log.Printf("riwayat: memadatkan gagal: %v", err)
	}
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		log.Printf("riwayat: checkpoint gagal: %v", err)
	}
	return len(del), nil
}

// DiskBytes: ukuran riwayat di disk (database + WAL).
func (s *Store) DiskBytes() int64 {
	var total int64
	for _, suf := range []string{"", "-wal", "-shm"} {
		if fi, err := os.Stat(s.file + suf); err == nil {
			total += fi.Size()
		}
	}
	return total
}

// Flush memindahkan isi WAL ke file utama (dipanggil saat app ditutup). Data sudah aman
// sebelum ini; Flush hanya merapikan.
func (s *Store) Flush() {
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		log.Printf("riwayat: checkpoint gagal: %v", err)
	}
}

// Close menutup database (setelah Flush).
func (s *Store) Close() error { return s.db.Close() }

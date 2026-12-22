package main

// Gambar dan pesan suara: diunggah lewat HTTP, disimpan di data/media/, dan hanya bisa
// diambil oleh orang yang berhak (anggota ruang atau kedua pihak pesan pribadi).

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxImage   = 5 << 20 // 5 MB (gambar sudah dikecilkan di HP sebelum dikirim)
	maxVoice   = 4 << 20 // 4 MB (sekitar 3-4 menit)
	mediaKeep  = 30 * 24 * time.Hour
	maxVoiceSe = 300
)

var reMediaID = regexp.MustCompile(`^[0-9a-f]{24}$`)

type mediaMeta struct {
	Owner string    `json:"owner"`
	Scope string    `json:"scope"` // "room" atau "dm"
	Room  string    `json:"room,omitempty"`
	Peer  string    `json:"peer,omitempty"`
	Msg   string    `json:"msg"`
	Mime  string    `json:"mime"`
	Once  bool      `json:"once,omitempty"`
	At    time.Time `json:"at"`
}

type mediaStore struct {
	dir   string
	mu    sync.Mutex
	up    map[string][]time.Time // batas unggah per akun
	daily map[string]int64       // byte yang diunggah per akun hari ini
	day   string
	total int64 // perkiraan ukuran folder media
	cap   int64 // batas total folder media
}

const dailyQuota = 150 << 20 // 150 MB per akun per hari

// reserve memeriksa kuota harian akun dan batas total server, lalu mencatat ukurannya.
func (m *mediaStore) reserve(user string, n int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := time.Now().Format("2006-01-02"); d != m.day {
		m.day, m.daily = d, map[string]int64{}
	}
	if m.daily[user]+n > dailyQuota {
		return errors.New("Kuota kiriman foto/suara hari ini (150 MB) sudah habis")
	}
	if m.cap > 0 && m.total+n > m.cap {
		return errors.New("Penyimpanan server penuh, hubungi admin")
	}
	m.daily[user] += n
	m.total += n
	return nil
}

func (m *mediaStore) measure() {
	var t int64
	files, _ := filepath.Glob(filepath.Join(m.dir, "*.bin"))
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			t += st.Size()
		}
	}
	m.mu.Lock()
	m.total = t
	m.mu.Unlock()
}

func openMedia(dir string, capBytes int64) *mediaStore {
	m := &mediaStore{dir: filepath.Join(dir, "media"), up: map[string][]time.Time{}, daily: map[string]int64{}, cap: capBytes}
	os.MkdirAll(m.dir, 0700)
	m.measure()
	go func() {
		for {
			m.clean()
			m.measure()
			time.Sleep(time.Hour)
		}
	}()
	return m
}

func (m *mediaStore) path(id string) string { return filepath.Join(m.dir, id+".bin") }
func (m *mediaStore) meta(id string) (mediaMeta, bool) {
	var x mediaMeta
	if !reMediaID.MatchString(id) || readJSON(filepath.Join(m.dir, id+".json"), &x) != nil {
		return x, false
	}
	return x, true
}

func (m *mediaStore) remove(id string) {
	if !reMediaID.MatchString(id) {
		return
	}
	os.Remove(m.path(id))
	os.Remove(filepath.Join(m.dir, id+".json"))
}

// removeWhere menghapus semua media yang cocok (misalnya saat frekuensi atau percakapan dihapus).
func (m *mediaStore) removeWhere(fn func(mediaMeta) bool) {
	files, _ := filepath.Glob(filepath.Join(m.dir, "*.json"))
	for _, f := range files {
		var x mediaMeta
		if readJSON(f, &x) == nil && fn(x) {
			m.remove(strings.TrimSuffix(filepath.Base(f), ".json"))
		}
	}
}

func (m *mediaStore) clean() {
	m.removeWhere(func(x mediaMeta) bool { return time.Since(x.At) > mediaKeep })
}

func (m *mediaStore) allowUpload(user string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.up[user][:0]
	for _, t := range m.up[user] {
		if time.Since(t) < time.Minute {
			l = append(l, t)
		}
	}
	if len(l) >= 10 {
		m.up[user] = l
		return false
	}
	m.up[user] = append(l, time.Now())
	return true
}

// sniff memeriksa isi file (bukan nama atau tipe yang dikirim browser).
func sniff(kind string, b []byte) (string, error) {
	ct := http.DetectContentType(b)
	if kind == "image" {
		switch ct {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
			return ct, nil
		}
		return "", errors.New("hanya gambar JPG, PNG, WEBP, atau GIF")
	}
	switch {
	case ct == "video/webm" || ct == "audio/webm":
		return "audio/webm", nil
	case ct == "application/ogg" || ct == "audio/ogg":
		return "audio/ogg", nil
	case ct == "video/mp4" || ct == "audio/mp4" || (len(b) > 12 && string(b[4:8]) == "ftyp"):
		return "audio/mp4", nil
	case ct == "audio/mpeg" || ct == "audio/wave" || ct == "audio/wav":
		return ct, nil
	}
	return "", errors.New("format suara tidak dikenal")
}

// upload: POST /api/media?kind=image|voice&scope=room|dm&to=<kode ruang atau akun teman>&once=1&dur=..&w=..&h=..
func (a *app) upload(w http.ResponseWriter, r *http.Request) {
	u := a.me(r)
	if u == nil {
		fail(w, 401, "belum masuk")
		return
	}
	if r.Method != http.MethodPost || !sameOrigin(r) {
		fail(w, 405, "tidak diizinkan")
		return
	}
	q := r.URL.Query()
	kind, scope, to := q.Get("kind"), q.Get("scope"), strings.ToLower(q.Get("to"))
	if kind != "image" && kind != "voice" {
		fail(w, 400, "jenis tidak dikenal")
		return
	}
	if !a.hub.media.allowUpload(u.User) {
		fail(w, 429, "Terlalu banyak kiriman, tunggu sebentar")
		return
	}
	limit := int64(maxImage)
	if kind == "voice" {
		limit = maxVoice
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		fail(w, 413, "File terlalu besar")
		return
	}
	if len(body) < 16 {
		fail(w, 400, "File kosong")
		return
	}
	mime, err := sniff(kind, body)
	if err != nil {
		fail(w, 415, err.Error())
		return
	}
	once := q.Get("once") == "1"
	caption := cleanText(q.Get("caption"))
	if kind != "image" {
		caption = ""
	}
	dur, _ := strconv.ParseFloat(q.Get("dur"), 64)
	if dur < 0 || dur > maxVoiceSe {
		dur = 0
	}
	iw, _ := strconv.Atoi(q.Get("w"))
	ih, _ := strconv.Atoi(q.Get("h"))
	if iw < 0 || iw > 10000 || ih < 0 || ih > 10000 {
		iw, ih = 0, 0
	}
	id, msgID := randHex(12), randHex(8)
	meta := mediaMeta{Owner: u.User, Scope: scope, Msg: msgID, Mime: mime, Once: once, At: time.Now()}
	b := msgBody{ID: msgID, Kind: kind, Media: id, Dur: dur, W: iw, H: ih, Once: once}
	// pastikan pengirim berhak mengirim ke tujuan sebelum menyimpan file
	switch scope {
	case "room":
		rid := lobby
		if to != "" && to != lobby {
			rid = "f:" + to
		}
		meta.Room = rid
		a.hub.mu.Lock()
		in := a.hub.inRoomLocked(u.User, rid)
		a.hub.mu.Unlock()
		if !in {
			fail(w, 403, "Kamu tidak berada di ruang itu")
			return
		}
	case "dm":
		meta.Peer = to
		if !a.st.fr.isFriend(u.User, to) || a.st.bl.either(u.User, to) {
			fail(w, 403, "Pesan pribadi hanya bisa ke teman")
			return
		}
	default:
		fail(w, 400, "tujuan tidak dikenal")
		return
	}
	if err := a.hub.media.reserve(u.User, int64(len(body))); err != nil {
		fail(w, 507, err.Error())
		return
	}
	if err := os.WriteFile(a.hub.media.path(id), body, 0600); err != nil {
		fail(w, 500, "gagal menyimpan")
		return
	}
	writeJSON(filepath.Join(a.hub.media.dir, id+".json"), meta)
	if scope == "dm" {
		err = a.hub.dmPost(*u, to, dmMsg{Text: caption, msgBody: b})
	} else {
		a.hub.mu.Lock()
		if rm := a.hub.rooms[meta.Room]; rm != nil && a.hub.inRoomLocked(u.User, meta.Room) {
			a.hub.postLocked(rm, chatMsg{T: "chat", User: u.User, Name: u.Name, Text: caption, At: time.Now().UnixMilli(), msgBody: b})
		} else {
			err = errors.New("Kamu tidak berada di ruang itu")
		}
		a.hub.mu.Unlock()
	}
	if err != nil {
		a.hub.media.remove(id)
		fail(w, 403, err.Error())
		return
	}
	writeJ(w, 200, map[string]string{"id": msgID})
}

// serveMedia: GET /api/media/<id>. Media sekali lihat hanya bisa diambil sekali oleh tiap penerima.
func (a *app) serveMedia(w http.ResponseWriter, r *http.Request) {
	u := a.me(r)
	if u == nil {
		fail(w, 401, "belum masuk")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/media/")
	meta, ok := a.hub.media.meta(id)
	if !ok {
		fail(w, 404, "Media tidak ada atau sudah kedaluwarsa")
		return
	}
	switch meta.Scope {
	case "room":
		a.hub.mu.Lock()
		allowed := u.Admin || meta.Owner == u.User || meta.Room == lobby || a.hub.inRoomLocked(u.User, meta.Room)
		a.hub.mu.Unlock()
		if !allowed || (meta.Owner != u.User && a.st.bl.either(meta.Owner, u.User)) {
			fail(w, 403, "tidak diizinkan")
			return
		}
	case "dm":
		if u.User != meta.Owner && u.User != meta.Peer {
			fail(w, 403, "tidak diizinkan")
			return
		}
	default:
		fail(w, 403, "tidak diizinkan")
		return
	}
	if meta.Once {
		if u.User == meta.Owner {
			fail(w, 403, "Media sekali lihat hanya bisa dibuka penerima")
			return
		}
		if err := a.hub.markViewed(meta, u.User); err != nil {
			fail(w, 410, err.Error())
			return
		}
	}
	b, err := os.ReadFile(a.hub.media.path(id))
	if err != nil {
		fail(w, 404, "Media tidak ada")
		return
	}
	w.Header().Set("Content-Type", meta.Mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", "inline")
	if meta.Once {
		w.Header().Set("Cache-Control", "no-store")
		if meta.Scope == "dm" { // satu-satunya penerima sudah membuka: file dihapus
			a.hub.media.remove(id)
		}
	} else {
		w.Header().Set("Cache-Control", "private, max-age=604800")
	}
	w.Write(b)
}

// markViewed mencatat bahwa user membuka media sekali lihat; gagal bila sudah pernah.
func (h *hub) markViewed(meta mediaMeta, user string) error {
	used := errors.New("Media ini sudah pernah kamu buka")
	if meta.Scope == "dm" {
		m, err := h.st.dm.update(meta.Owner, meta.Peer, meta.Msg, func(m *dmMsg) error {
			if m.Deleted || slices.Contains(m.Viewed, user) {
				return used
			}
			m.Viewed = append(m.Viewed, user)
			m.Media = ""
			return nil
		})
		if err != nil {
			return err
		}
		h.mu.Lock()
		h.toUserLocked(meta.Owner, map[string]any{"t": "dm_upd", "with": meta.Peer, "msg": viewDM(m, meta.Owner)})
		h.toUserLocked(meta.Peer, map[string]any{"t": "dm_upd", "with": meta.Owner, "msg": viewDM(m, meta.Peer)})
		h.mu.Unlock()
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.roomByIDLocked(meta.Room)
	if r == nil {
		return errNoMsg
	}
	i := h.findMsgLocked(r, meta.Msg)
	if i < 0 || r.history[i].Deleted {
		return errNoMsg
	}
	m := &r.history[i]
	if slices.Contains(m.Viewed, user) {
		return used
	}
	m.Viewed = append(m.Viewed, user)
	r.touch()
	h.broadcastMsgLocked(r, *m, "msg_upd")
	return nil
}

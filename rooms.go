package main

// Penyimpanan ruang: riwayat chat dan pengaturan frekuensi (pemilik, kunci, sandi, yang dikeluarkan)
// disimpan di data/rooms/ supaya tetap ada setelah server dinyalakan ulang.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const roomKeep = 7 * 24 * time.Hour // frekuensi yang 7 hari tidak dipakai dihapus

type roomFile struct {
	Owner    string    `json:"owner,omitempty"`
	Locked   bool      `json:"locked,omitempty"`
	PassSalt string    `json:"passSalt,omitempty"`
	PassHash string    `json:"passHash,omitempty"`
	Kicked   []string  `json:"kicked,omitempty"`
	Pinned   string    `json:"pinned,omitempty"`
	Slow     int       `json:"slow,omitempty"`
	Muted    []string  `json:"muted,omitempty"`
	History  []chatMsg `json:"history"`
	Updated  time.Time `json:"updated"`
}

func roomPath(dir, id string) string {
	return filepath.Join(dir, "rooms", strings.ReplaceAll(id, ":", "_")+".json")
}

func passHash(salt, pass string) string {
	m := hmac.New(sha256.New, []byte(salt))
	m.Write([]byte(pass))
	return hex.EncodeToString(m.Sum(nil))
}

func (r *room) setPass(p string) {
	if p == "" {
		r.passSalt, r.passHash = "", ""
		return
	}
	r.passSalt = randHex(16)
	r.passHash = passHash(r.passSalt, p)
}

func (r *room) checkPass(p string) bool {
	return hmac.Equal([]byte(passHash(r.passSalt, p)), []byte(r.passHash))
}

func newRoom(id string) *room {
	r := &room{id: id, members: map[*client]bool{}, kicked: map[string]bool{}, invited: map[string]bool{}, muted: map[string]bool{}, updated: time.Now()}
	if id == lobby {
		r.slow = 3 // Umum ramai: bawaan jeda chat 3 detik
	}
	return r
}

// loadRoom membaca ruang dari berkas; nil bila belum pernah ada.
func (h *hub) loadRoom(id string) *room {
	var f roomFile
	if err := readJSON(roomPath(h.dir, id), &f); err != nil {
		return nil
	}
	r := newRoom(id)
	r.owner, r.locked, r.passSalt, r.passHash, r.history, r.updated = f.Owner, f.Locked, f.PassSalt, f.PassHash, f.History, f.Updated
	r.pinned, r.slow = f.Pinned, f.Slow
	if id == lobby && r.slow == 0 {
		r.slow = 3
	}
	for _, m := range f.Muted {
		r.muted[m] = true
	}
	for _, k := range f.Kicked {
		r.kicked[k] = true
	}
	if len(r.history) > maxHistory {
		r.history = r.history[len(r.history)-maxHistory:]
	}
	return r
}

func (h *hub) saveRoomLocked(r *room) {
	if !r.dirty || h.dir == "" {
		return
	}
	f := roomFile{Owner: r.owner, Locked: r.locked, PassSalt: r.passSalt, PassHash: r.passHash, Kicked: keys(r.kicked), Pinned: r.pinned, Slow: r.slow, Muted: keys(r.muted), History: r.history, Updated: r.updated}
	if f.History == nil {
		f.History = []chatMsg{}
	}
	if writeJSON(roomPath(h.dir, r.id), f) == nil {
		r.dirty = false
	}
}

func (r *room) touch() { r.dirty = true; r.updated = time.Now() }

// flush menyimpan semua ruang yang berubah (dipanggil berkala dan saat server dimatikan).
func (h *hub) flush() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rooms {
		h.saveRoomLocked(r)
	}
}

// cleanRooms menghapus berkas frekuensi yang sudah lama tidak dipakai.
func (h *hub) cleanRooms() {
	files, _ := filepath.Glob(filepath.Join(h.dir, "rooms", "f_*.json"))
	for _, p := range files {
		var f roomFile
		if readJSON(p, &f) == nil && time.Since(f.Updated) > roomKeep {
			id := "f:" + strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "f_"), ".json")
			h.mu.Lock()
			_, live := h.rooms[id]
			h.mu.Unlock()
			if !live {
				os.Remove(p)
			}
		}
	}
}

// ---------- hapus frekuensi dan frekuensi yang ditutup admin ----------

func (h *hub) closedPath() string { return filepath.Join(h.dir, "rooms", "_ditutup.json") }

func (h *hub) loadClosed() {
	h.closed = map[string]string{}
	readJSON(h.closedPath(), &h.closed)
}

// deleteRoomLocked menghapus frekuensi: semua anggota dipindah ke Umum, riwayat dan berkasnya dihapus.
// Bila close true (dihapus admin), kodenya ditutup supaya tidak bisa dibuat lagi.
func (h *hub) deleteRoomLocked(id, msg string, close bool, by string) {
	if id == lobby {
		return
	}
	if r := h.rooms[id]; r != nil {
		for o := range r.members {
			h.leaveQuietLocked(o)
			o.sendJSON(map[string]any{"t": "kicked", "code": strings.TrimPrefix(id, "f:"), "msg": msg})
			h.joinLocked(o, lobby, "")
		}
		delete(h.rooms, id)
	}
	os.Remove(roomPath(h.dir, id))
	if h.media != nil {
		go h.media.removeWhere(func(x mediaMeta) bool { return x.Scope == "room" && x.Room == id })
	}
	if close {
		h.closed[strings.TrimPrefix(id, "f:")] = by
		writeJSON(h.closedPath(), h.closed)
	}
	h.st.rep.dismiss("", id)
}

func (h *hub) reopen(code string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.closed, code)
	writeJSON(h.closedPath(), h.closed)
}

type roomInfo struct {
	Code      string    `json:"code"`
	Owner     string    `json:"owner"`
	OwnerName string    `json:"ownerName"`
	Online    int       `json:"online"`
	Locked    bool      `json:"locked"`
	HasPass   bool      `json:"haspass"`
	Messages  int       `json:"messages"`
	Updated   time.Time `json:"updated"`
}

// listRooms: semua frekuensi yang aktif atau tersimpan, untuk admin.
func (h *hub) listRooms() (list []roomInfo, closed []string) {
	seen := map[string]bool{}
	add := func(id string, f roomFile, online int) {
		n, _ := h.st.userName(f.Owner)
		list = append(list, roomInfo{Code: strings.TrimPrefix(id, "f:"), Owner: f.Owner, OwnerName: n, Online: online, Locked: f.Locked, HasPass: f.PassHash != "", Messages: len(f.History), Updated: f.Updated})
		seen[id] = true
	}
	h.mu.Lock()
	for id, r := range h.rooms {
		if id != lobby {
			add(id, roomFile{Owner: r.owner, Locked: r.locked, PassHash: r.passHash, History: r.history, Updated: r.updated}, len(r.members))
		}
	}
	closed = keysS(h.closed)
	h.mu.Unlock()
	files, _ := filepath.Glob(filepath.Join(h.dir, "rooms", "f_*.json"))
	for _, p := range files {
		id := "f:" + strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "f_"), ".json")
		var f roomFile
		if !seen[id] && readJSON(p, &f) == nil {
			add(id, f, 0)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Online != list[j].Online {
			return list[i].Online > list[j].Online
		}
		return list[i].Updated.After(list[j].Updated)
	})
	return
}

func keysS(m map[string]string) []string {
	l := []string{}
	for k := range m {
		l = append(l, k)
	}
	sort.Strings(l)
	return l
}

// reportRoom: pengguna melaporkan frekuensi tempat ia berada.
func (h *hub) reportRoom(c *client, reason string) {
	reason = cleanText(reason)
	if utf8.RuneCountInString(reason) > 300 {
		reason = string([]rune(reason)[:300])
	}
	h.mu.Lock()
	r := h.rooms[c.room]
	if r == nil || r.id == lobby {
		h.mu.Unlock()
		return
	}
	code, owner := strings.TrimPrefix(r.id, "f:"), r.owner
	ev := []string{}
	for i := len(r.history) - 1; i >= 0 && len(ev) < 8; i-- {
		m := r.history[i]
		ev = append([]string{time.UnixMilli(m.At).Format("15:04") + " " + m.Name + ": " + m.Text}, ev...)
	}
	h.mu.Unlock()
	on, _ := h.st.userName(owner)
	err := h.st.rep.add(Report{From: c.user.User, FromName: c.user.Name, Room: code, Target: "", TargetName: on, Reason: reason, Where: "Frekuensi " + code, Evidence: ev})
	if err != nil {
		c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
		return
	}
	c.sendJSON(map[string]any{"t": "toast", "msg": "Laporan frekuensi terkirim ke admin. Terima kasih."})
}

func (a *app) adminRooms(w http.ResponseWriter, r *http.Request) {
	me := a.admin(w, r)
	if me == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		l, closed := a.hub.listRooms()
		if l == nil {
			l = []roomInfo{}
		}
		writeJ(w, 200, map[string]any{"rooms": l, "closed": closed})
	case http.MethodPost:
		var in struct{ Code, Action string }
		if decode(r, &in) != nil || !reFreq.MatchString(in.Code) {
			fail(w, 400, "data tidak valid")
			return
		}
		switch in.Action {
		case "delete":
			a.hub.mu.Lock()
			a.hub.deleteRoomLocked("f:"+in.Code, "Frekuensi "+in.Code+" ditutup admin", true, me.User)
			a.hub.mu.Unlock()
		case "reopen":
			a.hub.reopen(in.Code)
		default:
			fail(w, 400, "aksi tidak dikenal")
			return
		}
		writeJ(w, 200, map[string]bool{"ok": true})
	default:
		fail(w, 405, "tidak diizinkan")
	}
}

package main

// Penyimpanan ruang: riwayat chat dan pengaturan frekuensi (pemilik, kunci, sandi, yang dikeluarkan)
// disimpan di data/rooms/ supaya tetap ada setelah server dinyalakan ulang.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const roomKeep = 7 * 24 * time.Hour // frekuensi yang 7 hari tidak dipakai dihapus

type roomFile struct {
	Owner    string    `json:"owner,omitempty"`
	Locked   bool      `json:"locked,omitempty"`
	PassSalt string    `json:"passSalt,omitempty"`
	PassHash string    `json:"passHash,omitempty"`
	Kicked   []string  `json:"kicked,omitempty"`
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
	return &room{id: id, members: map[*client]bool{}, kicked: map[string]bool{}, invited: map[string]bool{}, updated: time.Now()}
}

// loadRoom membaca ruang dari berkas; nil bila belum pernah ada.
func (h *hub) loadRoom(id string) *room {
	var f roomFile
	if err := readJSON(roomPath(h.dir, id), &f); err != nil {
		return nil
	}
	r := newRoom(id)
	r.owner, r.locked, r.passSalt, r.passHash, r.history, r.updated = f.Owner, f.Locked, f.PassSalt, f.PassHash, f.History, f.Updated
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
	f := roomFile{Owner: r.owner, Locked: r.locked, PassSalt: r.passSalt, PassHash: r.passHash, Kicked: keys(r.kicked), History: r.history, Updated: r.updated}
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

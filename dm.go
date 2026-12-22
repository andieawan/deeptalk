package main

// Chat pribadi antar teman. Setiap pasangan punya berkas sendiri di data/dm/ (200 pesan terakhir).

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxDM = 200

type dmMsg struct {
	From string `json:"from"`
	Text string `json:"text"`
	At   int64  `json:"at"`
}

type dms struct {
	mu     sync.Mutex
	dir    string
	cache  map[string][]dmMsg
	unread map[string]map[string]int // penerima -> pengirim -> jumlah belum dibaca
}

func openDMs(dir string) *dms {
	d := &dms{dir: filepath.Join(dir, "dm"), cache: map[string][]dmMsg{}, unread: map[string]map[string]int{}}
	os.MkdirAll(d.dir, 0700)
	readJSON(filepath.Join(d.dir, "unread.json"), &d.unread)
	return d
}

func pairKey(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + "__" + b
}

func (d *dms) loadLocked(k string) []dmMsg {
	if l, ok := d.cache[k]; ok {
		return l
	}
	var l []dmMsg
	readJSON(filepath.Join(d.dir, k+".json"), &l)
	if len(d.cache) > 500 { // batasi memori
		d.cache = map[string][]dmMsg{}
	}
	d.cache[k] = l
	return l
}

func (d *dms) add(from, to, text string) (dmMsg, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := pairKey(from, to)
	m := dmMsg{From: from, Text: text, At: time.Now().UnixMilli()}
	l := append(d.loadLocked(k), m)
	if len(l) > maxDM {
		l = l[len(l)-maxDM:]
	}
	d.cache[k] = l
	if err := writeJSON(filepath.Join(d.dir, k+".json"), l); err != nil {
		return m, errors.New("pesan gagal disimpan")
	}
	if d.unread[to] == nil {
		d.unread[to] = map[string]int{}
	}
	d.unread[to][from]++
	writeJSON(filepath.Join(d.dir, "unread.json"), d.unread)
	return m, nil
}

func (d *dms) history(a, b string) []dmMsg {
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.loadLocked(pairKey(a, b))
	return append([]dmMsg{}, l...)
}

func (d *dms) read(me, peer string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unread[me][peer] == 0 {
		return
	}
	delete(d.unread[me], peer)
	writeJSON(filepath.Join(d.dir, "unread.json"), d.unread)
}

func (d *dms) unreadFrom(me, peer string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.unread[me][peer]
}

// erase menghapus percakapan dua orang (dipakai saat memblokir).
func (d *dms) erase(a, b string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := pairKey(a, b)
	delete(d.cache, k)
	os.Remove(filepath.Join(d.dir, k+".json"))
	delete(d.unread[a], b)
	delete(d.unread[b], a)
	writeJSON(filepath.Join(d.dir, "unread.json"), d.unread)
}

// forget menghapus semua percakapan milik akun yang dihapus.
func (d *dms) forget(u string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	files, _ := filepath.Glob(filepath.Join(d.dir, "*__*.json"))
	for _, f := range files {
		k := strings.TrimSuffix(filepath.Base(f), ".json")
		p := strings.SplitN(k, "__", 2)
		if len(p) == 2 && (p[0] == u || p[1] == u) {
			os.Remove(f)
			delete(d.cache, k)
		}
	}
	delete(d.unread, u)
	for _, m := range d.unread {
		delete(m, u)
	}
	writeJSON(filepath.Join(d.dir, "unread.json"), d.unread)
}

// ---------- hub ----------

// rateOK membatasi chat dan pesan pribadi: 6 pesan per 10 detik per sambungan.
func (c *client) rateOK(now time.Time) bool {
	recent := c.chatAt[:0]
	for _, t := range c.chatAt {
		if now.Sub(t) < 10*time.Second {
			recent = append(recent, t)
		}
	}
	c.chatAt = recent
	if len(recent) >= 6 {
		return false
	}
	c.chatAt = append(c.chatAt, now)
	return true
}

func (h *hub) dmSend(c *client, other, text string) {
	other = strings.ToLower(strings.TrimSpace(other))
	text = cleanText(text)
	if text == "" {
		return
	}
	me := c.user.User
	if !h.st.fr.isFriend(me, other) || h.st.bl.either(me, other) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan pribadi hanya bisa ke teman"})
		return
	}
	h.mu.Lock()
	ok := c.rateOK(time.Now())
	h.mu.Unlock()
	if !ok {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pelan-pelan, tunggu beberapa detik"})
		return
	}
	m, err := h.st.dm.add(me, other, text)
	if err != nil {
		c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.toUserLocked(me, map[string]any{"t": "dm", "with": other, "msg": m})
	h.toUserLocked(other, map[string]any{"t": "dm", "with": me, "name": c.user.Name, "msg": m})
	h.pushFriendsLocked(other)
	body := text
	if len([]rune(body)) > 120 {
		body = string([]rune(body)[:120]) + "…"
	}
	h.pushLocked(other, "Pesan dari "+c.user.Name, body, "/?dm="+me, "dm-"+me, 86400)
}

func (h *hub) dmOpen(c *client, other string) {
	other = strings.ToLower(strings.TrimSpace(other))
	me := c.user.User
	if !h.st.fr.isFriend(me, other) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan pribadi hanya bisa ke teman"})
		return
	}
	h.st.dm.read(me, other)
	c.sendJSON(map[string]any{"t": "dm_hist", "with": other, "msgs": h.st.dm.history(me, other)})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushFriendsLocked(me)
}

func (h *hub) dmRead(c *client, other string) {
	h.st.dm.read(c.user.User, strings.ToLower(strings.TrimSpace(other)))
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushFriendsLocked(c.user.User)
}

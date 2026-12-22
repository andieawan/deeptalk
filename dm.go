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
	msgBody
}

type dms struct {
	mu     sync.Mutex
	dir    string
	cache  map[string][]dmMsg
	unread map[string]map[string]int // penerima -> pengirim -> jumlah belum dibaca
	seen   map[string]map[string]int64
}

func openDMs(dir string) *dms {
	d := &dms{dir: filepath.Join(dir, "dm"), cache: map[string][]dmMsg{}, unread: map[string]map[string]int{}}
	os.MkdirAll(d.dir, 0700)
	readJSON(filepath.Join(d.dir, "unread.json"), &d.unread)
	readJSON(filepath.Join(d.dir, "seen.json"), &d.seen)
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

func (d *dms) add(from, to string, m dmMsg) (dmMsg, []string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := pairKey(from, to)
	m.From, m.At = from, time.Now().UnixMilli()
	if m.ID == "" {
		m.ID = randHex(8)
	}
	l := append(d.loadLocked(k), m)
	var dropped []string // media dari pesan lama yang terbuang
	if len(l) > maxDM {
		for _, x := range l[:len(l)-maxDM] {
			if x.Media != "" {
				dropped = append(dropped, x.Media)
			}
		}
		l = l[len(l)-maxDM:]
	}
	d.cache[k] = l
	if err := writeJSON(filepath.Join(d.dir, k+".json"), l); err != nil {
		return m, nil, errors.New("pesan gagal disimpan")
	}
	if d.unread[to] == nil {
		d.unread[to] = map[string]int{}
	}
	d.unread[to][from]++
	writeJSON(filepath.Join(d.dir, "unread.json"), d.unread)
	return m, dropped, nil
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

func (h *hub) dmSend(c *client, other, text string, once bool, reply string) {
	text = cleanText(text)
	if text == "" {
		return
	}
	h.mu.Lock()
	ok := c.rateOK(time.Now())
	h.mu.Unlock()
	if !ok {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pelan-pelan, tunggu beberapa detik"})
		return
	}
	other = strings.ToLower(strings.TrimSpace(other))
	if err := h.dmPost(c.user, other, dmMsg{Text: text, msgBody: msgBody{Once: once, Reply: h.dmReply(c.user.User, other, reply)}}); err != nil {
		c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
	}
}

// dmPost menyimpan dan mengirim pesan pribadi (teks atau media).
func (h *hub) dmPost(from User, other string, m dmMsg) error {
	other = strings.ToLower(strings.TrimSpace(other))
	me := from.User
	if !h.st.fr.isFriend(me, other) || h.st.bl.either(me, other) {
		return errors.New("Pesan pribadi hanya bisa ke teman")
	}
	m, dropped, err := h.st.dm.add(me, other, m)
	if err != nil {
		return err
	}
	for _, x := range dropped {
		go h.media.remove(x)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.toUserLocked(me, map[string]any{"t": "dm", "with": other, "msg": viewDM(m, me)})
	h.toUserLocked(other, map[string]any{"t": "dm", "with": me, "name": from.Name, "msg": viewDM(m, other)})
	h.pushFriendsLocked(other)
	body := m.Text
	switch {
	case m.Once:
		body = "🔥 Pesan sekali lihat"
	case m.Kind == "image":
		body = "📷 Foto"
	case m.Kind == "voice":
		body = "🎤 Pesan suara"
	}
	if len([]rune(body)) > 120 {
		body = string([]rune(body)[:120]) + "…"
	}
	h.pushLocked(other, "Pesan dari "+from.Name, body, "/?dm="+me, "dm-"+me, 86400)
	return nil
}

func (h *hub) dmOpen(c *client, other string) {
	other = strings.ToLower(strings.TrimSpace(other))
	me := c.user.User
	if !h.st.fr.isFriend(me, other) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan pribadi hanya bisa ke teman"})
		return
	}
	h.st.dm.read(me, other)
	at := h.st.dm.markSeen(me, other)
	l := h.st.dm.history(me, other)
	for i := range l {
		l[i] = viewDM(l[i], me)
	}
	c.sendJSON(map[string]any{"t": "dm_hist", "with": other, "msgs": l, "seen": h.st.dm.seenAt(other, me)})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushFriendsLocked(me)
	if h.st.status(me) != "hidden" {
		h.toUserLocked(other, map[string]any{"t": "dm_seen", "with": me, "at": at})
	}
}

func (h *hub) dmRead(c *client, other string) {
	other = strings.ToLower(strings.TrimSpace(other))
	me := c.user.User
	h.st.dm.read(me, other)
	at := h.st.dm.markSeen(me, other)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushFriendsLocked(me)
	if h.st.status(me) != "hidden" {
		h.toUserLocked(other, map[string]any{"t": "dm_seen", "with": me, "at": at})
	}
}

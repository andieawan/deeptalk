package main

// Ruang Umum dan ruang frekuensi. Semua orang boleh bicara bersamaan; setiap
// potongan suara diberi nomor pengirim supaya penerima bisa mencampurnya.

import (
	"encoding/binary"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	lobby      = "umum"
	maxTalk    = 2 * time.Minute
	keepRoom   = 30 * time.Minute
	maxHistory = 150
	maxMembers = 60
)

type outMsg struct {
	op   byte
	data []byte
}

type client struct {
	ws       *wsConn
	user     User
	sid      uint16
	room     string
	talking  bool
	deaf     bool
	opus     bool
	talkAt   time.Time
	chatAt   []time.Time
	inviteAt time.Time
	out      chan outMsg
	done     chan struct{}
	once     sync.Once
}

func (c *client) send(op byte, p []byte) {
	select {
	case <-c.done:
		return
	default:
	}
	select {
	case c.out <- outMsg{op, p}:
	default: // klien lambat: pesan dibuang daripada menahan semua orang
	}
}

func (c *client) sendJSON(v any) { b, _ := json.Marshal(v); c.send(opText, b) }
func (c *client) stop()          { c.once.Do(func() { close(c.done); c.ws.close() }) }

type chatMsg struct {
	T    string `json:"t"`
	User string `json:"user"`
	Name string `json:"name"`
	Text string `json:"text"`
	At   int64  `json:"at"`
	Sys  bool   `json:"sys,omitempty"`
}

type room struct {
	id      string
	members map[*client]bool
	history []chatMsg
	emptyAt time.Time
}

type hub struct {
	st      *store
	mu      sync.Mutex
	rooms   map[string]*room
	clients map[*client]bool
	nextSid uint16
}

func newHub(st *store) *hub {
	h := &hub{st: st, rooms: map[string]*room{lobby: {id: lobby, members: map[*client]bool{}}}, clients: map[*client]bool{}}
	go func() {
		for range time.Tick(5 * time.Second) {
			h.mu.Lock()
			for c := range h.clients {
				if c.talking && time.Since(c.talkAt) > maxTalk {
					c.talking = false
					c.sendJSON(map[string]any{"t": "cut", "why": "Batas bicara 2 menit, tekan lagi untuk lanjut"})
					h.talkLocked(c)
				}
			}
			for id, r := range h.rooms {
				if id != lobby && len(r.members) == 0 && time.Since(r.emptyAt) > keepRoom {
					delete(h.rooms, id)
				}
			}
			h.mu.Unlock()
		}
	}()
	return h
}

func roomName(id string) string {
	if id == lobby {
		return "Umum"
	}
	return "Frekuensi " + strings.TrimPrefix(id, "f:")
}

type member struct {
	Sid     uint16 `json:"sid"`
	User    string `json:"user"`
	Name    string `json:"name"`
	Talking bool   `json:"talking"`
	Deaf    bool   `json:"deaf"`
	Opus    bool   `json:"opus"`
}

func (h *hub) stateLocked(r *room) {
	ms := []member{}
	for c := range r.members {
		ms = append(ms, member{c.sid, c.user.User, c.user.Name, c.talking, c.deaf, c.opus})
	}
	sort.Slice(ms, func(i, j int) bool { return strings.ToLower(ms[i].Name) < strings.ToLower(ms[j].Name) })
	b, _ := json.Marshal(map[string]any{"t": "state", "room": r.id, "members": ms})
	for c := range r.members {
		c.send(opText, b)
	}
	n, _ := json.Marshal(map[string]any{"t": "count", "umum": len(h.rooms[lobby].members)})
	for c := range h.clients {
		c.send(opText, n)
	}
}

func (h *hub) talkLocked(c *client) {
	r := h.rooms[c.room]
	if r == nil {
		return
	}
	b, _ := json.Marshal(map[string]any{"t": "talk", "sid": c.sid, "on": c.talking})
	for o := range r.members {
		o.send(opText, b)
	}
}

func (h *hub) sysLocked(r *room, text string) {
	m := chatMsg{T: "chat", Text: text, At: time.Now().UnixMilli(), Sys: true}
	b, _ := json.Marshal(m)
	for c := range r.members {
		c.send(opText, b)
	}
}

func (h *hub) add(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextSid++
	if h.nextSid == 0 {
		h.nextSid = 1
	}
	c.sid = h.nextSid
	h.clients[c] = true
	h.pushFriendsLocked(c.user.User)
	h.notifyFriendsLocked(c.user.User)
}

func (h *hub) leaveLocked(c *client) {
	r := h.rooms[c.room]
	c.talking = false
	if r == nil {
		c.room = ""
		return
	}
	delete(r.members, c)
	if len(r.members) == 0 {
		r.emptyAt = time.Now()
	}
	c.room = ""
	if r.id != lobby {
		h.sysLocked(r, c.user.Name+" keluar")
	}
	h.stateLocked(r)
}

func (h *hub) remove(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.clients[c] {
		return
	}
	h.leaveLocked(c)
	delete(h.clients, c)
	h.notifyFriendsLocked(c.user.User)
}

// join masuk ke Umum (code kosong) atau ke frekuensi dengan kode itu. Frekuensi dibuat bila belum ada.
func (h *hub) join(c *client, code string) {
	code = strings.ToLower(strings.TrimSpace(code))
	id := lobby
	if code != "" && code != lobby {
		if !reFreq.MatchString(code) {
			c.sendJSON(map[string]any{"t": "error", "msg": "Kode frekuensi 3-16 karakter: huruf, angka, titik, minus"})
			return
		}
		id = "f:" + code
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.room == id {
		return
	}
	r := h.rooms[id]
	if r == nil {
		if len(h.rooms) > 1000 {
			c.sendJSON(map[string]any{"t": "error", "msg": "Server penuh, coba lagi nanti"})
			return
		}
		r = &room{id: id, members: map[*client]bool{}}
		h.rooms[id] = r
	}
	if len(r.members) >= maxMembers {
		c.sendJSON(map[string]any{"t": "error", "msg": "Frekuensi ini sudah penuh"})
		return
	}
	if c.room != "" {
		h.leaveLocked(c)
	}
	c.room = id
	r.members[c] = true
	c.sendJSON(map[string]any{"t": "joined", "room": id, "name": roomName(id), "sid": c.sid, "history": r.history})
	if id != lobby {
		h.sysLocked(r, c.user.Name+" bergabung")
	}
	h.stateLocked(r)
	h.notifyFriendsLocked(c.user.User)
}

func (h *hub) setTalk(c *client, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.room == "" || c.talking == on {
		return
	}
	c.talking = on
	c.talkAt = time.Now()
	h.talkLocked(c)
}

// setDeaf: orang yang membisukan semua suara tidak dikirimi audio (hemat kuota), dan yang lain melihat tandanya.
func (h *hub) setDeaf(c *client, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.deaf == on {
		return
	}
	c.deaf = on
	if r := h.rooms[c.room]; r != nil {
		h.stateLocked(r)
	}
}

// setOpus mencatat bahwa browser klien bisa memutar Opus.
func (h *hub) setOpus(c *client, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c.opus = on
	if r := h.rooms[c.room]; r != nil {
		h.stateLocked(r)
	}
}

// audio meneruskan suara ke anggota lain dengan 2 byte nomor pengirim di depan.
func (h *hub) audio(c *client, p []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !c.talking || len(p) < 2 || p[0] > 1 {
		return
	}
	r := h.rooms[c.room]
	if r == nil {
		return
	}
	b := make([]byte, 2+len(p))
	binary.BigEndian.PutUint16(b, c.sid)
	copy(b[2:], p)
	for o := range r.members {
		if o != c && !o.deaf {
			o.send(opBinary, b)
		}
	}
}

func cleanText(t string) string {
	t = strings.TrimSpace(strings.ToValidUTF8(t, ""))
	if utf8.RuneCountInString(t) > 500 {
		t = string([]rune(t)[:500])
	}
	return t
}

func (h *hub) chat(c *client, text string) {
	text = cleanText(text)
	if text == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[c.room]
	if r == nil {
		return
	}
	now := time.Now()
	recent := c.chatAt[:0]
	for _, t := range c.chatAt {
		if now.Sub(t) < 10*time.Second {
			recent = append(recent, t)
		}
	}
	c.chatAt = recent
	if len(recent) >= 6 {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pelan-pelan, tunggu beberapa detik"})
		return
	}
	c.chatAt = append(c.chatAt, now)
	m := chatMsg{T: "chat", User: c.user.User, Name: c.user.Name, Text: text, At: now.UnixMilli()}
	r.history = append(r.history, m)
	if len(r.history) > maxHistory {
		r.history = r.history[len(r.history)-maxHistory:]
	}
	b, _ := json.Marshal(m)
	for o := range r.members {
		o.send(opText, b)
	}
}

// kick memutus semua sambungan milik akun (misalnya setelah akun dihapus).
func (h *hub) kick(user string) {
	h.mu.Lock()
	l := []*client{}
	for c := range h.clients {
		if c.user.User == user {
			l = append(l, c)
		}
	}
	h.mu.Unlock()
	for _, c := range l {
		c.stop()
	}
}

// ---------- teman ----------

type friendInfo struct {
	User   string `json:"user"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
	Where  string `json:"where,omitempty"` // "umum" atau "frekuensi"; kode frekuensi tidak dibocorkan
}

func (h *hub) presenceLocked(u string) (online bool, where string) {
	for c := range h.clients {
		if c.user.User != u {
			continue
		}
		online = true
		if strings.HasPrefix(c.room, "f:") {
			where = "frekuensi"
		} else if c.room == lobby && where == "" {
			where = "umum"
		}
	}
	return
}

func (h *hub) toUserLocked(u string, v any) {
	b, _ := json.Marshal(v)
	for c := range h.clients {
		if c.user.User == u {
			c.send(opText, b)
		}
	}
}

func (h *hub) info(u string) friendInfo {
	n, _ := h.st.userName(u)
	return friendInfo{User: u, Name: n}
}

// pushFriendsLocked mengirim daftar teman terbaru ke semua sambungan milik u.
func (h *hub) pushFriendsLocked(u string) {
	fs, in, out := h.st.fr.view(u)
	list := []friendInfo{}
	for _, f := range fs {
		i := h.info(f)
		if i.Name == "" {
			continue
		}
		i.Online, i.Where = h.presenceLocked(f)
		list = append(list, i)
	}
	sort.SliceStable(list, func(a, b int) bool {
		if list[a].Online != list[b].Online {
			return list[a].Online
		}
		return strings.ToLower(list[a].Name) < strings.ToLower(list[b].Name)
	})
	ins := []friendInfo{}
	for _, f := range in {
		if i := h.info(f); i.Name != "" {
			ins = append(ins, i)
		}
	}
	if out == nil {
		out = []string{}
	}
	h.toUserLocked(u, map[string]any{"t": "friends", "friends": list, "incoming": ins, "outgoing": out})
}

func (h *hub) notifyFriendsLocked(u string) {
	for _, f := range h.st.fr.friendsOf(u) {
		h.pushFriendsLocked(f)
	}
}

func (h *hub) friendAction(c *client, op, other string) {
	other = strings.ToLower(strings.TrimSpace(other))
	me := c.user.User
	if _, ok := h.st.userName(other); !ok {
		c.sendJSON(map[string]any{"t": "error", "msg": "Akun tidak ditemukan"})
		return
	}
	var err error
	became := false
	switch op {
	case "add":
		became, err = h.st.fr.request(me, other)
	case "accept":
		err = h.st.fr.accept(me, other)
		became = err == nil
	case "decline", "remove", "cancel":
		h.st.fr.drop(me, other)
	default:
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
		return
	}
	switch {
	case became:
		h.toUserLocked(other, map[string]any{"t": "toast", "msg": c.user.Name + " sekarang temanmu"})
		n, _ := h.st.userName(other)
		h.toUserLocked(me, map[string]any{"t": "toast", "msg": n + " sekarang temanmu"})
	case op == "add":
		h.toUserLocked(other, map[string]any{"t": "toast", "msg": c.user.Name + " ingin berteman. Buka tab Teman."})
		c.sendJSON(map[string]any{"t": "toast", "msg": "Permintaan pertemanan terkirim"})
	}
	h.pushFriendsLocked(me)
	h.pushFriendsLocked(other)
}

// invite mengajak teman ke frekuensi tempat c berada.
func (h *hub) invite(c *client, other string) {
	other = strings.ToLower(strings.TrimSpace(other))
	if !h.st.fr.isFriend(c.user.User, other) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Hanya bisa mengajak teman"})
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !strings.HasPrefix(c.room, "f:") {
		c.sendJSON(map[string]any{"t": "error", "msg": "Masuk ke frekuensi dulu untuk mengajak teman"})
		return
	}
	if time.Since(c.inviteAt) < 3*time.Second {
		return
	}
	c.inviteAt = time.Now()
	if on, _ := h.presenceLocked(other); !on {
		c.sendJSON(map[string]any{"t": "error", "msg": "Temanmu sedang tidak online"})
		return
	}
	h.toUserLocked(other, map[string]any{"t": "invite", "from": c.user.User, "name": c.user.Name, "code": strings.TrimPrefix(c.room, "f:")})
	c.sendJSON(map[string]any{"t": "toast", "msg": "Ajakan terkirim"})
}

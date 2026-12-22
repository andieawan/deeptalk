package main

// Ruang Umum dan ruang frekuensi. Semua orang boleh bicara bersamaan; setiap
// potongan suara diberi nomor pengirim supaya penerima bisa mencampurnya.

import (
	"encoding/binary"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	lobby           = "umum"
	maxTalk         = 2 * time.Minute
	keepRoom        = 30 * time.Minute
	maxHistory      = 150
	maxMembers      = 60 // per frekuensi; Umum tidak dibatasi
	maxLobbyTalkers = 3  // pembicara bersamaan di Umum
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
	hidden   bool
	passFail []time.Time
	net      netState
	session  string
	slowAt   time.Time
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
	default:
		// HP terlalu lambat menerima. Potongan suara boleh dibuang; pesan teks/status tidak,
		// jadi sambungannya diputus supaya HP menyambung ulang dan memuat ulang semuanya.
		if op != opBinary {
			go c.stop()
		}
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
	msgBody
}

type room struct {
	id       string
	members  map[*client]bool
	history  []chatMsg
	emptyAt  time.Time
	owner    string // pembuat frekuensi
	locked   bool   // tidak menerima orang baru (kecuali yang diajak)
	passSalt string
	passHash string // sandi masuk (di-hash), kosong = tanpa sandi
	updated  time.Time
	dirty    bool
	kicked   map[string]bool // dikeluarkan pemilik, tidak bisa masuk lagi
	invited  map[string]bool // diajak teman di dalam, boleh masuk walau dikunci/bersandi
	pinned   string          // id pesan yang disematkan
	slow     int             // mode lambat: jeda chat (detik) untuk anggota biasa
	muted    map[string]bool // dibisukan bicaranya oleh pemilik/admin
}

// canModerate: pemilik frekuensi atau admin (di Umum hanya admin).
func (r *room) canModerate(c *client) bool {
	return c.user.Admin || (r.id != lobby && c.user.User == r.owner)
}

func (r *room) canManage(c *client) bool {
	return r.id != lobby && (c.user.User == r.owner || c.user.Admin)
}

type hub struct {
	media   *mediaStore
	dir     string
	closed  map[string]string // frekuensi yang ditutup admin
	st      *store
	push    *pusher
	mu      sync.Mutex
	rooms   map[string]*room
	clients map[*client]bool
	nextSid uint16
}

func newHub(st *store) *hub {
	h := &hub{dir: st.dir, st: st, rooms: map[string]*room{}, clients: map[*client]bool{}}
	os.MkdirAll(filepath.Join(st.dir, "rooms"), 0700)
	h.loadClosed()
	if r := h.loadRoom(lobby); r != nil {
		h.rooms[lobby] = r
	} else {
		h.rooms[lobby] = newRoom(lobby)
	}
	go func() {
		h.cleanRooms()
		for range time.Tick(time.Hour) {
			h.cleanRooms()
		}
	}()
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
			h.netTickLocked()
			for id, r := range h.rooms {
				h.saveRoomLocked(r)
				if id != lobby && len(r.members) == 0 && time.Since(r.emptyAt) > keepRoom {
					delete(h.rooms, id) // tetap tersimpan di berkas, dimuat lagi saat ada yang masuk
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
	Sid     uint16   `json:"sid"`
	User    string   `json:"user"`
	Name    string   `json:"name"`
	Talking bool     `json:"talking"`
	Deaf    bool     `json:"deaf"`
	Opus    bool     `json:"opus"`
	Color   string   `json:"color"`
	Emoji   string   `json:"emoji,omitempty"`
	Bio     string   `json:"bio,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Admin   bool     `json:"admin,omitempty"`
	Sig     int      `json:"sig"`
	Rtt     int      `json:"rtt,omitempty"`
	Muted   bool     `json:"muted,omitempty"`
	Status  string   `json:"status,omitempty"`
}

func (h *hub) stateLocked(r *room) {
	ms := []member{}
	for c := range r.members {
		ms = append(ms, member{c.sid, c.user.User, c.user.Name, c.talking, c.deaf, c.opus, c.user.colorOr(), c.user.Emoji, c.user.Bio, c.user.Tags, c.user.Admin, c.net.sig, c.net.rtt, r.muted[c.user.User], visibleStatus(c.user.Status)})
	}
	sort.Slice(ms, func(i, j int) bool { return strings.ToLower(ms[i].Name) < strings.ToLower(ms[j].Name) })
	b, _ := json.Marshal(map[string]any{"t": "state", "room": r.id, "members": ms, "owner": r.owner, "locked": r.locked, "haspass": r.passHash != "", "slow": r.slow, "pin": h.pinInfoLocked(r)})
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
	h.pushBlocksLocked(c.user.User)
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

// join masuk ke Umum (code kosong) atau ke frekuensi dengan kode itu. Frekuensi dibuat bila belum ada,
// dan pembuatnya menjadi pemilik.
// make: boleh membuat frekuensi baru bila kode belum ada (hanya dari tombol Buat baru).
func (h *hub) join(c *client, code, pass string, make bool) {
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
	if id != lobby && !make && h.rooms[id] == nil {
		if _, err := os.Stat(roomPath(h.dir, id)); err != nil {
			c.sendJSON(map[string]any{"t": "error", "need": "create", "code": code, "msg": "Frekuensi " + code + " tidak ada atau sudah dihapus"})
			return
		}
	}
	h.joinLocked(c, id, pass)
}

func (h *hub) joinLocked(c *client, id, pass string) {
	if c.room == id {
		return
	}
	if code := strings.TrimPrefix(id, "f:"); id != lobby && h.closed[code] != "" && !c.user.Admin {
		c.sendJSON(map[string]any{"t": "error", "msg": "Frekuensi " + code + " sudah ditutup admin"})
		return
	}
	r := h.rooms[id]
	if r == nil {
		if len(h.rooms) > 1000 {
			c.sendJSON(map[string]any{"t": "error", "msg": "Server penuh, coba lagi nanti"})
			return
		}
		if r = h.loadRoom(id); r == nil {
			r = newRoom(id)
			if id != lobby {
				r.owner = c.user.User
				r.touch()
			}
		}
		h.rooms[id] = r
	}
	if id != lobby && !r.canManage(c) {
		u := c.user.User
		switch {
		case r.kicked[u]:
			c.sendJSON(map[string]any{"t": "error", "msg": "Kamu sudah dikeluarkan dari frekuensi ini"})
			return
		case r.invited[u]:
		case r.locked:
			c.sendJSON(map[string]any{"t": "error", "msg": "Frekuensi ini dikunci pemiliknya. Minta diajak lewat Teman."})
			return
		case r.passHash != "" && !c.passOK(r, pass):
			msg := "Frekuensi ini memakai sandi"
			if pass != "" {
				msg = "Sandi frekuensi salah"
			}
			c.sendJSON(map[string]any{"t": "error", "need": "pass", "code": strings.TrimPrefix(id, "f:"), "msg": msg})
			return
		}
	}
	if id != lobby && len(r.members) >= maxMembers {
		c.sendJSON(map[string]any{"t": "error", "msg": "Frekuensi ini sudah penuh"})
		return
	}
	if c.room != "" {
		h.leaveLocked(c)
	}
	c.room = id
	r.members[c] = true
	hist := []chatMsg{}
	for _, m := range r.history {
		if m.Sys || m.User == c.user.User || !h.st.bl.either(c.user.User, m.User) {
			hist = append(hist, viewRoom(m, c.user.User))
		}
	}
	c.sendJSON(map[string]any{"t": "joined", "room": id, "name": roomName(id), "sid": c.sid, "history": hist})
	if id != lobby {
		h.sysLocked(r, c.user.Name+" bergabung")
	}
	h.stateLocked(r)
	h.notifyFriendsLocked(c.user.User)
}

// ---------- kendali pemilik frekuensi ----------

func (h *hub) manage(c *client, op, user, text string, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[c.room]
	if r == nil || !r.canManage(c) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Hanya pemilik frekuensi yang bisa mengatur"})
		return
	}
	switch op {
	case "lock":
		r.locked = on
		if on {
			h.sysLocked(r, "Frekuensi dikunci, hanya yang diajak bisa masuk")
		} else {
			h.sysLocked(r, "Kunci frekuensi dibuka")
		}
	case "pass":
		text = strings.TrimSpace(text)
		if utf8.RuneCountInString(text) > 32 {
			c.sendJSON(map[string]any{"t": "error", "msg": "Sandi maksimal 32 karakter"})
			return
		}
		r.setPass(text)
		if text != "" {
			h.sysLocked(r, "Frekuensi sekarang memakai sandi")
		} else {
			h.sysLocked(r, "Sandi frekuensi dihapus")
		}
	case "delete":
		code := strings.TrimPrefix(r.id, "f:")
		byAdmin := c.user.User != r.owner
		msg := "Frekuensi " + code + " dihapus pemiliknya"
		if byAdmin {
			msg = "Frekuensi " + code + " ditutup admin"
		}
		h.deleteRoomLocked(r.id, msg, byAdmin, c.user.User)
		if !byAdmin {
			c.sendJSON(map[string]any{"t": "toast", "msg": "Frekuensi " + code + " sudah dihapus. Kodenya bisa dipakai lagi."})
		}
		return
	case "kick":
		user = strings.ToLower(strings.TrimSpace(user))
		if user == r.owner || user == c.user.User {
			return
		}
		name := ""
		for o := range r.members {
			if o.user.User == user {
				name = o.user.Name
				h.leaveQuietLocked(o)
				o.sendJSON(map[string]any{"t": "kicked", "code": strings.TrimPrefix(r.id, "f:"), "msg": "Kamu dikeluarkan dari frekuensi oleh pemiliknya"})
				h.joinLocked(o, lobby, "")
			}
		}
		r.kicked[user] = true
		delete(r.invited, user)
		if name != "" {
			h.sysLocked(r, name+" dikeluarkan")
		}
	default:
		return
	}
	r.touch()
	h.stateLocked(r)
}

// leaveQuietLocked keluar tanpa pesan "keluar" (dipakai saat dikeluarkan).
func (h *hub) leaveQuietLocked(c *client) {
	r := h.rooms[c.room]
	c.talking = false
	c.room = ""
	if r == nil {
		return
	}
	delete(r.members, c)
	if len(r.members) == 0 {
		r.emptyAt = time.Now()
	}
	h.stateLocked(r)
}

// ---------- blokir dan laporan ----------

func (h *hub) pushBlocksLocked(u string) {
	l := []friendInfo{}
	for _, x := range h.st.bl.list(u) {
		if i := h.info(x); i.Name != "" {
			l = append(l, i)
		}
	}
	h.toUserLocked(u, map[string]any{"t": "blocks", "list": l})
}

func (h *hub) block(c *client, other string, on bool) {
	other = strings.ToLower(strings.TrimSpace(other))
	x, ok := h.st.user(other)
	if !ok {
		return
	}
	if on && x.Admin {
		c.sendJSON(map[string]any{"t": "error", "msg": "Admin tidak bisa diblokir"})
		return
	}
	if err := h.st.bl.set(c.user.User, other, on); err != nil {
		c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
		return
	}
	if on {
		h.st.fr.drop(c.user.User, other)
		h.st.dm.erase(c.user.User, other)
		me := c.user.User
		go h.media.removeWhere(func(x mediaMeta) bool {
			return x.Scope == "dm" && ((x.Owner == me && x.Peer == other) || (x.Owner == other && x.Peer == me))
		})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushBlocksLocked(c.user.User)
	h.pushFriendsLocked(c.user.User)
	h.pushFriendsLocked(other)
	msg := "Diblokir. Kalian tidak bisa saling melihat chat atau mendengar suara."
	if !on {
		msg = "Blokir dibuka"
	}
	c.sendJSON(map[string]any{"t": "toast", "msg": msg})
}

func (h *hub) report(c *client, other, reason string) {
	other = strings.ToLower(strings.TrimSpace(other))
	tu, ok := h.st.user(other)
	if !ok || other == c.user.User {
		return
	}
	if tu.Admin {
		c.sendJSON(map[string]any{"t": "error", "msg": "Admin tidak bisa dilaporkan"})
		return
	}
	tn := tu.Name
	reason = cleanText(reason)
	if utf8.RuneCountInString(reason) > 300 {
		reason = string([]rune(reason)[:300])
	}
	h.mu.Lock()
	where := "Umum"
	ev := []string{}
	if r := h.rooms[c.room]; r != nil {
		where = roomName(r.id)
		for i := len(r.history) - 1; i >= 0 && len(ev) < 8; i-- {
			if m := r.history[i]; m.User == other {
				ev = append([]string{time.UnixMilli(m.At).Format("15:04") + " " + m.Text}, ev...)
			}
		}
	}
	h.mu.Unlock()
	err := h.st.rep.add(Report{From: c.user.User, FromName: c.user.Name, Target: other, TargetName: tn, Reason: reason, Where: where, Evidence: ev})
	if err != nil {
		c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
		return
	}
	c.sendJSON(map[string]any{"t": "toast", "msg": "Laporan terkirim ke admin. Terima kasih."})
}

func (h *hub) setTalk(c *client, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.room == "" || c.talking == on {
		return
	}
	if r := h.rooms[c.room]; on && r != nil && r.muted[c.user.User] {
		c.sendJSON(map[string]any{"t": "busy", "msg": "Kamu dibisukan oleh pemilik ruang ini. Chat tetap bisa."})
		return
	}
	if on && c.room == lobby && !c.user.Admin {
		n := 0
		for o := range h.rooms[lobby].members {
			if o.talking {
				n++
			}
		}
		if n >= maxLobbyTalkers {
			c.sendJSON(map[string]any{"t": "busy", "msg": "Umum sedang ramai, sudah 3 orang bicara. Tunggu sebentar atau ajak ngobrol di frekuensi."})
			return
		}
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
	if r == nil || r.muted[c.user.User] {
		return
	}
	b := make([]byte, 2+len(p))
	binary.BigEndian.PutUint16(b, c.sid)
	copy(b[2:], p)
	for o := range r.members {
		if o != c && !o.deaf && !h.st.bl.either(c.user.User, o.user.User) {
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

func (h *hub) chat(c *client, text string, once bool, reply string) {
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
	if !c.rateOK(now) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pelan-pelan, tunggu beberapa detik"})
		return
	}
	if !h.slowOK(c, r) {
		return
	}
	m := chatMsg{T: "chat", User: c.user.User, Name: c.user.Name, Text: text, At: now.UnixMilli(), msgBody: msgBody{ID: randHex(8), Once: once, Reply: h.roomReplyLocked(r, reply)}}
	h.postLocked(r, m)
	h.mentionsLocked(r, c, m)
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
	Color  string `json:"color"`
	Emoji  string `json:"emoji,omitempty"`
	Push   bool   `json:"push,omitempty"` // bisa diajak lewat notifikasi walau offline
	Unread int    `json:"unread,omitempty"`
	Status string `json:"status,omitempty"`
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
	x, ok := h.st.user(u)
	if !ok {
		return friendInfo{User: u}
	}
	return friendInfo{User: u, Name: x.Name, Color: x.colorOr(), Emoji: x.Emoji}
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
		if st := h.st.status(f); st == "hidden" {
			i.Online, i.Where = false, "" // tak terlihat: tampak offline bagi teman
		} else if i.Online {
			i.Status = st
		}
		i.Push = h.push != nil && h.push.has(f)
		i.Unread = h.st.dm.unreadFrom(u, f)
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
	if (op == "add" || op == "accept") && h.st.bl.either(me, other) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Tidak bisa berteman dengan orang ini"})
		return
	}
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
		h.pushLocked(other, "Teman baru", c.user.Name+" menerima pertemananmu", "/", "friend-"+me, 86400)
		n, _ := h.st.userName(other)
		h.toUserLocked(me, map[string]any{"t": "toast", "msg": n + " sekarang temanmu"})
	case op == "add":
		h.toUserLocked(other, map[string]any{"t": "toast", "msg": c.user.Name + " ingin berteman. Buka tab Teman."})
		h.pushLocked(other, "Permintaan pertemanan", c.user.Name+" ingin berteman denganmu", "/?tab=teman", "req-"+me, 7*86400)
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
	code := strings.TrimPrefix(c.room, "f:")
	on, _ := h.presenceLocked(other)
	canPush := h.push != nil && h.push.has(other)
	if !on && !canPush {
		c.sendJSON(map[string]any{"t": "error", "msg": "Temanmu sedang tidak online dan belum menyalakan notifikasi"})
		return
	}
	if r := h.rooms[c.room]; r != nil {
		r.invited[other] = true
	}
	h.toUserLocked(other, map[string]any{"t": "invite", "from": c.user.User, "name": c.user.Name, "code": code})
	h.pushLocked(other, c.user.Name+" mengajakmu ngobrol", "Ketuk untuk gabung ke frekuensi "+code, "/?f="+url.QueryEscape(code), "inv-"+c.user.User, 600)
	if on {
		c.sendJSON(map[string]any{"t": "toast", "msg": "Ajakan terkirim"})
	} else {
		c.sendJSON(map[string]any{"t": "toast", "msg": "Temanmu sedang offline, ajakan dikirim sebagai notifikasi"})
	}
}

// away: akun tidak membuka aplikasi (tidak tersambung, atau semua tab di latar belakang).
func (h *hub) awayLocked(u string) bool {
	for c := range h.clients {
		if c.user.User == u && !c.hidden {
			return false
		}
	}
	return true
}

func (h *hub) pushLocked(u, title, body, url, tag string, ttl int) {
	if h.push == nil || !h.awayLocked(u) || h.st.status(u) == "dnd" {
		return
	}
	h.push.notify(u, map[string]any{"title": title, "body": body, "url": url, "tag": tag}, ttl)
}

func (h *hub) setHidden(c *client, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c.hidden = on
}

// passOK memeriksa sandi frekuensi, dibatasi 5 percobaan salah per menit per sambungan.
func (c *client) passOK(r *room, pass string) bool {
	now := time.Now()
	l := c.passFail[:0]
	for _, t := range c.passFail {
		if now.Sub(t) < time.Minute {
			l = append(l, t)
		}
	}
	c.passFail = l
	if pass == "" {
		return false
	}
	if len(l) >= 5 {
		return false
	}
	if r.checkPass(pass) {
		return true
	}
	c.passFail = append(c.passFail, now)
	return false
}

// kickExcept memutus semua sambungan akun kecuali yang memakai sesi keep (setelah ganti sandi).
func (h *hub) kickExcept(user, keep string) {
	h.mu.Lock()
	l := []*client{}
	for c := range h.clients {
		if c.user.User == user && c.session != keep {
			l = append(l, c)
		}
	}
	h.mu.Unlock()
	for _, c := range l {
		c.sendJSON(map[string]any{"t": "error", "msg": "Sandi akun ini diganti. Silakan masuk lagi."})
		c.stop()
	}
}

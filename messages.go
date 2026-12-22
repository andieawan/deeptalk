package main

// Pesan: teks, gambar, suara; bisa diedit, dihapus, dan "sekali lihat".
// Berlaku untuk chat ruang (Umum/frekuensi) dan pesan pribadi.

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type msgBody struct {
	ID      string              `json:"id,omitempty"`
	Kind    string              `json:"kind,omitempty"` // "" teks, "image", "voice"
	Media   string              `json:"media,omitempty"`
	Dur     float64             `json:"dur,omitempty"`
	W       int                 `json:"w,omitempty"`
	H       int                 `json:"h,omitempty"`
	Once    bool                `json:"once,omitempty"`
	Edited  bool                `json:"edited,omitempty"`
	Deleted bool                `json:"deleted,omitempty"`
	Viewed  []string            `json:"viewed,omitempty"` // hanya disimpan di server, tidak dikirim
	Opened  bool                `json:"opened,omitempty"` // untuk penerima: sudah dibuka
	Opens   int                 `json:"opens,omitempty"`  // untuk pengirim: berapa orang sudah membuka
	Reply   *replyRef           `json:"reply,omitempty"`
	Reacts  map[string][]string `json:"reacts,omitempty"`
}

type replyRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Snip string `json:"snip"`
}

// view menyiapkan pesan untuk dilihat seseorang: isi sekali lihat dan pesan terhapus disembunyikan.
func view(b msgBody, text, sender, viewer string) (msgBody, string) {
	if b.Deleted {
		return msgBody{ID: b.ID, Deleted: true}, ""
	}
	if len(b.Reacts) > 0 { // salinan supaya aman dikirim
		r := make(map[string][]string, len(b.Reacts))
		for k, v := range b.Reacts {
			r[k] = append([]string(nil), v...)
		}
		b.Reacts = r
	}
	if b.Once {
		text = ""
		b.Opened = slices.Contains(b.Viewed, viewer)
		if viewer == sender {
			b.Opens = len(b.Viewed)
		}
	}
	b.Viewed = nil
	return b, text
}

func viewRoom(m chatMsg, viewer string) chatMsg {
	m.msgBody, m.Text = view(m.msgBody, m.Text, m.User, viewer)
	return m
}

func viewDM(m dmMsg, viewer string) dmMsg {
	m.msgBody, m.Text = view(m.msgBody, m.Text, m.From, viewer)
	return m
}

// ---------- ruang ----------

// postLocked menambah pesan ke ruang dan mengirimnya ke anggota (disesuaikan per penerima).
func (h *hub) postLocked(r *room, m chatMsg) {
	r.history = append(r.history, m)
	r.touch()
	if len(r.history) > maxHistory {
		old := r.history[:len(r.history)-maxHistory]
		for _, x := range old {
			if x.Media != "" {
				go h.media.remove(x.Media)
			}
		}
		r.history = r.history[len(r.history)-maxHistory:]
	}
	h.broadcastMsgLocked(r, m, "chat")
}

func (h *hub) broadcastMsgLocked(r *room, m chatMsg, t string) {
	for o := range r.members {
		if o.user.User == m.User || !h.st.bl.either(m.User, o.user.User) {
			v := viewRoom(m, o.user.User)
			v.T = t
			b, _ := json.Marshal(v)
			o.send(opText, b)
		}
	}
}

func (h *hub) findMsgLocked(r *room, id string) int {
	if id == "" {
		return -1
	}
	for i := range r.history {
		if r.history[i].ID == id {
			return i
		}
	}
	return -1
}

// roomByID mengambil ruang dari memori atau berkas.
func (h *hub) roomByIDLocked(id string) *room {
	if r := h.rooms[id]; r != nil {
		return r
	}
	if r := h.loadRoom(id); r != nil {
		h.rooms[id] = r
		r.emptyAt = time.Now()
		return r
	}
	return nil
}

func (h *hub) inRoomLocked(user, id string) bool {
	for c := range h.clients {
		if c.user.User == user && c.room == id {
			return true
		}
	}
	return false
}

// ---------- operasi pesan lewat websocket ----------

type msgOp struct {
	Scope, With, ID, Text string // Scope "room" (ruang tempat klien berada) atau "dm" (With = teman)
	Once                  bool
}

func (h *hub) msgEdit(c *client, op msgOp) {
	text := cleanText(op.Text)
	if text == "" {
		return
	}
	if op.Scope == "dm" {
		other := strings.ToLower(op.With)
		m, err := h.st.dm.update(c.user.User, other, op.ID, func(m *dmMsg) error {
			if m.From != c.user.User {
				return errors.New("hanya pesan sendiri yang bisa diedit")
			}
			if m.Deleted || m.Once || m.Kind != "" {
				return errors.New("pesan ini tidak bisa diedit")
			}
			m.Text, m.Edited = text, true
			return nil
		})
		h.dmUpdated(c, other, m, err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[c.room]
	i := -1
	if r != nil {
		i = h.findMsgLocked(r, op.ID)
	}
	if i < 0 {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan tidak ditemukan"})
		return
	}
	m := &r.history[i]
	if m.User != c.user.User || m.Deleted || m.Once || m.Kind != "" {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan ini tidak bisa diedit"})
		return
	}
	m.Text, m.Edited = text, true
	r.touch()
	h.broadcastMsgLocked(r, *m, "msg_upd")
}

func (h *hub) msgDelete(c *client, op msgOp) {
	if op.Scope == "dm" {
		other := strings.ToLower(op.With)
		media := ""
		m, err := h.st.dm.update(c.user.User, other, op.ID, func(m *dmMsg) error {
			if m.From != c.user.User {
				return errors.New("hanya pesan sendiri yang bisa dihapus")
			}
			media = m.Media
			m.msgBody = msgBody{ID: m.ID, Deleted: true}
			m.Text = ""
			return nil
		})
		if err == nil && media != "" {
			h.media.remove(media)
		}
		h.dmUpdated(c, other, m, err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[c.room]
	i := -1
	if r != nil {
		i = h.findMsgLocked(r, op.ID)
	}
	if i < 0 {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan tidak ditemukan"})
		return
	}
	m := &r.history[i]
	// pengirim, pemilik frekuensi, atau admin boleh menghapus
	if m.User != c.user.User && !c.user.Admin && !(r.id != lobby && r.owner == c.user.User) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Hanya pengirim, pemilik frekuensi, atau admin yang bisa menghapus"})
		return
	}
	if m.Media != "" {
		go h.media.remove(m.Media)
	}
	m.msgBody = msgBody{ID: m.ID, Deleted: true}
	m.Text = ""
	r.touch()
	h.broadcastMsgLocked(r, *m, "msg_upd")
}

// reveal membuka teks sekali lihat untuk satu orang, satu kali.
func (h *hub) reveal(c *client, op msgOp) {
	me := c.user.User
	if op.Scope == "dm" {
		other := strings.ToLower(op.With)
		text := ""
		m, err := h.st.dm.update(me, other, op.ID, func(m *dmMsg) error {
			if !m.Once || m.Kind != "" || m.Deleted {
				return errors.New("pesan tidak bisa dibuka")
			}
			if m.From == me {
				return errors.New("pesan sekali lihat hanya bisa dibuka penerima")
			}
			if slices.Contains(m.Viewed, me) {
				return errors.New("pesan ini sudah pernah kamu buka")
			}
			m.Viewed = append(m.Viewed, me)
			text = m.Text
			m.Text = "" // hanya satu penerima: isinya dibuang setelah dibuka
			return nil
		})
		if err != nil {
			c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
			return
		}
		c.sendJSON(map[string]any{"t": "revealed", "id": op.ID, "text": text})
		h.dmUpdated(c, other, m, nil)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[c.room]
	i := -1
	if r != nil {
		i = h.findMsgLocked(r, op.ID)
	}
	if i < 0 {
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan tidak ditemukan"})
		return
	}
	m := &r.history[i]
	switch {
	case !m.Once || m.Kind != "" || m.Deleted:
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan tidak bisa dibuka"})
		return
	case m.User == me:
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan sekali lihat hanya bisa dibuka penerima"})
		return
	case slices.Contains(m.Viewed, me):
		c.sendJSON(map[string]any{"t": "error", "msg": "Pesan ini sudah pernah kamu buka"})
		return
	}
	m.Viewed = append(m.Viewed, me)
	r.touch()
	c.sendJSON(map[string]any{"t": "revealed", "id": op.ID, "text": m.Text})
	h.broadcastMsgLocked(r, *m, "msg_upd")
}

// dmUpdated mengirim pesan pribadi yang berubah ke kedua pihak.
func (h *hub) dmUpdated(c *client, other string, m dmMsg, err error) {
	if err != nil {
		c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
		return
	}
	me := c.user.User
	h.mu.Lock()
	defer h.mu.Unlock()
	h.toUserLocked(me, map[string]any{"t": "dm_upd", "with": other, "msg": viewDM(m, me)})
	h.toUserLocked(other, map[string]any{"t": "dm_upd", "with": me, "msg": viewDM(m, other)})
}

// ---------- pesan pribadi: ubah satu pesan ----------

var errNoMsg = errors.New("pesan tidak ditemukan")

func (d *dms) update(a, b, id string, fn func(*dmMsg) error) (dmMsg, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id == "" {
		return dmMsg{}, errNoMsg
	}
	k := pairKey(a, b)
	l := d.loadLocked(k)
	for i := range l {
		if l[i].ID == id {
			if err := fn(&l[i]); err != nil {
				return dmMsg{}, err
			}
			d.cache[k] = l
			if err := writeJSON(filepath.Join(d.dir, k+".json"), l); err != nil {
				return dmMsg{}, errors.New("gagal menyimpan")
			}
			return l[i], nil
		}
	}
	return dmMsg{}, errNoMsg
}

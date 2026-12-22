package main

// Fitur sosial: balas pesan, reaksi, sematkan, bisukan bicara, mode lambat, @sebut,
// sedang mengetik, tanda dibaca (✓✓), dan status (online/sibuk/jangan ganggu/tak terlihat).

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var reactions = []string{"👍", "❤️", "😂", "😮", "😢", "🙏"}

var reMention = regexp.MustCompile(`@([a-z0-9._-]{3,32})`)

// snippet: ringkasan pesan untuk kutipan balasan dan pesan tersemat.
func snippet(kind, text string, once, deleted bool) string {
	switch {
	case deleted:
		return "Pesan dihapus"
	case once:
		return "🔥 Sekali lihat"
	case kind == "image":
		if text != "" {
			return "📷 " + cut(text, 60)
		}
		return "📷 Foto"
	case kind == "voice":
		return "🎤 Pesan suara"
	}
	return cut(text, 80)
}

func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// ---------- balas ----------

func (h *hub) roomReplyLocked(r *room, id string) *replyRef {
	if i := h.findMsgLocked(r, id); i >= 0 {
		m := r.history[i]
		return &replyRef{ID: m.ID, Name: m.Name, Snip: snippet(m.Kind, m.Text, m.Once, m.Deleted)}
	}
	return nil
}

func (h *hub) dmReply(a, b, id string) *replyRef {
	if id == "" {
		return nil
	}
	for _, m := range h.st.dm.history(a, b) {
		if m.ID == id {
			n, _ := h.st.userName(m.From)
			return &replyRef{ID: m.ID, Name: n, Snip: snippet(m.Kind, m.Text, m.Once, m.Deleted)}
		}
	}
	return nil
}

// ---------- reaksi ----------

func toggleReact(b *msgBody, user, emoji string) error {
	if !slices.Contains(reactions, emoji) {
		return errors.New("reaksi tidak dikenal")
	}
	if b.Deleted {
		return errors.New("pesan sudah dihapus")
	}
	if b.Reacts == nil {
		b.Reacts = map[string][]string{}
	}
	l := b.Reacts[emoji]
	if i := slices.Index(l, user); i >= 0 {
		l = slices.Delete(l, i, i+1)
	} else {
		// satu orang satu reaksi per pesan (seperti WhatsApp): hapus reaksi lain miliknya
		for k, v := range b.Reacts {
			if j := slices.Index(v, user); j >= 0 {
				b.Reacts[k] = slices.Delete(v, j, j+1)
				if len(b.Reacts[k]) == 0 {
					delete(b.Reacts, k)
				}
			}
		}
		l = append(b.Reacts[emoji], user)
	}
	if len(l) == 0 {
		delete(b.Reacts, emoji)
	} else {
		b.Reacts[emoji] = l
	}
	return nil
}

func (h *hub) react(c *client, op msgOp) {
	me := c.user.User
	if op.Scope == "dm" {
		other := strings.ToLower(op.With)
		if !h.st.fr.isFriend(me, other) {
			return
		}
		m, err := h.st.dm.update(me, other, op.ID, func(m *dmMsg) error { return toggleReact(&m.msgBody, me, op.Text) })
		h.dmUpdated(c, other, m, err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[c.room]
	if r == nil {
		return
	}
	i := h.findMsgLocked(r, op.ID)
	if i < 0 {
		return
	}
	if err := toggleReact(&r.history[i].msgBody, me, op.Text); err != nil {
		c.sendJSON(map[string]any{"t": "error", "msg": err.Error()})
		return
	}
	r.touch()
	h.broadcastMsgLocked(r, r.history[i], "msg_upd")
}

// ---------- sematkan, bisukan bicara, mode lambat ----------

func (h *hub) pinInfoLocked(r *room) any {
	if r.pinned == "" {
		return nil
	}
	i := h.findMsgLocked(r, r.pinned)
	if i < 0 || r.history[i].Deleted {
		return nil
	}
	m := r.history[i]
	return map[string]string{"id": m.ID, "name": m.Name, "snip": snippet(m.Kind, m.Text, m.Once, false)}
}

func (h *hub) moderate(c *client, op, user, id string, n int, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rooms[c.room]
	if r == nil || !r.canModerate(c) {
		c.sendJSON(map[string]any{"t": "error", "msg": "Hanya pemilik frekuensi atau admin yang bisa"})
		return
	}
	switch op {
	case "pin":
		if id != "" && h.findMsgLocked(r, id) < 0 {
			return
		}
		r.pinned = id
		if id != "" {
			h.sysLocked(r, c.user.Name+" menyematkan pesan")
		}
	case "mute":
		user = strings.ToLower(user)
		if user == c.user.User || user == r.owner || h.st.isAdmin(user) {
			return
		}
		if on {
			r.muted[user] = true
		} else {
			delete(r.muted, user)
		}
		for o := range r.members {
			if o.user.User == user {
				if on && o.talking {
					o.talking = false
					h.talkLocked(o)
				}
				msg := "Kamu dibisukan di ruang ini: tidak bisa bicara, chat tetap bisa"
				if !on {
					msg = "Kamu bisa bicara lagi di ruang ini"
				}
				o.sendJSON(map[string]any{"t": "toast", "msg": msg})
			}
		}
	case "slow":
		if !slices.Contains([]int{0, 3, 5, 10, 30, 60}, n) {
			return
		}
		if r.id == lobby && n == 0 {
			n = 3
		}
		r.slow = n
		if n > 0 {
			h.sysLocked(r, "Mode lambat: satu pesan tiap "+itoa(n)+" detik")
		} else {
			h.sysLocked(r, "Mode lambat dimatikan")
		}
	default:
		return
	}
	r.touch()
	h.stateLocked(r)
}

// slowOK: mode lambat untuk anggota biasa (dipanggil dengan h.mu terkunci).
func (h *hub) slowOK(c *client, r *room) bool {
	if r.slow <= 0 || r.canModerate(c) {
		return true
	}
	wait := time.Duration(r.slow)*time.Second - time.Since(c.slowAt)
	if wait > 0 {
		c.sendJSON(map[string]any{"t": "error", "msg": "Mode lambat: tunggu " + itoa(int(wait.Seconds())+1) + " detik lagi"})
		return false
	}
	c.slowAt = time.Now()
	return true
}

// ---------- @sebut ----------

func (h *hub) mentionsLocked(r *room, from *client, m chatMsg) {
	if m.Text == "" || m.Once {
		return
	}
	seen := map[string]bool{}
	for _, g := range reMention.FindAllStringSubmatch(strings.ToLower(m.Text), 5) {
		u := g[1]
		if seen[u] || u == from.user.User || h.st.bl.either(from.user.User, u) {
			continue
		}
		seen[u] = true
		if !h.inRoomLocked(u, r.id) {
			continue
		}
		h.toUserLocked(u, map[string]any{"t": "mention", "from": from.user.Name, "room": r.id, "text": cut(m.Text, 100)})
		url := "/"
		if r.id != lobby {
			url = "/?f=" + strings.TrimPrefix(r.id, "f:")
		}
		h.pushLocked(u, from.user.Name+" menyebutmu", cut(m.Text, 120), url, "mention-"+r.id, 3600)
	}
}

// ---------- sedang mengetik & tanda dibaca (pesan pribadi) ----------

func (h *hub) typing(c *client, other string) {
	other = strings.ToLower(other)
	if !h.st.fr.isFriend(c.user.User, other) || h.st.bl.either(c.user.User, other) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.toUserLocked(other, map[string]any{"t": "typing", "from": c.user.User})
}

func (d *dms) markSeen(reader, peer string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen == nil {
		d.seen = map[string]map[string]int64{}
	}
	if d.seen[reader] == nil {
		d.seen[reader] = map[string]int64{}
	}
	now := time.Now().UnixMilli()
	d.seen[reader][peer] = now
	writeJSON(filepath.Join(d.dir, "seen.json"), d.seen)
	return now
}

func (d *dms) seenAt(reader, peer string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seen[reader][peer]
}

// ---------- status ----------

var statuses = []string{"", "sibuk", "dnd", "hidden"}

func visibleStatus(s string) string {
	if s == "hidden" {
		return ""
	}
	return s
}

func (s *store) status(u string) string {
	if x, ok := s.user(u); ok {
		return x.Status
	}
	return ""
}

func (h *hub) setStatus(c *client, st string) {
	if !slices.Contains(statuses, st) {
		return
	}
	s := h.st
	s.mu.Lock()
	u := s.users[c.user.User]
	if u == nil {
		s.mu.Unlock()
		return
	}
	u.Status = st
	s.saveUsers()
	nu := *u
	s.mu.Unlock()
	h.profileChanged(nu)
	b, _ := json.Marshal(map[string]any{"t": "me", "status": st})
	h.mu.Lock()
	for o := range h.clients {
		if o.user.User == nu.User {
			o.send(opText, b)
		}
	}
	h.mu.Unlock()
}

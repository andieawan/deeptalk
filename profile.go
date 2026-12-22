package main

// Profil: nama tampilan, warna avatar, emoji, bio singkat, dan minat (untuk mencari teman sefrekuensi).

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	profileColors = []string{"#2f363c", "#c0392b", "#d35400", "#b7950b", "#27ae60", "#16a085", "#2980b9", "#8e44ad", "#c2185b", "#6d4c41"}
	profileEmojis = []string{"", "😎", "🎮", "🎧", "🎨", "📷", "⚽", "🏸", "🎸", "📚", "💻", "🍜", "☕", "🐱", "🐶", "🌙", "🔥", "🌸", "🚀", "🏍️", "🎤", "🧩", "🌊", "⭐"}
	interests     = []string{"Game", "Musik", "Film", "Anime", "K-Pop", "Olahraga", "Sepak bola", "Badminton", "Desain", "Fotografi", "Video", "Gambar", "Coding", "Teknologi", "Otomotif", "Kuliner", "Masak", "Jalan-jalan", "Buku", "Bisnis", "Belajar", "Agama", "Hewan", "Tanaman"}
)

const maxTags = 5

func (s *store) setProfile(user, name, color, emoji, bio string, tags []string) (*User, error) {
	name = cleanName(name)
	bio = strings.Join(strings.Fields(strings.ToValidUTF8(bio, "")), " ")
	switch {
	case utf8.RuneCountInString(name) < 2:
		return nil, errors.New("nama tampilan minimal 2 huruf")
	case reservedName(name) && !s.isAdmin(user):
		return nil, errReserved
	case utf8.RuneCountInString(bio) > 150:
		return nil, errors.New("bio maksimal 150 karakter")
	case !slices.Contains(profileColors, color):
		return nil, errors.New("warna tidak dikenal")
	case !slices.Contains(profileEmojis, emoji):
		return nil, errors.New("emoji tidak dikenal")
	case len(tags) > maxTags:
		return nil, errors.New("pilih paling banyak 5 minat")
	}
	clean := []string{}
	for _, t := range tags {
		if !slices.Contains(interests, t) {
			return nil, errors.New("minat tidak dikenal: " + t)
		}
		if !slices.Contains(clean, t) {
			clean = append(clean, t)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[user]
	if u == nil {
		return nil, errors.New("akun tidak ada")
	}
	u.Name, u.Color, u.Emoji, u.Bio, u.Tags = name, color, emoji, bio, clean
	if err := s.saveUsers(); err != nil {
		return nil, err
	}
	c := *u
	return &c, nil
}

func (s *store) user(u string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x := s.users[u]; x != nil {
		return *x, true
	}
	return User{}, false
}

func profileJSON(u *User) map[string]any {
	tags := u.Tags
	if tags == nil {
		tags = []string{}
	}
	return map[string]any{"user": u.User, "name": u.Name, "admin": u.Admin, "color": u.colorOr(), "emoji": u.Emoji, "bio": u.Bio, "tags": tags, "status": u.Status}
}

func (u *User) colorOr() string {
	if u.Color == "" {
		return profileColors[0]
	}
	return u.Color
}

func (a *app) profile(w http.ResponseWriter, r *http.Request) {
	u := a.me(r)
	if u == nil {
		fail(w, 401, "belum masuk")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJ(w, 200, map[string]any{"me": profileJSON(u), "colors": profileColors, "emojis": profileEmojis, "interests": interests})
	case http.MethodPost:
		if !sameOrigin(r) {
			fail(w, 403, "asal permintaan tidak sah")
			return
		}
		var in struct {
			Name, Color, Emoji, Bio string
			Tags                    []string
		}
		if decode(r, &in) != nil {
			fail(w, 400, "data tidak valid")
			return
		}
		nu, err := a.st.setProfile(u.User, in.Name, in.Color, in.Emoji, in.Bio, in.Tags)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		a.hub.profileChanged(*nu)
		writeJ(w, 200, profileJSON(nu))
	default:
		fail(w, 405, "tidak diizinkan")
	}
}

// profileChanged memperbarui salinan data akun di semua sambungan dan memberi tahu ruang serta teman.
func (h *hub) profileChanged(u User) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rooms := map[*room]bool{}
	for c := range h.clients {
		if c.user.User == u.User {
			c.user = u
			if r := h.rooms[c.room]; r != nil {
				rooms[r] = true
			}
		}
	}
	for r := range rooms {
		h.stateLocked(r)
	}
	h.notifyFriendsLocked(u.User)
}

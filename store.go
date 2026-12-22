package main

// Akun, sesi, dan kanal disimpan sebagai berkas JSON di folder data.

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type User struct {
	User   string   `json:"user"`
	Name   string   `json:"name"`
	Salt   string   `json:"salt"`
	Hash   string   `json:"hash"`
	Admin  bool     `json:"admin"`
	Banned bool     `json:"banned,omitempty"`
	Color  string   `json:"color,omitempty"`
	Emoji  string   `json:"emoji,omitempty"`
	Bio    string   `json:"bio,omitempty"`
	Tags   []string `json:"tags,omitempty"`
	Status string   `json:"status,omitempty"`
}

type session struct {
	User    string    `json:"user"`
	Expires time.Time `json:"expires"`
}

type store struct {
	dir      string
	mu       sync.Mutex
	users    map[string]*User
	sessions map[string]session
	fr       *friends
	bl       *blocks
	rep      *reports
	dm       *dms
	admins   atomic.Value
}

var (
	reUser = regexp.MustCompile(`^[a-z0-9._-]{3,32}$`)
	reFreq = regexp.MustCompile(`^[a-z0-9.-]{3,16}$`)
)

const sessionAge = 30 * 24 * time.Hour

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func hashPass(pass, salt string) string {
	s, _ := hex.DecodeString(salt)
	k, _ := pbkdf2.Key(sha256.New, pass, s, 120000, 32)
	return hex.EncodeToString(k)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// openStore memuat data. Bila belum ada akun, dibuat admin dengan sandi acak yang dikembalikan.
func openStore(dir string) (*store, string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, "", err
	}
	s := &store{dir: dir, users: map[string]*User{}, sessions: map[string]session{}}
	var us []*User
	if err := readJSON(filepath.Join(dir, "users.json"), &us); err != nil && !os.IsNotExist(err) {
		return nil, "", err
	}
	for _, u := range us {
		s.users[u.User] = u
	}
	readJSON(filepath.Join(dir, "sessions.json"), &s.sessions)
	s.refreshAdminsLocked()
	s.fr = openFriends(dir)
	s.bl = openBlocks(dir)
	s.bl.admins = s.isAdmin
	s.rep = openReports(dir)
	s.dm = openDMs(dir)
	first := ""
	if len(s.users) == 0 {
		first = randHex(6)
		salt := randHex(16)
		s.users["admin"] = &User{User: "admin", Name: "Admin", Salt: salt, Hash: hashPass(first, salt), Admin: true}
		s.refreshAdminsLocked()
		if err := s.saveUsers(); err != nil {
			return nil, "", err
		}
	}
	return s, first, nil
}

func (s *store) saveUsers() error {
	l := make([]*User, 0, len(s.users))
	for _, u := range s.users {
		l = append(l, u)
	}
	sort.Slice(l, func(i, j int) bool { return l[i].User < l[j].User })
	return writeJSON(filepath.Join(s.dir, "users.json"), l)
}
func (s *store) saveSessions() error {
	return writeJSON(filepath.Join(s.dir, "sessions.json"), s.sessions)
}

func (s *store) login(user, pass string) (string, *User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[strings.ToLower(strings.TrimSpace(user))]
	if u == nil {
		hashPass(pass, "00") // waktu respons tetap mirip
		return "", nil
	}
	if !hmac.Equal([]byte(hashPass(pass, u.Salt)), []byte(u.Hash)) {
		return "", nil
	}
	if u.Banned {
		c := *u
		return "", &c
	}
	tok := randHex(32)
	s.sessions[tok] = session{u.User, time.Now().Add(sessionAge)}
	for k, v := range s.sessions {
		if time.Now().After(v.Expires) {
			delete(s.sessions, k)
		}
	}
	s.saveSessions()
	c := *u
	return tok, &c
}

func (s *store) bySession(tok string) *User {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.sessions[tok]
	if !ok || time.Now().After(v.Expires) {
		return nil
	}
	u := s.users[v.User]
	if u == nil || u.Banned {
		return nil
	}
	c := *u
	return &c
}

func (s *store) logout(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, tok)
	s.saveSessions()
}

func (s *store) listUsers() []User {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := []User{}
	for _, u := range s.users {
		l = append(l, User{User: u.User, Name: u.Name, Admin: u.Admin, Banned: u.Banned})
	}
	sort.Slice(l, func(i, j int) bool { return l[i].User < l[j].User })
	return l
}

func cleanName(n string) string {
	n = strings.Join(strings.Fields(n), " ")
	if r := []rune(n); len(r) > 40 {
		n = string(r[:40])
	}
	return n
}

// newSession membuat sesi untuk akun yang baru didaftarkan.
func (s *store) newSession(user string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok := randHex(32)
	s.sessions[tok] = session{user, time.Now().Add(sessionAge)}
	s.saveSessions()
	return tok
}

func (s *store) addUser(user, name, pass string, admin bool) error {
	user = strings.ToLower(strings.TrimSpace(user))
	name = cleanName(name)
	if !reUser.MatchString(user) {
		return errors.New("nama akun 3-32 karakter: huruf kecil, angka, titik, minus, garis bawah")
	}
	if name == "" {
		return errors.New("nama tampilan wajib diisi")
	}
	if !admin && reservedName(name) {
		return errReserved
	}
	if len(pass) < 6 {
		return errors.New("sandi minimal 6 karakter")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.users[user] != nil {
		return errors.New("akun sudah ada")
	}
	salt := randHex(16)
	s.users[user] = &User{User: user, Name: name, Salt: salt, Hash: hashPass(pass, salt), Admin: admin}
	s.refreshAdminsLocked()
	return s.saveUsers()
}

// setPass mengganti sandi dan mencabut semua sesi akun itu kecuali keep (sesi yang sedang dipakai).
func (s *store) setPass(user, pass, keep string) error {
	if len(pass) < 6 {
		return errors.New("sandi minimal 6 karakter")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[user]
	if u == nil {
		return errors.New("akun tidak ada")
	}
	u.Salt = randHex(16)
	u.Hash = hashPass(pass, u.Salt)
	for k, v := range s.sessions {
		if v.User == user && k != keep {
			delete(s.sessions, k)
		}
	}
	s.saveSessions()
	return s.saveUsers()
}

func (s *store) checkPass(user, pass string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[user]
	return u != nil && hmac.Equal([]byte(hashPass(pass, u.Salt)), []byte(u.Hash))
}

// delUser juga menghapus semua sesinya.
func (s *store) delUser(user string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[user]
	if u == nil {
		return errors.New("akun tidak ada")
	}
	if u.Admin {
		n := 0
		for _, x := range s.users {
			if x.Admin {
				n++
			}
		}
		if n <= 1 {
			return errors.New("admin terakhir tidak boleh dihapus")
		}
	}
	delete(s.users, user)
	s.refreshAdminsLocked()
	s.fr.forget(user)
	s.bl.forget(user)
	s.dm.forget(user)
	for k, v := range s.sessions {
		if v.User == user {
			delete(s.sessions, k)
		}
	}
	s.saveSessions()
	return s.saveUsers()
}

func (s *store) userName(u string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x := s.users[u]; x != nil {
		return x.Name, true
	}
	return "", false
}

var errReserved = errors.New("nama tampilan itu dicadangkan untuk admin, pilih nama lain")

// reservedName: nama yang bisa dipakai untuk menyamar sebagai pengelola.
func reservedName(n string) bool {
	l := strings.ToLower(strings.ReplaceAll(n, " ", ""))
	for _, w := range []string{"admin", "administrator", "moderator", "walkie", "sistem", "system"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

// daftar admin disalin ke peta baca-saja supaya pengecekan per potongan suara murah (tanpa kunci).
func (s *store) refreshAdminsLocked() {
	m := map[string]bool{}
	for k, u := range s.users {
		if u.Admin {
			m[k] = true
		}
	}
	s.admins.Store(m)
}

func (s *store) isAdmin(u string) bool {
	m, _ := s.admins.Load().(map[string]bool)
	return m[u]
}

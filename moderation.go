package main

// Blokir antar pengguna, laporan ke admin, dan blokir akun oleh admin.

import (
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ---------- blokir antar pengguna ----------

type blocks struct {
	admins func(string) bool
	mu     sync.RWMutex
	path   string
	m      map[string]map[string]bool // pemblokir -> yang diblokir
}

func openBlocks(dir string) *blocks {
	b := &blocks{path: filepath.Join(dir, "blocks.json"), m: map[string]map[string]bool{}}
	var d map[string][]string
	readJSON(b.path, &d)
	for u, l := range d {
		for _, x := range l {
			if b.m[u] == nil {
				b.m[u] = map[string]bool{}
			}
			b.m[u][x] = true
		}
	}
	return b
}

func (b *blocks) saveLocked() {
	d := map[string][]string{}
	for u, m := range b.m {
		if len(m) > 0 {
			d[u] = keys(m)
		}
	}
	writeJSON(b.path, d)
}

func (b *blocks) set(by, who string, on bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if on {
		if by == who {
			return errors.New("tidak bisa memblokir diri sendiri")
		}
		if len(b.m[by]) >= 500 {
			return errors.New("daftar blokir sudah penuh")
		}
		if b.m[by] == nil {
			b.m[by] = map[string]bool{}
		}
		b.m[by][who] = true
	} else {
		delete(b.m[by], who)
	}
	b.saveLocked()
	return nil
}

// either: salah satu memblokir yang lain. Blokir berlaku dua arah supaya
// orang yang diblokir juga tidak bisa melihat atau mengganggu pemblokir.
func (b *blocks) either(x, y string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.admins != nil && (b.admins(x) || b.admins(y)) {
		return false // admin selalu bisa melihat dan didengar, blokir lama terhadap admin diabaikan
	}
	return b.m[x][y] || b.m[y][x]
}

func (b *blocks) list(u string) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return keys(b.m[u])
}

func (b *blocks) forget(u string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.m, u)
	for _, m := range b.m {
		delete(m, u)
	}
	b.saveLocked()
}

// ---------- laporan ----------

type Report struct {
	ID         string    `json:"id"`
	From       string    `json:"from"`
	FromName   string    `json:"fromName"`
	Target     string    `json:"target,omitempty"`
	Room       string    `json:"room,omitempty"` // kode frekuensi bila yang dilaporkan frekuensinya
	TargetName string    `json:"targetName"`
	Reason     string    `json:"reason"`
	Where      string    `json:"where"`
	Evidence   []string  `json:"evidence"`
	At         time.Time `json:"at"`
}

type reports struct {
	mu   sync.Mutex
	path string
	l    []Report
}

func openReports(dir string) *reports {
	r := &reports{path: filepath.Join(dir, "reports.json")}
	readJSON(r.path, &r.l)
	return r
}

func (r *reports) add(rp Report) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, x := range r.l {
		if x.From == rp.From && time.Since(x.At) < time.Hour {
			n++
			if x.Target == rp.Target && x.Room == rp.Room {
				return errors.New("Kamu sudah melaporkan ini, admin akan memeriksanya")
			}
		}
	}
	if n >= 5 {
		return errors.New("Terlalu banyak laporan, coba lagi nanti")
	}
	rp.ID = randHex(8)
	rp.At = time.Now()
	r.l = append(r.l, rp)
	if len(r.l) > 500 {
		r.l = r.l[len(r.l)-500:]
	}
	return writeJSON(r.path, r.l)
}

func (r *reports) all() []Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := append([]Report{}, r.l...)
	sort.Slice(l, func(i, j int) bool { return l[i].At.After(l[j].At) })
	return l
}

// dismiss menghapus laporan dengan id itu; bila target diisi, semua laporan tentang target dihapus.
func (r *reports) dismiss(id, target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.l[:0]
	for _, x := range r.l {
		if x.ID == id || (target != "" && x.Target == target) || (strings.HasPrefix(target, "f:") && x.Room == target[2:]) {
			continue
		}
		l = append(l, x)
	}
	r.l = l
	writeJSON(r.path, r.l)
}

// ---------- blokir akun oleh admin ----------

func (s *store) setBanned(user string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[user]
	if u == nil {
		return errors.New("akun tidak ada")
	}
	if u.Admin && on {
		return errors.New("akun admin tidak bisa diblokir")
	}
	u.Banned = on
	if on {
		for k, v := range s.sessions {
			if v.User == user {
				delete(s.sessions, k)
			}
		}
		s.saveSessions()
	}
	return s.saveUsers()
}

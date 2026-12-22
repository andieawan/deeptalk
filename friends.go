package main

// Pertemanan: permintaan, terima/tolak, hapus. Disimpan di data/friends.json.

import (
	"errors"
	"path/filepath"
	"sort"
	"sync"
)

const (
	maxFriends  = 300
	maxIncoming = 100
)

type friendData struct {
	Friends  map[string][]string `json:"friends"`  // akun -> daftar teman
	Requests map[string][]string `json:"requests"` // penerima -> daftar pengirim
}

type friends struct {
	mu   sync.Mutex
	path string
	f    map[string]map[string]bool
	req  map[string]map[string]bool
}

func openFriends(dir string) *friends {
	fr := &friends{path: filepath.Join(dir, "friends.json"), f: map[string]map[string]bool{}, req: map[string]map[string]bool{}}
	var d friendData
	readJSON(fr.path, &d)
	for u, l := range d.Friends {
		for _, x := range l {
			fr.link(fr.f, u, x)
		}
	}
	for u, l := range d.Requests {
		for _, x := range l {
			fr.link(fr.req, u, x)
		}
	}
	return fr
}

func (fr *friends) link(m map[string]map[string]bool, a, b string) {
	if m[a] == nil {
		m[a] = map[string]bool{}
	}
	m[a][b] = true
}

func keys(m map[string]bool) []string {
	l := make([]string, 0, len(m))
	for k := range m {
		l = append(l, k)
	}
	sort.Strings(l)
	return l
}

func (fr *friends) saveLocked() {
	d := friendData{Friends: map[string][]string{}, Requests: map[string][]string{}}
	for u, m := range fr.f {
		if len(m) > 0 {
			d.Friends[u] = keys(m)
		}
	}
	for u, m := range fr.req {
		if len(m) > 0 {
			d.Requests[u] = keys(m)
		}
	}
	writeJSON(fr.path, d)
}

func (fr *friends) makeFriendsLocked(a, b string) {
	fr.link(fr.f, a, b)
	fr.link(fr.f, b, a)
	delete(fr.req[a], b)
	delete(fr.req[b], a)
}

// request mengirim permintaan; bila pihak lain sudah lebih dulu meminta, langsung berteman.
func (fr *friends) request(from, to string) (became bool, err error) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	switch {
	case from == to:
		return false, errors.New("tidak bisa berteman dengan diri sendiri")
	case fr.f[from][to]:
		return false, errors.New("sudah berteman")
	case len(fr.f[from]) >= maxFriends:
		return false, errors.New("daftar temanmu sudah penuh")
	}
	if fr.req[from][to] {
		fr.makeFriendsLocked(from, to)
		fr.saveLocked()
		return true, nil
	}
	if fr.req[to][from] {
		return false, errors.New("permintaan sudah terkirim")
	}
	if len(fr.req[to]) >= maxIncoming {
		return false, errors.New("permintaan untuk orang ini sedang penuh")
	}
	fr.link(fr.req, to, from)
	fr.saveLocked()
	return false, nil
}

func (fr *friends) accept(me, from string) error {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if !fr.req[me][from] {
		return errors.New("permintaan tidak ada")
	}
	if len(fr.f[me]) >= maxFriends {
		return errors.New("daftar temanmu sudah penuh")
	}
	fr.makeFriendsLocked(me, from)
	fr.saveLocked()
	return nil
}

// drop menghapus pertemanan dan permintaan dua arah antara a dan b.
func (fr *friends) drop(a, b string) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	delete(fr.f[a], b)
	delete(fr.f[b], a)
	delete(fr.req[a], b)
	delete(fr.req[b], a)
	fr.saveLocked()
}

func (fr *friends) forget(u string) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	for x := range fr.f[u] {
		delete(fr.f[x], u)
	}
	for _, m := range fr.req {
		delete(m, u)
	}
	delete(fr.f, u)
	delete(fr.req, u)
	fr.saveLocked()
}

func (fr *friends) isFriend(a, b string) bool {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	return fr.f[a][b]
}

// view: teman, permintaan masuk, dan permintaan keluar milik u.
func (fr *friends) view(u string) (fs, in, out []string) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	fs, in = keys(fr.f[u]), keys(fr.req[u])
	for to, m := range fr.req {
		if m[u] {
			out = append(out, to)
		}
	}
	sort.Strings(out)
	return
}

func (fr *friends) friendsOf(u string) []string {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	return keys(fr.f[u])
}

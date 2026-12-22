package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

const cookieName = "wt"

type app struct {
	st      *store
	hub     *hub
	mu      sync.Mutex
	fail    map[string][]time.Time
	signups map[string][]time.Time
	push    *pusher
}

var openSignup bool

// clientIP mengambil IP asli pengunjung. Header dari reverse proxy hanya dipercaya bila permintaan
// benar-benar datang dari alamat lokal/jaringan privat (tempat NPMplus berada). Dipakai X-Real-IP,
// atau entri TERAKHIR X-Forwarded-For (entri pertama bisa diisi sendiri oleh pengirim).
func clientIP(r *http.Request, trust bool) string {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	peer := net.ParseIP(h)
	if !trust || peer == nil || !(peer.IsLoopback() || peer.IsPrivate()) {
		return h
	}
	if x := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(x) != nil {
		return x
	}
	if f := r.Header.Get("X-Forwarded-For"); f != "" {
		parts := strings.Split(f, ",")
		if x := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(x) != nil {
			return x
		}
	}
	return h
}

// fromProxy: permintaan datang lewat reverse proxy tepercaya (untuk header X-Forwarded-*).
func fromProxy(r *http.Request) bool {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(h)
	return trustProxy && ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

var trustProxy bool

func writeJ(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJ(w, code, map[string]string{"error": msg})
}

func (a *app) me(r *http.Request) *User {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	return a.st.bySession(c.Value)
}

// sameOrigin menolak permintaan dari situs lain (melindungi cookie sesi).
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return r.Method == http.MethodGet
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	host := r.Host
	if fromProxy(r) && r.Header.Get("X-Forwarded-Host") != "" {
		host = r.Header.Get("X-Forwarded-Host")
	}
	return strings.EqualFold(u.Host, host)
}

func decode(r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(v)
}

func (a *app) tooMany(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.fail[ip][:0]
	for _, t := range a.fail[ip] {
		if time.Since(t) < 10*time.Minute {
			l = append(l, t)
		}
	}
	a.fail[ip] = l
	return len(l) >= 8
}

func (a *app) failed(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.fail[ip] = append(a.fail[ip], time.Now())
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !sameOrigin(r) {
		fail(w, 405, "tidak diizinkan")
		return
	}
	ip := clientIP(r, trustProxy)
	if a.tooMany(ip) {
		fail(w, 429, "Terlalu banyak percobaan. Tunggu 10 menit.")
		return
	}
	var in struct{ User, Pass string }
	if decode(r, &in) != nil {
		fail(w, 400, "data tidak valid")
		return
	}
	tok, u := a.st.login(in.User, in.Pass)
	if u == nil {
		a.failed(ip)
		fail(w, 401, "Nama akun atau sandi salah")
		return
	}
	if u.Banned {
		fail(w, 403, "Akun ini diblokir admin karena laporan pengguna lain")
		return
	}
	secure := r.TLS != nil || (fromProxy(r) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: int(sessionAge.Seconds())})
	writeJ(w, 200, map[string]any{"user": u.User, "name": u.Name, "admin": u.Admin})
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil && sameOrigin(r) {
		a.st.logout(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	writeJ(w, 200, map[string]bool{"ok": true})
}

func (a *app) meH(w http.ResponseWriter, r *http.Request) {
	u := a.me(r)
	if u == nil {
		fail(w, 401, "belum masuk")
		return
	}
	writeJ(w, 200, profileJSON(u))
}

func (a *app) password(w http.ResponseWriter, r *http.Request) {
	u := a.me(r)
	if u == nil || r.Method != http.MethodPost || !sameOrigin(r) {
		fail(w, 401, "tidak diizinkan")
		return
	}
	var in struct{ Old, New string }
	if decode(r, &in) != nil {
		fail(w, 400, "data tidak valid")
		return
	}
	if !a.st.checkPass(u.User, in.Old) {
		fail(w, 400, "Sandi lama salah")
		return
	}
	keep := ""
	if ck, err := r.Cookie(cookieName); err == nil {
		keep = ck.Value
	}
	if err := a.st.setPass(u.User, in.New, keep); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.hub.kickExcept(u.User, keep)
	writeJ(w, 200, map[string]bool{"ok": true, "others": true})
}

func (a *app) admin(w http.ResponseWriter, r *http.Request) *User {
	u := a.me(r)
	if u == nil || !u.Admin {
		fail(w, 403, "khusus admin")
		return nil
	}
	if r.Method != http.MethodGet && !sameOrigin(r) {
		fail(w, 403, "asal permintaan tidak sah")
		return nil
	}
	return u
}

func (a *app) users(w http.ResponseWriter, r *http.Request) {
	me := a.admin(w, r)
	if me == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJ(w, 200, a.st.listUsers())
	case http.MethodPost:
		var in struct {
			User, Name, Pass string
			Admin            bool
		}
		if decode(r, &in) != nil {
			fail(w, 400, "data tidak valid")
			return
		}
		if err := a.st.addUser(in.User, in.Name, in.Pass, in.Admin); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJ(w, 200, map[string]bool{"ok": true})
	case http.MethodDelete:
		u := r.URL.Query().Get("u")
		if u == me.User {
			fail(w, 400, "Tidak bisa menghapus akun sendiri")
			return
		}
		if err := a.st.delUser(u); err != nil {
			fail(w, 400, err.Error())
			return
		}
		a.hub.kick(u)
		a.push.unsubscribe(u, "")
		go a.hub.media.removeWhere(func(x mediaMeta) bool { return x.Owner == u || x.Peer == u })
		writeJ(w, 200, map[string]bool{"ok": true})
	default:
		fail(w, 405, "tidak diizinkan")
	}
}

func (a *app) reports(w http.ResponseWriter, r *http.Request) {
	if a.admin(w, r) == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJ(w, 200, a.st.rep.all())
	case http.MethodPost:
		var in struct{ ID, Target string }
		if decode(r, &in) != nil {
			fail(w, 400, "data tidak valid")
			return
		}
		a.st.rep.dismiss(in.ID, in.Target)
		writeJ(w, 200, map[string]bool{"ok": true})
	default:
		fail(w, 405, "tidak diizinkan")
	}
}

func (a *app) ban(w http.ResponseWriter, r *http.Request) {
	me := a.admin(w, r)
	if me == nil {
		return
	}
	var in struct {
		User string
		On   bool
	}
	if r.Method != http.MethodPost || decode(r, &in) != nil {
		fail(w, 400, "data tidak valid")
		return
	}
	if in.User == me.User {
		fail(w, 400, "Tidak bisa memblokir akun sendiri")
		return
	}
	if err := a.st.setBanned(in.User, in.On); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if in.On {
		a.hub.kick(in.User)
		a.st.rep.dismiss("", in.User)
		a.push.unsubscribe(in.User, "")
	}
	writeJ(w, 200, map[string]bool{"ok": true})
}

func (a *app) resetPass(w http.ResponseWriter, r *http.Request) {
	if a.admin(w, r) == nil {
		return
	}
	var in struct{ User, Pass string }
	if r.Method != http.MethodPost || decode(r, &in) != nil {
		fail(w, 400, "data tidak valid")
		return
	}
	if err := a.st.setPass(in.User, in.Pass, ""); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.hub.kick(in.User) // semua perangkat akun itu harus masuk lagi dengan sandi baru
	writeJ(w, 200, map[string]bool{"ok": true})
}

func (a *app) register(w http.ResponseWriter, r *http.Request) {
	if !openSignup {
		fail(w, 403, "Pendaftaran ditutup. Minta akun ke admin.")
		return
	}
	if r.Method != http.MethodPost || !sameOrigin(r) {
		fail(w, 405, "tidak diizinkan")
		return
	}
	ip := clientIP(r, trustProxy)
	a.mu.Lock()
	l := a.signups[ip][:0]
	for _, t := range a.signups[ip] {
		if time.Since(t) < time.Hour {
			l = append(l, t)
		}
	}
	a.signups[ip] = l
	full := len(l) >= 5
	a.mu.Unlock()
	if full {
		fail(w, 429, "Terlalu banyak pendaftaran dari jaringan ini. Coba lagi nanti.")
		return
	}
	var in struct{ User, Name, Pass string }
	if decode(r, &in) != nil {
		fail(w, 400, "data tidak valid")
		return
	}
	if err := a.st.addUser(in.User, in.Name, in.Pass, false); err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.mu.Lock()
	a.signups[ip] = append(a.signups[ip], time.Now())
	a.mu.Unlock()
	u := strings.ToLower(strings.TrimSpace(in.User))
	tok := a.st.newSession(u)
	secure := r.TLS != nil || (fromProxy(r) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: int(sessionAge.Seconds())})
	writeJ(w, 200, map[string]any{"user": u, "name": cleanName(in.Name), "admin": false})
}

func (a *app) config(w http.ResponseWriter, r *http.Request) {
	writeJ(w, 200, map[string]bool{"signup": openSignup})
}

func (a *app) ws(w http.ResponseWriter, r *http.Request) {
	u := a.me(r)
	if u == nil {
		http.Error(w, "belum masuk", 401)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "asal tidak sah", 403)
		return
	}
	conn, err := upgrade(w, r)
	if err != nil {
		return
	}
	c := &client{ws: conn, user: *u, out: make(chan outMsg, 512), done: make(chan struct{})}
	if ck, err := r.Cookie(cookieName); err == nil {
		c.session = ck.Value
	}
	go func() { // penulis
		ping := time.NewTicker(25 * time.Second)
		defer ping.Stop()
		for {
			select {
			case m := <-c.out:
				if conn.write(m.op, m.data) != nil {
					c.stop()
					return
				}
			case <-ping.C:
				if conn.write(opPing, nil) != nil {
					c.stop()
					return
				}
			case <-c.done:
				return
			}
		}
	}()
	a.hub.add(c)
	c.sendJSON(map[string]any{"t": "hello", "sid": c.sid})
	cmdRate := newBucket(20, 60)    // perintah: 20/detik, lonjakan 60
	audioRate := newBucket(60, 120) // suara: 50 potongan/detik normal
	defer func() { a.hub.remove(c); c.stop() }()
	for {
		op, p, err := conn.read()
		if err != nil {
			return
		}
		if op == opBinary {
			if len(p) <= 4096 && audioRate.allow() {
				a.hub.audio(c, p)
			}
			continue
		}
		if !cmdRate.allow() {
			if cmdRate.over > 200 { // membanjiri server: putus
				return
			}
			continue
		}
		var m struct {
			T, Code, Text, User, Pass, Scope, ID, Reply string
			N, Tx, Rx                                   int64
			Bad                                         map[string]int
			On, Opus, Make, Once                        bool
		}
		if json.Unmarshal(p, &m) != nil {
			continue
		}
		switch m.T {
		case "join":
			a.hub.join(c, m.Code, m.Pass, m.Make)
		case "talk":
			a.hub.setTalk(c, true)
		case "stop":
			a.hub.setTalk(c, false)
		case "chat":
			a.hub.chat(c, m.Text, m.Once, m.Reply)
		case "deaf":
			a.hub.setDeaf(c, m.On)
		case "friend_add", "friend_accept", "friend_decline", "friend_remove", "friend_cancel":
			a.hub.friendAction(c, strings.TrimPrefix(m.T, "friend_"), m.User)
		case "room_lock":
			a.hub.manage(c, "lock", "", "", m.On)
		case "room_pass":
			a.hub.manage(c, "pass", "", m.Text, false)
		case "room_delete":
			a.hub.manage(c, "delete", "", "", false)
		case "report_room":
			a.hub.reportRoom(c, m.Text)
		case "room_kick":
			a.hub.manage(c, "kick", m.User, "", false)
		case "block":
			a.hub.block(c, m.User, m.On)
		case "report":
			a.hub.report(c, m.User, m.Text)
		case "invite":
			a.hub.invite(c, m.User)
		case "dm":
			a.hub.dmSend(c, m.User, m.Text, m.Once, m.Reply)
		case "react":
			a.hub.react(c, msgOp{Scope: m.Scope, With: m.User, ID: m.ID, Text: m.Text})
		case "pin":
			a.hub.moderate(c, "pin", "", m.ID, 0, false)
		case "room_mute":
			a.hub.moderate(c, "mute", m.User, "", 0, m.On)
		case "room_slow":
			a.hub.moderate(c, "slow", "", "", int(m.N), false)
		case "typing":
			a.hub.typing(c, m.User)
		case "status":
			a.hub.setStatus(c, m.Text)
		case "msg_edit":
			a.hub.msgEdit(c, msgOp{Scope: m.Scope, With: m.User, ID: m.ID, Text: m.Text})
		case "msg_del":
			a.hub.msgDelete(c, msgOp{Scope: m.Scope, With: m.User, ID: m.ID})
		case "reveal":
			a.hub.reveal(c, msgOp{Scope: m.Scope, With: m.User, ID: m.ID})
		case "dm_open":
			a.hub.dmOpen(c, m.User)
		case "dm_read":
			a.hub.dmRead(c, m.User)
		case "pong":
			a.hub.pong(c, m.N)
		case "net":
			if len(m.Bad) <= 100 {
				a.hub.netReport(c, int(m.Tx), int(m.Rx), m.Bad)
			}
		case "vis":
			a.hub.setHidden(c, m.On)
		case "caps":
			a.hub.setOpus(c, m.Opus)
		}
	}
}

func main() {
	addr := flag.String("addr", ":8090", "alamat dengar")
	dir := flag.String("data", "data", "folder data (akun dan sesi)")
	flag.BoolVar(&trustProxy, "proxy", true, "percayai header X-Forwarded-* dari reverse proxy (NPMplus/Nginx)")
	cert := flag.String("cert", "", "berkas sertifikat TLS (bila tanpa reverse proxy)")
	key := flag.String("key", "", "berkas kunci TLS")
	flag.BoolVar(&openSignup, "daftar", true, "izinkan orang membuat akun sendiri")
	mediaGB := flag.Float64("media-gb", 5, "batas total penyimpanan foto dan pesan suara (GB), 0 = tanpa batas")
	contact := flag.String("kontak", "mailto:admin@walkie.local", "kontak admin untuk layanan notifikasi (mailto:... atau https://...)")
	flag.Parse()

	st, first, err := openStore(*dir)
	if err != nil {
		log.Fatal(err)
	}
	if first != "" {
		msg := fmt.Sprintf("Akun admin pertama dibuat.\n  Nama akun: admin\n  Sandi    : %s\nSegera ganti sandinya setelah masuk.\n", first)
		fmt.Print(msg)
		os.WriteFile(filepath.Join(*dir, "admin-awal.txt"), []byte(msg), 0600)
	}
	ps, err := openPusher(*dir, *contact)
	if err != nil {
		log.Fatal(err)
	}
	a := &app{st: st, hub: newHub(st), fail: map[string][]time.Time{}, signups: map[string][]time.Time{}, push: ps}
	a.hub.push = ps
	a.hub.media = openMedia(*dir, int64(*mediaGB*float64(1<<30)))
	sub, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(sub))
	mux := http.NewServeMux()
	mux.HandleFunc("/api/login", a.login)
	mux.HandleFunc("/api/logout", a.logout)
	mux.HandleFunc("/api/me", a.meH)
	mux.HandleFunc("/api/password", a.password)
	mux.HandleFunc("/api/admin/users", a.users)
	mux.HandleFunc("/api/admin/reports", a.reports)
	mux.HandleFunc("/api/admin/ban", a.ban)
	mux.HandleFunc("/api/admin/rooms", a.adminRooms)
	mux.HandleFunc("/api/admin/reset", a.resetPass)
	mux.HandleFunc("/api/register", a.register)
	mux.HandleFunc("/api/config", a.config)
	mux.HandleFunc("/api/profile", a.profile)
	mux.HandleFunc("/api/push", a.pushAPI)
	mux.HandleFunc("/api/upload", a.upload)
	mux.HandleFunc("/api/media/", a.serveMedia)
	mux.HandleFunc("/ws", a.ws)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "microphone=(self), camera=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline' blob:; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; media-src 'self' blob:; connect-src 'self'; worker-src 'self' blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if r.TLS != nil || (fromProxy(r) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		switch r.URL.Path {
		case "/manifest.webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json")
		case "/sw.js":
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Service-Worker-Allowed", "/")
		}
		files.ServeHTTP(w, r)
	}))
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	// simpan riwayat ruang saat server dimatikan (misalnya systemctl restart)
	go func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		<-ch
		a.hub.flush()
		log.Print("Walkie berhenti, data ruang tersimpan")
		os.Exit(0)
	}()
	log.Printf("Walkie berjalan di %s", *addr)
	if strings.HasPrefix(*addr, ":") || strings.HasPrefix(*addr, "0.0.0.0") {
		log.Printf("Peringatan: Walkie bisa diakses langsung tanpa HTTPS di port ini. Tutup port %s di firewall kecuali untuk NPMplus, atau pakai -addr 127.0.0.1%s bila NPMplus di mesin yang sama.", strings.TrimPrefix(*addr, "0.0.0.0"), strings.TrimPrefix(*addr, "0.0.0.0"))
	}
	if *cert != "" {
		log.Fatal(srv.ListenAndServeTLS(*cert, *key))
	}
	log.Fatal(srv.ListenAndServe())
}

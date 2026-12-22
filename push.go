package main

// Notifikasi Web Push (RFC 8030/8291/8292) hanya dengan pustaka standar Go:
// kunci VAPID (ES256) dan enkripsi isi aes128gcm.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var b64 = base64.RawURLEncoding

// Hanya layanan push resmi browser yang boleh dihubungi server (mencegah server dipakai menembak alamat lain).
var pushHosts = []string{"fcm.googleapis.com", "push.services.mozilla.com", "push.apple.com", "notify.windows.com"}

type pushSub struct {
	Endpoint string    `json:"endpoint"`
	P256dh   string    `json:"p256dh"`
	Auth     string    `json:"auth"`
	Added    time.Time `json:"added"`
}

type pusher struct {
	mu      sync.Mutex
	path    string
	subs    map[string][]pushSub
	key     *ecdsa.PrivateKey
	pub     []byte // kunci publik VAPID, 65 byte tanpa kompresi
	contact string
	client  *http.Client
}

func openPusher(dir, contact string) (*pusher, error) {
	p := &pusher{path: filepath.Join(dir, "push.json"), subs: map[string][]pushSub{}, contact: contact, client: &http.Client{Timeout: 15 * time.Second}}
	readJSON(p.path, &p.subs)
	var k struct{ Private string }
	kp := filepath.Join(dir, "vapid.json")
	readJSON(kp, &k)
	raw, _ := b64.DecodeString(k.Private)
	if len(raw) != 32 {
		ek, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		raw = ek.Bytes()
		if err := writeJSON(kp, map[string]string{"private": b64.EncodeToString(raw)}); err != nil {
			return nil, err
		}
	}
	ek, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		return nil, err
	}
	p.pub = ek.PublicKey().Bytes()
	x, y := elliptic.Unmarshal(elliptic.P256(), p.pub)
	p.key = &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, D: new(big.Int).SetBytes(raw)}
	return p, nil
}

func (p *pusher) publicKey() string { return b64.EncodeToString(p.pub) }

func validEndpoint(e string) bool {
	u, err := url.Parse(e)
	if err != nil || u.Scheme != "https" || len(e) > 1000 {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, ok := range pushHosts {
		if h == ok || strings.HasSuffix(h, "."+ok) {
			return true
		}
	}
	return false
}

func (p *pusher) subscribe(user string, s pushSub) error {
	if !validEndpoint(s.Endpoint) {
		return errors.New("layanan notifikasi tidak dikenal")
	}
	if k, err := b64.DecodeString(strings.TrimRight(s.P256dh, "=")); err != nil || len(k) != 65 {
		return errors.New("kunci langganan tidak valid")
	} else if _, err := ecdh.P256().NewPublicKey(k); err != nil {
		return errors.New("kunci langganan tidak valid")
	}
	if a, err := b64.DecodeString(strings.TrimRight(s.Auth, "=")); err != nil || len(a) != 16 {
		return errors.New("kunci langganan tidak valid")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	l := []pushSub{}
	for _, x := range p.subs[user] {
		if x.Endpoint != s.Endpoint {
			l = append(l, x)
		}
	}
	s.Added = time.Now()
	l = append(l, s)
	if len(l) > 5 { // paling banyak 5 perangkat per akun
		l = l[len(l)-5:]
	}
	p.subs[user] = l
	return writeJSON(p.path, p.subs)
}

func (p *pusher) unsubscribe(user, endpoint string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l := []pushSub{}
	for _, x := range p.subs[user] {
		if endpoint != "" && x.Endpoint != endpoint {
			l = append(l, x)
		}
	}
	if len(l) == 0 {
		delete(p.subs, user)
	} else {
		p.subs[user] = l
	}
	writeJSON(p.path, p.subs)
}

func (p *pusher) has(user string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.subs[user]) > 0
}

// notify mengirim notifikasi ke semua perangkat milik akun (di latar belakang).
func (p *pusher) notify(user string, payload map[string]any, ttl int) {
	p.mu.Lock()
	subs := append([]pushSub{}, p.subs[user]...)
	p.mu.Unlock()
	if len(subs) == 0 {
		return
	}
	body, _ := json.Marshal(payload)
	for _, s := range subs {
		go func(s pushSub) {
			code, err := p.send(s, body, ttl)
			if err != nil {
				log.Printf("push ke %s gagal: %v", user, err)
				return
			}
			if code == 404 || code == 410 { // langganan sudah tidak berlaku
				p.unsubscribe(user, s.Endpoint)
			} else if code >= 400 {
				log.Printf("push ke %s ditolak: HTTP %d", user, code)
			}
		}(s)
	}
}

// encrypt mengenkripsi isi sesuai RFC 8291 (aes128gcm, satu record).
func encrypt(uaPub, auth, plain []byte) ([]byte, error) {
	curve := ecdh.P256()
	ua, err := curve.NewPublicKey(uaPub)
	if err != nil {
		return nil, err
	}
	as, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := as.PublicKey().Bytes()
	prkKey, _ := hkdf.Extract(sha256.New, shared, auth)
	info := append(append([]byte("WebPush: info\x00"), uaPub...), asPub...)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, string(info), 32)
	salt := make([]byte, 16)
	rand.Read(salt)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	blk, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, nonce, append(append([]byte{}, plain...), 2), nil)
	var out bytes.Buffer
	out.Write(salt)
	binary.Write(&out, binary.BigEndian, uint32(4096))
	out.WriteByte(byte(len(asPub)))
	out.Write(asPub)
	out.Write(ct)
	return out.Bytes(), nil
}

func (p *pusher) vapidJWT(aud string) (string, error) {
	h := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	c, _ := json.Marshal(map[string]any{"aud": aud, "exp": time.Now().Add(12 * time.Hour).Unix(), "sub": p.contact})
	in := h + "." + b64.EncodeToString(c)
	sum := sha256.Sum256([]byte(in))
	r, s, err := ecdsa.Sign(rand.Reader, p.key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return in + "." + b64.EncodeToString(sig), nil
}

func (p *pusher) send(s pushSub, body []byte, ttl int) (int, error) {
	uaPub, err := b64.DecodeString(strings.TrimRight(s.P256dh, "="))
	if err != nil {
		return 0, err
	}
	auth, err := b64.DecodeString(strings.TrimRight(s.Auth, "="))
	if err != nil {
		return 0, err
	}
	enc, err := encrypt(uaPub, auth, body)
	if err != nil {
		return 0, err
	}
	u, _ := url.Parse(s.Endpoint)
	jwt, err := p.vapidJWT(u.Scheme + "://" + u.Host)
	if err != nil {
		return 0, err
	}
	req, _ := http.NewRequest(http.MethodPost, s.Endpoint, bytes.NewReader(enc))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", itoa(ttl))
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+p.publicKey())
	res, err := p.client.Do(req)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

func itoa(n int) string {
	if n <= 0 {
		return "0"
	}
	b := []byte{}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// ---------- API ----------

func (a *app) pushAPI(w http.ResponseWriter, r *http.Request) {
	u := a.me(r)
	if u == nil {
		fail(w, 401, "belum masuk")
		return
	}
	if r.Method != http.MethodGet && !sameOrigin(r) {
		fail(w, 403, "asal permintaan tidak sah")
		return
	}
	var in struct {
		Endpoint string
		Keys     struct{ P256dh, Auth string }
	}
	switch r.Method {
	case http.MethodGet:
		writeJ(w, 200, map[string]any{"key": a.push.publicKey()})
	case http.MethodPost:
		if decode(r, &in) != nil {
			fail(w, 400, "data tidak valid")
			return
		}
		if err := a.push.subscribe(u.User, pushSub{Endpoint: in.Endpoint, P256dh: in.Keys.P256dh, Auth: in.Keys.Auth}); err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJ(w, 200, map[string]bool{"ok": true})
	case http.MethodDelete:
		decode(r, &in)
		a.push.unsubscribe(u.User, in.Endpoint)
		writeJ(w, 200, map[string]bool{"ok": true})
	default:
		fail(w, 405, "tidak diizinkan")
	}
}

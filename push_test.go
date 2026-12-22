package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// TestEncryptDump menulis contoh enkripsi supaya bisa diperiksa pustaka lain (dijalankan dengan PUSH_DUMP=berkas).
func TestEncryptDump(t *testing.T) {
	out := os.Getenv("PUSH_DUMP")
	if out == "" {
		t.Skip("set PUSH_DUMP")
	}
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	msg := []byte(`{"title":"Andi mengajakmu ngobrol","body":"frekuensi 145.250"}`)
	ct, err := encrypt(ua.PublicKey().Bytes(), auth, msg)
	if err != nil {
		t.Fatal(err)
	}
	p, err := openPusher(t.TempDir(), "mailto:a@b.c")
	if err != nil {
		t.Fatal(err)
	}
	jwt, _ := p.vapidJWT("https://fcm.googleapis.com")
	b, _ := json.Marshal(map[string]string{"priv": b64.EncodeToString(ua.Bytes()), "auth": b64.EncodeToString(auth), "ct": b64.EncodeToString(ct), "msg": string(msg), "jwt": jwt, "vapid": p.publicKey()})
	os.WriteFile(out, b, 0600)
}

func TestEndpointCheck(t *testing.T) {
	for e, want := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/abc":     true,
		"https://updates.push.services.mozilla.com/x": true,
		"https://web.push.apple.com/QA":               true,
		"http://fcm.googleapis.com/x":                 false,
		"https://127.0.0.1/x":                         false,
		"https://evil.com/fcm.googleapis.com":         false,
		"https://fcm.googleapis.com.evil.com/x":       false,
	} {
		if validEndpoint(e) != want {
			t.Errorf("%s: harus %v", e, want)
		}
	}
}

func TestSendHeaders(t *testing.T) {
	out := os.Getenv("PUSH_DUMP2")
	if out == "" {
		t.Skip("set PUSH_DUMP2")
	}
	var got map[string]string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = map[string]string{"auth": r.Header.Get("Authorization"), "ttl": r.Header.Get("TTL"), "enc": r.Header.Get("Content-Encoding"), "body": b64.EncodeToString(b)}
		w.WriteHeader(201)
	}))
	defer srv.Close()
	p, _ := openPusher(t.TempDir(), "mailto:a@b.c")
	p.client = srv.Client()
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	code, err := p.send(pushSub{Endpoint: srv.URL + "/kirim", P256dh: b64.EncodeToString(ua.PublicKey().Bytes()), Auth: b64.EncodeToString(auth)}, []byte(`{"title":"uji"}`), 600)
	if err != nil || code != 201 {
		t.Fatal(code, err)
	}
	got["priv"], got["authkey"], got["vapid"] = b64.EncodeToString(ua.Bytes()), b64.EncodeToString(auth), p.publicKey()
	b, _ := json.Marshal(got)
	os.WriteFile(out, b, 0600)
}

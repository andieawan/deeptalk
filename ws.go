package main

// WebSocket minimal (RFC 6455) dengan pustaka standar saja.

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	opText   = 1
	opBinary = 2
	opClose  = 8
	opPing   = 9
	opPong   = 10
	maxMsg   = 1 << 20
)

type wsConn struct {
	c  net.Conn
	br *bufio.Reader
	mu sync.Mutex
}

func headerHas(h http.Header, k, v string) bool {
	for _, x := range strings.Split(h.Get(k), ",") {
		if strings.EqualFold(strings.TrimSpace(x), v) {
			return true
		}
	}
	return false
}

func upgrade(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !headerHas(r.Header, "Connection", "upgrade") || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" {
		http.Error(w, "butuh websocket", http.StatusBadRequest)
		return nil, errors.New("bukan websocket")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(w, "kunci kosong", http.StatusBadRequest)
		return nil, errors.New("kunci kosong")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "tidak didukung", http.StatusInternalServerError)
		return nil, errors.New("hijack tidak didukung")
	}
	c, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
		base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n"
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte(resp)); err != nil {
		c.Close()
		return nil, err
	}
	return &wsConn{c: c, br: rw.Reader}, nil
}

// read mengembalikan satu pesan utuh (teks atau biner). Ping dijawab otomatis.
func (w *wsConn) read() (byte, []byte, error) {
	var msgOp byte
	var buf []byte
	for {
		w.c.SetReadDeadline(time.Now().Add(75 * time.Second))
		var h [2]byte
		if _, err := io.ReadFull(w.br, h[:]); err != nil {
			return 0, nil, err
		}
		fin, op := h[0]&0x80 != 0, h[0]&0x0f
		masked, n := h[1]&0x80 != 0, uint64(h[1]&0x7f)
		if !masked {
			return 0, nil, errors.New("bingkai klien harus bertopeng")
		}
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(w.br, b[:]); err != nil {
				return 0, nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(w.br, b[:]); err != nil {
				return 0, nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > maxMsg || uint64(len(buf))+n > maxMsg {
			return 0, nil, errors.New("pesan terlalu besar")
		}
		var mask [4]byte
		if _, err := io.ReadFull(w.br, mask[:]); err != nil {
			return 0, nil, err
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(w.br, p); err != nil {
			return 0, nil, err
		}
		for i := range p {
			p[i] ^= mask[i%4]
		}
		switch op {
		case opPing:
			w.write(opPong, p)
			continue
		case opPong:
			continue
		case opClose:
			w.write(opClose, nil)
			return 0, nil, io.EOF
		case 0: // lanjutan
			if msgOp == 0 {
				return 0, nil, errors.New("lanjutan tanpa awal")
			}
		default:
			if msgOp != 0 {
				return 0, nil, errors.New("pesan bertumpuk")
			}
			msgOp = op
		}
		buf = append(buf, p...)
		if fin {
			return msgOp, buf, nil
		}
	}
}

func (w *wsConn) write(op byte, p []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := []byte{0x80 | op}
	switch n := len(p); {
	case n < 126:
		h = append(h, byte(n))
	case n < 65536:
		h = append(h, 126, byte(n>>8), byte(n))
	default:
		h = append(h, 127)
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	w.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := w.c.Write(append(h, p...)); err != nil {
		return err
	}
	return nil
}

func (w *wsConn) close() { w.c.Close() }

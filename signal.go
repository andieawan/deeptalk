package main

// Kualitas sinyal tiap orang: ping ke server, suara yang gagal terkirim,
// dan laporan pendengar bila suara orang itu terdengar putus-putus.

import (
	"time"
)

// sinyal: 3 bagus, 2 sedang, 1 lemah, 0 belum diketahui
type netState struct {
	rtt      int // ms
	lastPong time.Time
	pingAt   time.Time
	txDrop   int // potongan suara yang dibuang HP-nya karena jaringan macet (5 detik terakhir)
	rxBad    int // suara orang lain yang tersendat di HP-nya
	rxFrom   int // dari berapa pembicara berbeda
	blamed   float64
	sig      int
}

func (c *client) calcSig() int {
	n := &c.net
	if n.lastPong.IsZero() {
		return 0
	}
	if time.Since(n.lastPong) > 16*time.Second {
		return 1
	}
	s := 3
	switch {
	case n.rtt > 600:
		s = 1
	case n.rtt > 250:
		s = 2
	}
	if n.txDrop > 0 || n.blamed >= 2 {
		s = min(s, 1)
	} else if n.blamed >= 0.8 || n.rxFrom >= 2 { // suara dari 2+ orang tersendat di HP-nya: unduhannya yang lemah
		s = min(s, 2)
	}
	return s
}

// netTickLocked dipanggil tiap 5 detik: kirim ping, hitung ulang sinyal, beri tahu ruang bila berubah.
func (h *hub) netTickLocked() {
	now := time.Now()
	changed := map[*room]bool{}
	for c := range h.clients {
		c.net.pingAt = now
		c.sendJSON(map[string]any{"t": "ping", "n": now.UnixMilli()})
		c.net.blamed /= 2 // laporan lama makin tidak berpengaruh
		if s := c.calcSig(); s != c.net.sig {
			c.net.sig = s
			if r := h.rooms[c.room]; r != nil {
				changed[r] = true
			}
		}
	}
	for r := range changed {
		h.stateLocked(r)
	}
}

func (h *hub) pong(c *client, n int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rtt := int(time.Now().UnixMilli() - n)
	if rtt < 0 || rtt > 60000 {
		return
	}
	if c.net.rtt == 0 {
		c.net.rtt = rtt
	} else {
		c.net.rtt = (c.net.rtt*2 + rtt) / 3 // rata-rata supaya tidak naik-turun
	}
	c.net.lastPong = time.Now()
}

// netReport: laporan HP tiap 5 detik. bad = nomor pembicara -> berapa kali suaranya tersendat.
func (h *hub) netReport(c *client, tx, rx int, bad map[string]int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c.net.txDrop, c.net.rxBad = min(max(tx, 0), 1000), min(max(rx, 0), 1000)
	r := h.rooms[c.room]
	if r == nil {
		return
	}
	c.net.rxFrom = 0
	for sidS, n := range bad {
		if n <= 0 {
			continue
		}
		c.net.rxFrom++
		for o := range r.members {
			if o != c && itoa(int(o.sid)) == sidS {
				o.net.blamed += float64(min(n, 10)) / float64(max(len(r.members)-1, 1))
			}
		}
	}
}

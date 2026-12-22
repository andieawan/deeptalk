package main

// Pembatas laju sederhana (token bucket) per sambungan.

import "time"

type bucket struct {
	rate, burst, tokens float64
	last                time.Time
	over                int // berapa kali kelebihan berturut-turut
}

func newBucket(rate, burst float64) *bucket {
	return &bucket{rate: rate, burst: burst, tokens: burst, last: time.Now()}
}

func (b *bucket) allow() bool {
	now := time.Now()
	b.tokens += now.Sub(b.last).Seconds() * b.rate
	if b.tokens > b.burst {
		b.tokens = b.burst
	}
	b.last = now
	if b.tokens < 1 {
		b.over++
		return false
	}
	b.tokens--
	b.over = 0
	return true
}

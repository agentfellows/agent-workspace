package main

import (
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// network is a stand-in for the internet between worker and server: it
// carries TCP connections with a delay each way and a speed, and can be cut
// or go silent.
type network struct {
	ln    net.Listener
	to    string
	delay time.Duration // each way
	speed int           // bytes a second each way, 0 for no limit
	mu    sync.Mutex
	conns map[net.Conn]*atomic.Bool // whether it is silent
}

func newNetwork(to string, delay time.Duration, speed int) *network {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	n := &network{ln: ln, to: to, delay: delay, speed: speed, conns: map[net.Conn]*atomic.Bool{}}
	go func() {
		for {
			a, err := ln.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", to)
			if err != nil {
				a.Close()
				continue
			}
			n.mu.Lock()
			silent := new(atomic.Bool)
			n.conns[a], n.conns[b] = silent, silent
			n.mu.Unlock()
			go n.carry(a, b, silent)
			go n.carry(b, a, silent)
		}
	}()
	return n
}

type parcel struct {
	b  []byte
	at time.Time
}

// carry holds little while it waits, as a real path does, so that a sender
// that is too fast is slowed down.
func (n *network) carry(from, to net.Conn, silent *atomic.Bool) {
	defer n.drop(from, to)
	way := make(chan parcel, 256)
	go func() {
		defer close(way)
		var free time.Time // when the wire has sent all it was given
		for {
			b := make([]byte, 4<<10)
			k, err := from.Read(b)
			if k > 0 {
				now := time.Now()
				if free.Before(now) {
					free = now
				}
				if n.speed > 0 {
					free = free.Add(time.Duration(k) * time.Second / time.Duration(n.speed))
					time.Sleep(time.Until(free) - 20*time.Millisecond)
				}
				way <- parcel{b[:k], free.Add(n.delay)}
			}
			if err != nil {
				return
			}
		}
	}()
	for p := range way {
		time.Sleep(time.Until(p.at))
		if silent.Load() {
			continue // lost, and nobody is told
		}
		if _, err := to.Write(p.b); err != nil {
			break
		}
	}
	go func() {
		for range way {
		}
	}()
}

func (n *network) drop(cs ...net.Conn) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, c := range cs {
		c.Close()
		delete(n.conns, c)
	}
}

// cut breaks every connection. New ones work.
func (n *network) cut() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for c := range n.conns {
		c.Close()
		delete(n.conns, c)
	}
}

// hush has every connection there is now carry nothing more, with nobody told,
// as a router does that has forgotten them. New ones work.
func (n *network) hush() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, silent := range n.conns {
		silent.Store(true)
	}
}

func (n *network) close() { n.ln.Close(); n.cut() }

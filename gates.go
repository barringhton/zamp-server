package main

import (
	"encoding/binary"
	"math"
)

// The SCM instantiates the same gates on all maps. A gate is identified by its
// installed position, including the floor. The panels themselves move and turn.
type gateKey struct {
	model   uint16
	area    byte
	x, y, z int32
}

type gateState struct {
	owner     *player
	at, heard int64
	data      []byte
	closed    bool
}

const (
	gateMoving byte = iota
	gateOpen
	gateClosed
)

func gateAxis(v float32) int32 { return int32(math.Round(float64(v) * 4)) }

func (k gateKey) nearby(p *player, r float32) bool {
	return p.Area == k.area && k.nearPoint(p.X, p.Y, p.Z, r)
}

func (k gateKey) nearPoint(x, y, z, r float32) bool {
	return dist2(x, y, float32(k.x)/4, float32(k.y)/4) <= r*r && between(z, float32(k.z)/4-150, float32(k.z)/4+150)
}

// A returning player can spawn right at a gate. Supply its pose before the
// native map finishes loading, even before the first player snapshot exists.
func (s *server) sendSpawnGates(p *player) {
	v := &p.profile
	if !p.sharedSeats || !v.Saved {
		return
	}
	for k, g := range s.gates {
		if !g.closed && k.area == 0 && k.nearPoint(v.X, v.Y, v.Z, 265) {
			s.sendGate(p, k, g, true)
		}
	}
}

func (s *server) refreshGates(p *player) {
	p.fenceSeen = nil
	if !p.sharedSeats {
		return
	}
	for k, g := range s.gates {
		if (g.owner != p || g.closed) && k.nearby(p, 265) {
			s.sendGate(p, k, g, true)
		}
	}
}

// A rotation is the first two axes of an orthonormal transform. Reject
// degenerate data before a game tries to apply it to a collision object.
func goodBasis(b []byte) bool {
	if len(b) < 12 {
		return false
	}
	var a [6]float32
	for i := range a {
		a[i] = float32(int16(binary.LittleEndian.Uint16(b[i*2:]))) / 32767
	}
	return between(a[0]*a[0]+a[1]*a[1]+a[2]*a[2], .80, 1.20) &&
		between(a[3]*a[3]+a[4]*a[4]+a[5]*a[5], .80, 1.20) &&
		between(a[0]*a[3]+a[1]*a[4]+a[2]*a[5], -.15, .15)
}

func (s *server) onGate(p *player, b []byte) {
	if (len(b) != 39 && len(b) != 56) || !p.Ready || p.AFK || p.Dead || p.SpecTarget != 0 || !p.gateRate.allow(s.now, 76) {
		return
	}
	model := binary.LittleEndian.Uint16(b[13:])
	hx, hy, hz, ok := blobPos(b[15:])
	x, y, z, ok2 := blobPos(b[27:])
	if !ok || !ok2 || model == 0 || dist2(x, y, hx, hy) > 45*45 || !between(z, hz-50, hz+50) {
		return
	}
	k := gateKey{model, p.Area, gateAxis(hx), gateAxis(hy), gateAxis(hz)}
	if !k.nearby(p, 140) {
		return
	}
	at, phase := s.now, gateMoving
	if len(b) == 56 {
		at, ok = s.sampleTime(binary.LittleEndian.Uint32(b[39:]))
		phase = b[43]
		if !p.sharedSeats || !ok || phase > gateClosed || !goodBasis(b[44:]) {
			return
		}
		if phase == gateClosed && (dist2(x, y, hx, hy) > 0.25 || !between(z, hz-.5, hz+.5)) {
			return
		}
	}
	g := s.gates[k]
	initial := g == nil
	if initial {
		if len(s.gates) >= 192 || !k.nearby(p, 65) {
			return
		}
		if s.gates == nil {
			s.gates = make(map[gateKey]*gateState)
		}
		g = &gateState{}
		s.gates[k] = g
	} else {
		if at <= g.at {
			return
		}
		if g.owner != p && !g.closed && s.now-g.heard < 3500 && s.byID[g.owner.ID] == g.owner {
			// Two nearby horns can wake both scripts on the same tick.
			if !p.gateSeen[k] {
				s.sendGate(p, k, g, true)
			}
			return
		}
	}
	g.owner, g.at, g.heard, g.closed = p, at, s.now, phase == gateClosed
	g.data = append(g.data[:0], b...)
	setBlobPos(g.data[1:], x, y, z)
	for _, o := range s.players {
		if !o.Ready && o.gateSeen[k] && phase != gateMoving {
			s.sendGate(o, k, g, true)
		} else if o != p && o.Ready && !o.AFK && k.nearby(o, 265) {
			s.sendGate(o, k, g, initial || phase != gateMoving)
		}
	}
}

func (s *server) sendGate(o *player, k gateKey, g *gateState, reliable bool) {
	var w wbuf
	w.u16(g.owner.ID)
	if !o.sharedSeats {
		w.b = append(w.b, g.data[:39]...)
	} else {
		w.b = append(w.b, g.data...)
	}
	if reliable || !o.gateSeen[k] {
		s.sendRel(o, msgEvent, w.b)
		if o.gateSeen == nil {
			o.gateSeen = make(map[gateKey]bool)
		}
		o.gateSeen[k] = true
	} else {
		s.sendUnrel(o, msgEvent, w.b)
	}
}

// A player joining, unpausing or returning to the area must see the current
// gate immediately. Close abandoned gates after the opener leaves, without
// spamming reliable messages every time a sliding panel moves.
func (s *server) tickGates() {
	for k, g := range s.gates {
		if g.closed && s.now-g.heard > 8000 {
			delete(s.gates, k)
			for _, p := range s.players {
				delete(p.gateSeen, k)
			}
			continue
		}
		abandoned := !g.closed && (s.now-g.heard > 5000 || s.byID[g.owner.ID] != g.owner)
		if abandoned {
			g.closed, g.at, g.heard = true, s.now, s.now
			copy(g.data[1:13], g.data[15:27])
			copy(g.data[27:39], g.data[15:27])
			if len(g.data) == 56 {
				g.data[43] = gateClosed
				binary.LittleEndian.PutUint32(g.data[39:], uint32(s.now))
			}
		}
		for _, p := range s.players {
			if !p.Ready {
				if abandoned && p.gateSeen[k] {
					s.sendGate(p, k, g, true)
				}
				continue
			}
			if p.AFK || !k.nearby(p, 290) {
				delete(p.gateSeen, k)
				continue
			}
			if !k.nearby(p, 265) {
				continue
			}
			if abandoned || (!p.gateSeen[k] && p != g.owner) {
				s.sendGate(p, k, g, true)
			}
		}
	}
}

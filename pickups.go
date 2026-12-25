package main

import (
	"encoding/binary"
	"math"
)

// The game stores each coordinate of a pickup in eighths of a metre.
// Several players can announce the same native placement under different
// keys. Do not merge two piles next to one another or on separate floors.
type pickupPoint struct {
	model   uint16
	x, y, z int32
}

func pickupAt(model uint16, x, y, z float32) pickupPoint {
	q := func(v float32) int32 { return int32(math.Round(float64(v) * 8)) }
	return pickupPoint{model, q(x), q(y), q(z)}
}

type pickupTaken struct {
	until  int64
	placed bool
}

func (s *server) trimPickups() {
	a := &s.auth
	if len(a.takenPickups) == 0 || a.lootCheckAt > s.now {
		return
	}
	a.lootCheckAt = s.now + 1000
	for k, v := range a.takenPickups {
		if v.until > s.now {
			continue
		}
		// Native one-shot loot must stay gone when someone enters the
		// area again from a fresh game. Release the spot once the area is
		// empty. Leave respawning items on their own script timers.
		delete(a.takenPickups, k)
		if v.placed {
			for _, p := range s.players {
				if p.Ready && !p.changing && dist2(p.X, p.Y, float32(k.x)/8, float32(k.y)/8) < s.cfg.Stream*s.cfg.Stream {
					v.until = s.now + 10000
					a.takenPickups[k] = v
					break
				}
			}
		}
	}
}

func (s *server) tellTaken(p *player, id, key uint32, taker uint16) {
	w := wbuf{}
	w.u32(id)
	w.u32(key)
	w.u16(taker)
	s.sendRel(p, msgTake, w.b)
}

func (s *server) onTake(p *player, payload []byte) {
	if len(payload) != 4 {
		return
	}
	id := binary.LittleEndian.Uint32(payload)
	e := s.world.ents[id]
	if e == nil || e.Kind != kindPickup || e.Owner == p.ID || !p.stream[id] {
		return
	}
	s.takePickup(p, e.Model, e.X, e.Y, e.Z)
}

func (s *server) takePickup(p *player, model uint16, x, y, z float32) {
	if !p.Ready || p.Dead || p.AFK || p.Paused || p.SpecTarget != 0 || model == 0 || model == 1277 ||
		dist2(p.X, p.Y, x, y) > 15*15 || !between(z, p.Z-6, p.Z+6) {
		return
	}
	k := pickupAt(model, x, y, z)
	if _, ok := s.auth.takenPickups[k]; ok || !p.rxPickup.allow(s.now, 32) {
		return
	}
	var gone []uint32
	v := pickupTaken{until: s.now + 10000}
	for id, e := range s.world.ents {
		if e.Kind != kindPickup || e.Model != model || pickupAt(e.Model, e.X, e.Y, e.Z) != k {
			continue
		}
		if len(e.Spawn) > 0 && e.Spawn[0] == 3 && !isWaveMode(s.mode) {
			v.placed = true
		}
		if o := s.byID[e.Owner]; o != nil && o != p {
			s.tellTaken(o, id, e.Key, p.ID)
		}
		s.world.remove(id)
		gone = append(gone, id)
	}
	s.auth.takenPickups[k] = v
	s.unstream(gone)

	// A paused client may already have the pickup in its script, even
	// if it has never sent a NEW for it. This is a persistent event.
	w := wbuf{}
	w.u16(p.ID)
	w.u8(evPickup)
	w.f32(x)
	w.f32(y)
	w.f32(z)
	w.u16(model)
	radius := max(float32(350), s.cfg.Stream+60)
	for _, o := range s.players {
		if o != p && !o.changing && ((o.Ready && dist2(o.X, o.Y, x, y) <= radius*radius) || (o.sharedSeats && !o.Ready && v.placed)) {
			s.sendRel(o, msgEvent, w.b)
		}
	}
}

// Send the missing native placements before releasing the profile gate.
// The map script runs during the fade, before we know the spawn position.
const msgTakenPickups = 43

func (s *server) sendTakenPickups(p *player) {
	var w wbuf
	for k, v := range s.auth.takenPickups {
		if !v.placed {
			continue
		}
		w.u16(k.model)
		w.u16(uint16(k.x))
		w.u16(uint16(k.y))
		w.u16(uint16(k.z))
		if len(w.b) >= 1024 {
			s.sendRel(p, msgTakenPickups, w.b)
			w = wbuf{}
		}
	}
	if len(w.b) > 0 {
		s.sendRel(p, msgTakenPickups, w.b)
	}
}

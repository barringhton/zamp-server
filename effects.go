package main

import "encoding/binary"

// A throw starts one native projectile per game. Its short position samples
// are expendable. The launch and final contact can arrive out of order.
type flight struct {
	actor                uint32
	weapon, area         byte
	started, last, ended int64
	x, y, z              float32
}

func (s *server) sampleTime(t uint32) (int64, bool) {
	at := s.now + int64(int32(t-uint32(s.now)))
	return at, at >= s.now-2200 && at <= s.now+500
}

func projectileType(w byte) bool {
	switch w {
	case 16, 17, 18, 19, 20, 35, 36, 39, 132, 133, 134, 148, 149:
		return true
	}
	return false
}

func (s *server) projectileEvent(p *player, b []byte) {
	if !p.Ready || p.AFK || p.Paused || p.SpecTarget != 0 || !p.fxRate.allow(s.now, 76) {
		return
	}
	typ := b[0]
	land := typ == evImpact
	old := typ == evThrow && len(b) == 30
	if !old && (!p.sharedSeats || (land && len(b) != 24) || (!land && len(b) != 38)) {
		return
	}
	x, y, z, ok := blobPos(b[1:])
	if !ok {
		return
	}
	var token uint16
	var actor uint32
	var w byte
	var at int64
	if land {
		token = binary.LittleEndian.Uint16(b[14:])
		actor = binary.LittleEndian.Uint32(b[16:])
		at, ok = s.sampleTime(binary.LittleEndian.Uint32(b[20:]))
		if !ok || token == 0 || b[13] > 3 {
			return
		}
	} else {
		actor = binary.LittleEndian.Uint32(b[13:])
		w = b[17]
		vx, vy, vz, valid := blobPos(b[18:])
		if !valid || !projectileType(w) || vx*vx+vy*vy+vz*vz > 16*16 {
			return
		}
		if !old {
			token = binary.LittleEndian.Uint16(b[30:])
			at, ok = s.sampleTime(binary.LittleEndian.Uint32(b[32:]))
			if !ok || token == 0 {
				return
			}
		}
	}
	f, known := p.flying[token]
	if known && s.now-f.started > 12000 {
		known = false
	}
	if known {
		if f.actor != actor || f.area != p.Area || f.ended != 0 || (!land && (f.weapon != w || (typ == evFlight && at <= f.last))) {
			return
		}
		// Rockets can travel much farther per tick than a thrown item.
		limit := float32(80)
		switch f.weapon {
		case 19, 20, 35, 36, 148, 149:
			limit = 550
		}
		r := 18 + limit*float32(max(at-f.last, f.last-at))/1000
		if dist2(x, y, f.x, f.y) > r*r || !between(z, f.z-r, f.z+r) {
			return
		}
		if land {
			switch f.weapon {
			case 16, 132, 39:
				if b[13] != 0 {
					return
				}
			case 18, 134:
				if b[13] != 1 {
					return
				}
			case 19, 20, 35, 36, 148, 149:
				if b[13] != 2 && b[13] != 3 {
					return
				}
			default:
				return
			}
			f.ended = s.now + 1
		}
	} else {
		if p.Dead || land {
			return
		}
		sx, sy, sz := p.X, p.Y, p.Z
		if actor != uint32(p.ID) {
			e := s.world.ents[actor]
			if e == nil || e.Owner != p.ID || (e.Kind != kindPed && e.Kind != kindVeh) {
				return
			}
			sx, sy, sz = e.X, e.Y, e.Z
		}
		// A correction can arrive before the first reliable packet.
		if dist2(sx, sy, x, y) > 55*55 || !between(z, sz-45, sz+45) {
			return
		}
		if !old {
			if p.flying == nil {
				p.flying = make(map[uint16]flight)
			}
			for k, v := range p.flying {
				if s.now-v.started > 12000 {
					delete(p.flying, k)
				}
			}
			if len(p.flying) >= 96 {
				return
			}
			f = flight{actor: actor, weapon: w, area: p.Area, started: at}
		}
	}
	if !old && (!known || at > f.last || land) {
		f.x, f.y, f.z, f.last = x, y, z, at
		p.flying[token] = f
	}
	var out wbuf
	out.u16(p.ID)
	out.b = append(out.b, b...)
	for _, o := range s.players {
		if o == p || !o.Ready || o.AFK || o.Area != p.Area || dist2(x, y, o.X, o.Y) > 350*350 {
			continue
		}
		if typ == evThrow {
			if !o.sharedSeats {
				s.sendRel(o, msgEvent, out.b[:32])
			} else {
				s.sendRel(o, msgEvent, out.b)
			}
		} else if o.sharedSeats {
			if land {
				s.sendRel(o, msgEvent, out.b)
			} else {
				s.sendUnrel(o, msgEvent, out.b)
			}
		}
	}
}

// A snapshot contains only ground fires propagated from this player's
// actions. An empty set extinguishes the last ones. No fire on a character,
// a vehicle or in a mission is represented here.
func (s *server) fireFrame(p *player, b []byte) {
	if !p.sharedSeats || !p.Ready || p.AFK || p.Paused || p.SpecTarget != 0 ||
		len(b) < 6 || b[5] > 60 || len(b) != 6+13*int(b[5]) || !p.fireRate.allow(s.now, 6) {
		return
	}
	stamp, ok := s.sampleTime(binary.LittleEndian.Uint32(b[1:]))
	if !ok || stamp <= p.fireStamp {
		return
	}
	var slots uint64
	for j := 6; j < len(b); j += 13 {
		slot := b[j]
		mask := uint64(1) << slot
		x, y, z, ok := blobPos(b[j+1:])
		if !ok || slot >= 60 || slots&mask != 0 || dist2(x, y, p.X, p.Y) > 185*185 || !between(z, p.Z-120, p.Z+120) {
			return
		}
		slots |= mask
	}
	p.fireStamp = stamp
	var out wbuf
	out.u16(p.ID)
	out.b = append(out.b, b...)
	for _, o := range s.players {
		if o != p && o.sharedSeats && o.Ready && !o.AFK && o.Area == p.Area && dist2(o.X, o.Y, p.X, p.Y) <= 340*340 {
			s.sendUnrel(o, msgEvent, out.b)
		}
	}
}

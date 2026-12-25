package main

import "encoding/binary"

// The first 28 bytes of a mission object contain its transform and parent.
// An attached object has six additional floats. Older clients omit the last
// appearance fields and may omit the area byte.
func objectParent(state []byte) uint32 {
	if len(state) < 28 {
		return 0
	}
	return binary.LittleEndian.Uint32(state[24:])
}

func objectArea(state []byte) byte {
	off := 28
	if objectParent(state) != 0 {
		off += 24
	}
	if len(state) > off {
		return state[off]
	}
	return 0
}

func (s *server) validObject(p *player, model uint16, state []byte) bool {
	if model == 0 || model >= 32768 || len(state) < 28 || !goodBasis(state[12:]) {
		return false
	}
	to := objectParent(state)
	r := rbuf{b: state[28:]}
	if to != 0 {
		parent := s.world.ents[to]
		if parent == nil || (parent.Kind != kindVeh && parent.Kind != kindPed) {
			return false
		}
		if parent.Owner != p.ID && (parent.isPlayer() || !p.stream[to] && p.Car != to) {
			return false
		}
		for i := 0; i < 6; i++ {
			v, ok := r.f32()
			if !ok || !between(v, -100, 100) {
				return false
			}
		}
	}
	if len(r.b) == 0 {
		return true
	}
	r.b = r.b[1:] // area
	if to == 0 && (len(r.b) == 6 || len(r.b) == 9) {
		r.b = r.b[6:]
	}
	if len(r.b) == 0 {
		return true
	}
	if len(r.b) != 3 || r.b[0]&^0x81 != 0 {
		return false
	}
	scale := binary.LittleEndian.Uint16(r.b[1:])
	return scale > 0 && scale <= 32000
}

// Two identical cases stacked on each other or in different interiors are
// independent. Do not merge a carried prop with a nearby static placement.
func samePlacement(a, b []byte) bool {
	if objectParent(a) != 0 || objectParent(b) != 0 || objectArea(a) != objectArea(b) {
		return false
	}
	if len(a) < 24 || len(b) < 24 {
		return false
	}
	for i := 12; i < 24; i += 2 {
		d := int(int16(binary.LittleEndian.Uint16(a[i:]))) - int(int16(binary.LittleEndian.Uint16(b[i:])))
		if d < -2458 || d > 2458 {
			return false
		}
	}
	return true
}

// The contents of a bag stay private. The visible attachment stays with
// the same motorcycle if someone is still riding it at disconnect.
func (s *server) keepBags(e *entity) bool {
	if e.Kind != kindObject {
		return false
	}
	if s.mapName == "sa" {
		if e.Model != 12247 && e.Model != 12248 {
			return false
		}
	} else if e.Model != 12483 {
		return false
	}
	id := objectParent(e.State)
	car := s.world.ents[id]
	if car == nil || car.Kind != kindVeh || car.CarKey == 0 || s.occupant(id) == nil || s.bikeBags[id] != 0 {
		return false
	}
	if s.bikeBags == nil {
		s.bikeBags = make(map[uint32]uint32)
	}
	s.bikeBags[id] = e.ID
	e.Anchor = 0
	s.world.transfer(e, 0, e.ID)
	for _, q := range s.players {
		if q.stream[e.ID] {
			s.sendRel(q, msgNew, newPayload(e, s.now))
		}
	}
	return true
}

func (s *server) reclaimBags(p *player, key uint32, model uint16, state []byte) bool {
	if len(s.bikeBags) == 0 || s.world.byKey[ownerKey(p.ID, key)] != 0 {
		return false
	}
	id := objectParent(state)
	child, ok := s.bikeBags[id]
	if !ok {
		return false
	}
	e, car := s.world.ents[child], s.world.ents[id]
	if e == nil || e.Owner != 0 || e.Model != model || car == nil || !p.hasGarageCar(car) {
		return false
	}
	delete(s.bikeBags, id)
	if p.stream[child] {
		delete(p.stream, child)
		delete(p.dirty, child)
		delete(p.lastSent, child)
		s.sendDel(p, []uint32{child})
	}
	s.world.transfer(e, p.ID, key)
	return true
}

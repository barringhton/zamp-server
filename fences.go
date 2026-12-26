package main

import "encoding/binary"

// These map panels spawn independently in each game. A non-simulated
// passenger's car goes straight through them. Forward just the impact,
// identified by the original panel position, and remember it while in use.
type brokenFence struct {
	lastNearby int64
	event      []byte
}

func fenceModel(model uint16) bool {
	switch model {
	case 1411, 1412, 1413, 1447, 1468:
		return true
	}
	return false
}

func (s *server) onFence(p *player, b []byte) {
	if len(b) != 19 || !p.sharedSeats || p.Car == 0 || p.Seat != 0 || p.Area != 0 ||
		!p.fenceRate.allow(s.now, 12) {
		return
	}
	car := s.world.ents[p.Car]
	if !s.nearCar(p, car, 10) || car.Owner != p.ID {
		return
	}
	x, y, z, ok := blobPos(b[1:])
	model := binary.LittleEndian.Uint16(b[13:])
	at, fresh := s.sampleTime(binary.LittleEndian.Uint32(b[15:]))
	if !ok || !fresh || s.now-at > 1000 || !fenceModel(model) ||
		dist2(car.X, car.Y, x, y) > 14*14 || !between(car.Z, z-6, z+6) {
		return
	}
	k := gateKey{model, 0, gateAxis(x), gateAxis(y), gateAxis(z)}
	if s.fences[k] != nil || len(s.fences) >= 256 {
		return
	}
	if s.fences == nil {
		s.fences = make(map[gateKey]*brokenFence)
	}
	// Sender zero identifies a server-confirmed impact. No client supplies
	// handles, damage values, or any command to delete a world entity.
	f := &brokenFence{lastNearby: s.now, event: append([]byte{0, 0}, b[:15]...)}
	s.fences[k] = f
	s.streamFence(k, f)
}

func (s *server) streamFence(k gateKey, f *brokenFence) {
	for _, p := range s.players {
		if !p.sharedSeats || !p.Ready || p.AFK || !k.nearby(p, 165) {
			delete(p.fenceSeen, k)
			continue
		}
		f.lastNearby = s.now
		if !p.fenceSeen[k] && k.nearby(p, 140) {
			s.sendRel(p, msgEvent, f.event)
			if p.fenceSeen == nil {
				p.fenceSeen = make(map[gateKey]bool)
			}
			p.fenceSeen[k] = true
		}
	}
}

func (s *server) tickFences() {
	if len(s.fences) == 0 || s.now < s.nextFenceCheck {
		return
	}
	s.nextFenceCheck = s.now + 400
	for k, f := range s.fences {
		s.streamFence(k, f)
		if s.now-f.lastNearby > 45000 {
			delete(s.fences, k)
		}
	}
}

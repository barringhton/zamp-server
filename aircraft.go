package main

// Only an active Crazy host with a spare A_HUNT mission can take both
// bodies. Moving the helicopter alone would leave the old pilot firing.
const msgAir = 44

func (s *server) onAir(p *player, payload []byte) {
	if len(payload) != 16 || s.auto != 5 || p.ID != s.host || !p.sharedSeats || !p.Ready ||
		p.AFK || p.Paused || p.Dead || p.changing || p.SpecTarget != 0 {
		return
	}
	r := rbuf{b: payload}
	carID, _ := r.u32()
	pilotID, _ := r.u32()
	carKey, _ := r.u32()
	pilotKey, _ := r.u32()
	car, pilot := s.world.ents[carID], s.world.ents[pilotID]
	if car == nil || pilot == nil || !p.stream[carID] || !p.stream[pilotID] ||
		car.Kind != kindVeh || car.Model != 425 || car.CarKey != 0 || car.Trailer != 0 ||
		car.Anchor > 1 || pilot.Anchor > 1 || len(car.Twins) != 0 || len(pilot.Twins) != 0 ||
		pilot.Kind != kindPed || pilot.isPlayer() || pilot.Car != carID || pilot.Owner != car.Owner ||
		pilot.script != nil || len(pilot.Spawn) < 5 || pilot.Spawn[0] != 27 || pilot.Spawn[1] != 0 || pilot.Spawn[4] != 0 ||
		len(pilot.State) <= pedStateMin || pilot.State[pedStateSeat] != 0 || pilot.State[pedStateFlags]&pedFlagDead != 0 ||
		len(car.State) < vehStateMin || car.State[47] != p.Area || pilot.State[len(pilot.State)-1] != p.Area ||
		dist2(p.X, p.Y, car.X, car.Y) > 350*350 || s.vehHasPlayer(carID) {
		return
	}
	old := s.byID[car.Owner]
	if old == nil || !old.sharedSeats || !old.AFK || old == p || old.changing {
		return
	}
	freeKey := func(k uint32, kind byte) bool {
		return byte(k>>24) == kind && k&0xffffff != 0 && s.world.byKey[ownerKey(p.ID, k)] == 0
	}
	h, ok := entityHealth(car.Kind, car.State)
	d, live := entityHealth(pilot.Kind, pilot.State)
	if !ok || h.hp <= 250 || !live || d.hp <= 0 || !freeKey(carKey, kindVeh) || !freeKey(pilotKey, kindPed) {
		return
	}

	// All requirements concern both entities and must pass before changing
	// either network key. Keep the vehicle damage applied during the pause.
	move := func(e *entity, key uint32) {
		e.Anchor = 0 // mission-created, never a shared parked car or camp actor
		s.world.transfer(e, p.ID, key)
		delete(p.stream, e.ID)
		delete(p.dirty, e.ID)
		delete(p.lastSent, e.ID)
		old.stream[e.ID] = true
		old.needRefresh = true
		w := wbuf{}
		w.u32(e.ID)
		w.u16(p.ID)
		for _, q := range s.players {
			if q != old && q != p && q.stream[e.ID] {
				s.sendRel(q, msgOwner, w.b)
				q.dirty[e.ID] = true
			}
		}
	}
	move(pilot, pilotKey)
	move(car, carKey)
	w := wbuf{}
	w.u32(carID)
	w.u32(pilotID)
	w.u16(old.ID)
	w.u16(p.ID)
	w.u32(uint32(s.now))
	w.blob(car.State)
	w.blob(pilot.State)
	s.sendRel(old, msgAir, w.b)
	s.sendRel(p, msgAir, w.b)
}

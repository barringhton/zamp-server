package main

import (
	"encoding/binary"
	"math"
)

// The reliable seat channel is negotiated at login. Legacy peers still use
// their regular ped snapshots. They cannot be forced out by another client.
const (
	msgSeat        = 41
	seatsAvailable = 0
	seatRequest    = 1
	seatChange     = 2
	seatReject     = 3
	doorSample     = 4
	seatCancel     = 5
)

type seatControl struct {
	trail *rideTrail
	// A reservation bridges the native leave/enter tasks, not the entire ride.
	enter, blocked                       uint32
	enterUntil, blockedUntil, lastReject int64
	nextPassengerSave                    int64
	doorCar                              uint32
	doorSeat                             byte
	doorUntil                            int64
	requests, doors                      rateBucket
}

func (s *server) seatOccupant(car uint32, seat byte, except *player) *player {
	if car == 0 {
		return nil
	}
	for _, q := range s.players {
		if q != except && !q.Dead && q.Car == car && q.Seat == seat {
			return q
		}
	}
	return nil
}

func (s *server) reserved(car uint32, except *player) bool {
	for _, q := range s.players {
		if q != except && q.seats.enter == car && q.seats.enterUntil > s.now && !q.Dead {
			return true
		}
	}
	return false
}

func (s *server) seatMessage(p *player, op byte, car uint32, old, next uint16, seat byte) {
	if !p.sharedSeats {
		return
	}
	w := wbuf{}
	w.u8(op)
	w.u32(car)
	w.u16(old)
	w.u16(next)
	w.u8(seat)
	if op == seatChange && old == p.ID && p.AFK {
		// By the time the menu closes the car may be kilometres away.
		w.f32(p.X)
		w.f32(p.Y)
		w.f32(p.Z)
	}
	s.sendRel(p, msgSeat, w.b)
}

func (s *server) rejectSeat(p *player, car uint32, seat byte) {
	if p.seats.blocked != car || s.now-p.seats.lastReject >= 1400 {
		s.seatMessage(p, seatReject, car, p.ID, 0, seat)
		p.seats.lastReject = s.now
	}
	if p.seats.blocked != car || s.now+800 > p.seats.blockedUntil {
		p.seats.blocked = car
		p.seats.blockedUntil = s.now + 800
	}
}

func onFoot(state []byte) []byte {
	out := append([]byte(nil), state...)
	binary.LittleEndian.PutUint32(out[pedStateCar:], 0)
	out[pedStateSeat] = 255
	return out
}

// NEW, seat changes, ownership claims and reordered SYNC all pass through
// the same occupancy rule. Never let a second ped advertise a taken seat.
func (s *server) acceptSeat(p *player, state []byte) []byte {
	id, seat, ok := pedCar(state)
	if !ok {
		return state
	}
	if state[pedStateFlags]&pedFlagDead != 0 {
		p.seats.enter = 0
		return onFoot(state)
	}
	if id == 0 {
		if seat == 255 && p.seats.blocked != 0 && s.now >= p.seats.blockedUntil {
			p.seats.blocked = 0
		}
		return state
	}
	e := s.world.ents[id]
	if seat == 255 && p.Car == id && p.Seat <= 8 {
		// Native transitions can clear the seat pointer one frame before the in-car bit.
		state = append([]byte(nil), state...)
		seat = p.Seat
		state[pedStateSeat] = seat
	}
	busy := seat > 8 || (e != nil && e.Kind != kindVeh) || s.seatOccupant(id, seat, p) != nil ||
		(seat == 0 && s.reserved(id, p)) || (p.seats.blocked == id && (s.now < p.seats.blockedUntil || p.AFK))
	if e == nil && p.sharedSeats {
		busy = true
	}
	if !busy && e != nil && p.Car != id && p.Ready && p.sharedSeats {
		x, y, z, _ := blobPos(state)
		// Allow fast vehicles and a passenger restoring a linked garage car.
		busy = dist2(x, y, e.X, e.Y) > 60*60 || math.Abs(float64(z-e.Z)) > 35
	}
	if busy {
		if seat <= 8 {
			s.rejectSeat(p, id, seat)
		}
		return onFoot(state)
	}
	// A valid new seat ends the prior ejection even if the on-foot
	// datagram was lost. Otherwise pausing revives the stale denial.
	if p.seats.blocked == id {
		p.seats.blocked = 0
	}
	if e != nil && seat > 0 && id == p.Car && seat == p.Seat && len(e.State) >= vehStateMin {
		// The first post-menu snapshot can still describe the street
		// where the passenger paused. Keep the vehicle's current point.
		x, y, z, _ := blobPos(state)
		if p.AFK || dist2(x, y, e.X, e.Y) > 25*25 || math.Abs(float64(z-e.Z)) > 12 {
			state = append([]byte(nil), state...)
			copy(state[:12], e.State[:12])
		}
	}
	if seat == 0 && p.seats.enter == id {
		p.seats.enter = 0
	}
	return state
}

func (s *server) nearCar(p *player, e *entity, radius float32) bool {
	return e != nil && e.Kind == kindVeh && p.Ready && !p.Dead && !p.AFK && !p.Paused && p.SpecTarget == 0 &&
		(e.Owner == p.ID || p.stream[e.ID]) && len(e.State) >= vehStateMin && e.State[47] == p.Area &&
		dist2(p.X, p.Y, e.X, e.Y) <= radius*radius && math.Abs(float64(p.Z-e.Z)) <= 3.5
}

func canBoardCar(car *entity) bool {
	if car == nil || car.Kind != kindVeh || len(car.State) < vehStateMin {
		return false
	}
	lock := car.State[45]
	health := math.Float32frombits(binary.LittleEndian.Uint32(car.State[36:]))
	if lock == 2 || lock == 3 || lock == 4 || lock == 7 || !(health > 0 && health <= 100000) {
		return false
	}
	var speed int64
	for j := 24; j < 30; j += 2 {
		v := int64(int16(binary.LittleEndian.Uint16(car.State[j:])))
		speed += v * v
	}
	return speed <= 1200*1200
}

func (s *server) onSeat(p *player, payload []byte) {
	if !p.sharedSeats || len(payload) < 5 {
		return
	}
	r := rbuf{b: payload}
	op, _ := r.u8()
	id, _ := r.u32()
	car := s.world.ents[id]
	if op == doorSample {
		s.onDoor(p, car, &r)
		return
	}
	if op == seatCancel {
		if len(r.b) == 0 && p.seats.enter == id && p.Car == 0 {
			p.seats.enter = 0
			if p.seats.doorCar == id {
				p.seats.doorUntil = 0
			}
		}
		return
	}
	oldID, ok := r.u16()
	if !ok || op != seatRequest || !p.seats.requests.allow(s.now, 3) {
		return
	}
	old := s.seatOccupant(id, 0, p)
	if old == nil || old.ID != oldID || !old.sharedSeats || p.Car != 0 ||
		!s.nearCar(p, car, 4.6) || s.reserved(id, p) ||
		(p.seats.blocked == id && s.now < p.seats.blockedUntil) ||
		p.seats.enterUntil > s.now && p.seats.enter != 0 {
		return
	}
	if !canBoardCar(car) {
		return
	}
	p.seats.enter, p.seats.enterUntil = id, s.now+5500
	old.seats.blocked, old.seats.blockedUntil, old.seats.lastReject = id, s.now+2800, s.now
	old.seats.enter = 0
	old.Car, old.Seat = 0, 255
	ped := s.world.ents[uint32(old.ID)]
	if ped != nil && len(ped.State) >= pedStateMin {
		body := onFoot(ped.State)
		// The driver may be paused for several minutes. Publish a safe
		// standing point beside the car before the new driver can move it.
		rx := float32(int16(binary.LittleEndian.Uint16(car.State[12:]))) / 32767
		ry := float32(int16(binary.LittleEndian.Uint16(car.State[14:]))) / 32767
		if rx*rx+ry*ry < 0.25 {
			rx, ry = 1, 0
		}
		x, y, z := car.X-rx*1.65, car.Y-ry*1.65, car.Z+0.45
		for i, v := range []float32{x, y, z} {
			binary.LittleEndian.PutUint32(body[i*4:], math.Float32bits(v))
		}
		if len(body) >= 29 {
			clear(body[23:29])
		}
		s.world.setState(ped, body, s.now)
		old.X, old.Y, old.Z = x, y, z
	}
	for _, q := range s.players {
		if q == old || q == p || q.stream[id] || car.Owner == q.ID {
			s.seatMessage(q, seatChange, id, old.ID, p.ID, 0)
		}
		if q.stream[uint32(old.ID)] {
			q.dirty[uint32(old.ID)] = true
		}
	}
}

// A passenger's native task owns only its own door, for the duration of
// the action. This never grants authority over the car position or damage.
func (s *server) onDoor(p *player, e *entity, r *rbuf) {
	seat, ok := r.u8()
	value, ok2 := r.u8()
	stamp, ok3 := r.u32()
	final, ok4 := r.u8()
	if !ok || !ok2 || !ok3 || !ok4 || final > 1 || len(r.b) != 0 || seat > 3 || !s.nearCar(p, e, 8) ||
		!p.seats.doors.allow(s.now, 32) || p.seats.doorCar != e.ID || p.seats.doorSeat != seat || p.seats.doorUntil < s.now {
		return
	}
	age := int32(uint32(s.now) - stamp)
	if age < -300 || age > 1300 {
		return
	}
	w := wbuf{}
	w.u8(doorSample)
	w.u32(e.ID)
	w.u8(seat)
	w.u8(value)
	w.u32(stamp)
	w.u8(final)
	if final != 0 {
		// Close the sending window before late opening samples arrive.
		p.seats.doorUntil = 0
	}
	for _, q := range s.players {
		if q != p && q.sharedSeats && !q.AFK && (q.ID == e.Owner || q.stream[e.ID]) {
			if final != 0 {
				s.sendRel(q, msgSeat, w.b)
			} else {
				s.sendUnrel(q, msgSeat, w.b)
			}
		}
	}
}

func (s *server) carAction(p *player, payload []byte) bool {
	if len(payload) != 23 || p.AFK || p.Dead {
		return false
	}
	ped := s.world.ents[binary.LittleEndian.Uint32(payload[13:])]
	car := s.world.ents[binary.LittleEndian.Uint32(payload[17:])]
	act, seat := payload[21], payload[22]
	if ped == nil || ped.Kind != kindPed || ped.Owner != p.ID || car == nil || car.Kind != kindVeh ||
		act < 1 || act > 3 || seat > 8 || dist2(ped.X, ped.Y, car.X, car.Y) > 18*18 {
		return false
	}
	door := seat
	if act == 1 {
		seat = 0
		if door > 1 {
			return false
		}
	} else if act == 2 && seat == 0 {
		return false
	}
	if act < 3 && s.seatOccupant(car.ID, seat, p) != nil {
		return false
	}
	if act == 1 && s.reserved(car.ID, p) {
		// Stop the second driver's native approach before both clients
		// finish sliding into the same empty seat. NPCs never evict a player.
		if ped.isPlayer() && p.sharedSeats && p.Car == 0 && s.nearCar(p, car, 12) {
			s.rejectSeat(p, car.ID, 0)
		}
		return false
	}
	if ped.isPlayer() && p.sharedSeats && seat < 4 && s.nearCar(p, car, 12) {
		// Use the same short lease as a takeover. An on-foot cancellation,
		// a successful seat snapshot, death or timeout releases it.
		if act == 1 && p.Car == 0 && canBoardCar(car) &&
			(p.seats.blocked != car.ID || s.now >= p.seats.blockedUntil) {
			p.seats.enter, p.seats.enterUntil = car.ID, s.now+5500
		}
		p.seats.doorCar, p.seats.doorSeat, p.seats.doorUntil = car.ID, door, s.now+8300
	}
	return true
}

// GTA moves seated peds with the vehicle. During a pause the passenger
// sends no movement, so interest, markers and saves need the same anchor.
func (s *server) followPausedSeat(p *player) {
	if p.Car == 0 || p.Seat == 0 || p.Seat > 8 || p.Dead || p.SpecTarget != 0 || !p.Ready {
		return
	}
	car := s.world.ents[p.Car]
	if car == nil || car.Kind != kindVeh || len(car.State) < vehStateMin {
		return
	}
	p.X, p.Y, p.Z, p.Area = car.X, car.Y, car.Z, car.State[47]
	body := s.world.ents[uint32(p.ID)]
	if body != nil && body.Car == car.ID && len(body.State) >= pedStateMin && s.now-body.StateAt >= 300 &&
		(dist2(body.X, body.Y, car.X, car.Y) > 0.25 || math.Abs(float64(car.Z-body.Z)) > 0.5) {
		state := append([]byte(nil), body.State...)
		copy(state[:12], car.State[:12])
		if len(state) > pedStateMin {
			state[len(state)-1] = p.Area
		}
		s.world.setState(body, state, s.now)
		for _, q := range s.players {
			if q.stream[body.ID] && !q.AFK {
				q.dirty[body.ID] = true
			}
		}
	}
	if s.now >= p.seats.nextPassengerSave {
		p.seats.nextPassengerSave = s.now + 3000
		s.savePassenger(p, car)
	}
}

// Keep a short stretch of actual road for passengers whose link goes
// silent. Sampling by distance keeps a parked car or a red light from
// displacing the last turn. No history is sent in normal traffic.
type rideTrail struct {
	car         uint32
	owner       uint16
	area, seat  byte
	points      [24][24]byte // position and right/forward basis from the vehicle
	head, count int
	x, y, z     float32
}

func (s *server) recordRide(p *player) {
	if !p.sharedSeats || p.Car == 0 || p.Seat == 0 || p.Seat > 8 || !p.Ready || p.Dead || p.SpecTarget != 0 || p.changing {
		p.seats.trail = nil
		return
	}
	car := s.world.ents[p.Car]
	if car == nil || car.Kind != kindVeh || car.Owner == p.ID || len(car.State) < vehStateMin {
		p.seats.trail = nil
		return
	}
	t := p.seats.trail
	area := car.State[47]
	if t == nil || t.car != car.ID || t.area != area || t.owner != car.Owner || t.seat != p.Seat {
		t = &rideTrail{car: car.ID, area: area, owner: car.Owner, seat: p.Seat}
		p.seats.trail = t
	}
	if t.count > 0 {
		dz := car.Z - t.z
		d := dist2(car.X, car.Y, t.x, t.y) + dz*dz
		if d < 3*3 {
			return
		}
		if d > 12*12 || dz*dz > 6*6 {
			t.count = 0
		} // no line across a warp or an unknown part of the road
	}
	t.x, t.y, t.z = car.X, car.Y, car.Z
	copy(t.points[t.head][:], car.State[:24])
	t.head = (t.head + 1) % len(t.points)
	t.count = min(len(t.points), t.count+1)
}

func appendTrail(p *player, e *entity, body []byte) []byte {
	t := p.seats.trail
	if t == nil || !p.sharedSeats || t.count < 3 || p.Car != e.ID || p.Seat != t.seat ||
		e.ID != t.car || e.Kind != kindVeh || e.Owner != t.owner || len(e.State) < vehStateMin || e.State[47] != t.area ||
		len(body)+1+t.count*24 > maxDatagram-hdrLen {
		return body
	}
	body = append(body, byte(t.count))
	for i := 0; i < t.count; i++ {
		j := (t.head - t.count + len(t.points) + i) % len(t.points)
		body = append(body, t.points[j][:]...)
	}
	return body
}

func (s *server) sendResume(p *player, e *entity) {
	base := newPayload(e, s.now)
	body := appendTrail(p, e, base)
	if len(body) > len(base) {
		// The missing reliable packets can hold NEW for a full retry period.
		// Send the same short route once beside a normal, time-stamped SYNC.
		// Both deliveries use the same sample and the client consumes it once.
		s.sendRoad(p, e, body[len(base):])
	}
	s.sendRel(p, msgNew, body)
}

func (s *server) sendRoad(p *player, e *entity, tail []byte) {
	w := wbuf{}
	w.u32(uint32(s.now))
	w.u8(1)
	w.u32(e.ID)
	w.u16(uint16(min(int64(65535), max(int64(0), s.now-e.StateAt))))
	w.blob(e.State)
	w.b = append(w.b, tail...)
	s.sendUnrel(p, msgSync, w.b)
}

// When the driver loses the connection, the
// server lacks the intervening positions. Accept a continuous segment only
// from that driver, touching both known endpoints of the gap. It is for
// display only and never changes the authoritative vehicle or its damage.
func driverRoad(p *player, e *entity, at int64, state, tail []byte) []byte {
	if len(tail) < 1 || tail[0] < 3 || tail[0] > 24 || len(tail) != 1+24*int(tail[0]) ||
		!p.sharedSeats || p.Dead || p.SpecTarget != 0 || p.Car != e.ID || p.Seat != 0 || e.Owner != p.ID ||
		e.Kind != kindVeh || at-e.StateAt <= 1600 || len(e.State) < vehStateMin || len(state) < vehStateMin ||
		e.State[47] != state[47] || e.State[47] != p.Area {
		return nil
	}
	endX, endY, endZ, ok := blobPos(state)
	if !ok {
		return nil
	}
	gapZ := endZ - e.Z
	if dist2(e.X, e.Y, endX, endY)+gapZ*gapZ < 30*30 && gapZ*gapZ < 36 {
		return nil
	}
	points := tail[1:]
	x, y, z := e.X, e.Y, e.Z
	start := -1
	for i := 0; i < len(points); i += 24 {
		a, b, c, ok := blobPos(points[i:])
		if !ok {
			return nil
		}
		if start < 0 {
			if dist2(x, y, a, b)+(c-z)*(c-z) > 25 {
				continue
			}
			start = i
		}
		dz := c - z
		if dist2(x, y, a, b)+dz*dz > 145 || dz*dz > 36 {
			return nil
		}
		x, y, z = a, b, c
	}
	if start < 0 || len(points)-start < 3*24 || dist2(x, y, endX, endY)+(endZ-z)*(endZ-z) > 25 {
		return nil
	}
	return append([]byte{byte((len(points) - start) / 24)}, points[start:]...)
}

func (s *server) shareRoad(e *entity, tail []byte) {
	for _, q := range s.players {
		if q.Car == e.ID && q.Seat > 0 && q.Seat <= 8 && q.sharedSeats && q.Ready && !q.Dead && !q.AFK && q.stream[e.ID] {
			s.sendRoad(q, e, tail)
		}
	}
}

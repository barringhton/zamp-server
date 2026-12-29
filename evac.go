package main

import "strings"

// One monotonic deadline survives the caller's death, a paused teammate,
// and host migration. Only the last disconnect or a completed/expired
// extraction ends it. The site numbers match SALVAT's SAVE1..SAVE10.
type extractionPoint struct{ x, y, z float32 }

var mainland = []extractionPoint{
	{338.08, 2533.28, 16.80}, {-2228.37, 2326.53, 7.55}, {-396.56, -1832.21, 2.4},
	{2940.3, -2051.51, 3.55}, {-2947.7, 501.76, 2.43}, {2293.76, 540.33, 1.79},
	{-1464.61, 1086.09, 1.59}, {2093.39, 2414.11, 74.58}, {836.86, -2060.23, 12.87}, {-779.59, 2424.64, 157.14},
}
var united = []extractionPoint{{194.32, -2426.15, 10.12}, {-2293.02, 505.56, 2.6}, {139.58, 652.18, 11.82}, {2942.3, 180.88, 12.38}}

func (s *server) rescueSite(x, y, z float32) (byte, extractionPoint) {
	sites := mainland
	if s.mapName != "sa" {
		sites = united
	}
	for i, pt := range sites {
		if dist2(x, y, pt.x, pt.y) <= 65*65 && z >= pt.z-25 && z <= pt.z+25 {
			return byte(i + 1), pt
		}
	}
	return 0, extractionPoint{}
}

// A call keeps its ID across timer corrections and owner changes. A delayed
// result from an earlier life cannot complete a new extraction.
func (s *server) evacReport(p *player, b []byte) bool {
	r := rbuf{b: b}
	id, ok := r.u32()
	return ok && id == s.evacCall && s.evacActive && p.ID == s.evacFrom && !p.extracted && !p.Dead && p.Ready && p.Area == 0 && p.SpecTarget == 0
}

func (s *server) rescueModel(model uint16) bool {
	if s.mapName != "sa" {
		if s.evacSite == 1 || s.evacSite == 2 {
			return model == 15363 || model == 15346 || model == 15553
		}
		return model == 15242 || model == 15589
	}
	switch s.evacSite {
	case 1:
		return model == 511
	case 2, 8, 10:
		return model == 487
	default:
		return model == 473
	}
}

func (s *server) boardingReport(p *player, b []byte) (extractionPoint, uint16, bool) {
	if len(b) != 18 || !s.evacReport(p, b) || dist2(p.X, p.Y, s.evacX, s.evacY) > 100*100 {
		return extractionPoint{}, 0, false
	}
	r := rbuf{b: b[4:]}
	model, _ := r.u16()
	x, _ := r.f32()
	y, _ := r.f32()
	z, _ := r.f32()
	return extractionPoint{x, y, z}, model, s.rescueModel(model) && dist2(x, y, s.evacX, s.evacY) <= 100*100 && between(z, s.evacZ-35, s.evacZ+35)
}

func (s *server) sendEvac(p *player) {
	w := wbuf{}
	w.u16(s.evacFrom)
	w.u8(evEvac)
	w.f32(s.evacX)
	w.f32(s.evacY)
	w.f32(s.evacZ)
	w.u32(uint32(s.evacUntil))
	w.u32(s.evacSeq)
	if s.evacActive {
		w.u8(s.evacSite)
	} else {
		w.u8(0)
	}
	if s.evacBoarding && s.evacActive {
		w.u8(1)
	} else {
		w.u8(0)
	}
	w.u32(s.evacCall)
	if s.evacActive && s.evacBoarding {
		w.f32(s.evacPickup.x)
		w.f32(s.evacPickup.y)
		w.f32(s.evacPickup.z)
	}
	// Trailing capability byte. Existing clients stop reading after pickup.
	if s.evacActive {
		w.u8(1)
		w.u16(s.evacModel)
		w.u32(s.evacVehicle)
		w.f32(s.evacFlare.x)
		w.f32(s.evacFlare.y)
		w.f32(s.evacFlare.z)
		if s.waitingForRescue(p) {
			w.u8(1)
		} else {
			w.u8(0)
		}
		var phase byte
		if p.ID == s.evacFrom {
			if s.evacAwaiting {
				phase = 1 // hold at the dock
			}
		} else if pilot := s.byID[s.evacFrom]; s.evacBoarding && !s.evacAwaiting && pilot != nil &&
			pilot.rescueWaiting && pilot.rescueCall == s.evacCall && p.rescueCall == s.evacCall &&
			s.nearRescue(p, p.rescueWaiting) {
			phase = 2 // match the native fade before SALVAT swaps drivers
		}
		w.u8(phase)
	}
	s.sendRel(p, msgEvent, w.b)
}

func (s *server) syncEvac() {
	s.evacAwaiting = s.awaitingSwimmers()
	s.evacSeq++
	s.evacNext = s.now + 5000
	for _, p := range s.players {
		// Victory arrives in the profile message. A cancellation delivered
		// ahead of it must not eject a passenger into open water.
		if !p.extracted {
			s.sendEvac(p)
		}
	}
}

// Keep the boat at the pier for nearby survivors. Only an active player
// who can board the same call may hold it, and never past the deadline.
func (s *server) awaitingSwimmers() bool {
	if !s.evacActive || !s.evacBoarding || s.evacFrom == 0 || s.evacUntil-s.now <= 1500 ||
		(s.evacModel != 473 && s.evacModel != 15242 && s.evacModel != 15589) {
		return false
	}
	at := s.evacPickup
	for _, p := range s.players {
		if p.ID != s.evacFrom && p.rescueAttachUntil > s.now && s.waitingForRescue(p) {
			return true
		}
		if p.ID != s.evacFrom && p.rescueCall == s.evacCall && !p.rescueWaiting &&
			rescuePlayer(p) && p.Car == 0 && dist2(p.X, p.Y, at.x, at.y) <= 32*32 &&
			between(p.Z, at.z-12, at.z+12) {
			return true
		}
	}
	return false
}

func (s *server) cancelEvac() {
	if !s.evacActive {
		return
	}
	s.evacActive = false
	s.syncEvac()
}

// Resolve the vehicle from the pilot's live stream. Never use a peer-supplied
// handle or force a passenger into the driver's seat.
func (s *server) rescueVehicle(p *player, at extractionPoint, model uint16) uint32 {
	var id uint32
	best := float32(12 * 12)
	for _, e := range s.world.ents {
		if e.Kind != kindVeh || e.Owner != p.ID || e.Model != model || !between(e.Z, at.z-6, at.z+6) {
			continue
		}
		if d := dist2(e.X, e.Y, at.x, at.y); d < best {
			best, id = d, e.ID
		}
	}
	return id
}

func rescuePlayer(p *player) bool {
	return p.Ready && p.profileReady && !p.extracted && !p.Dead && !p.AFK && !p.Paused && p.pauseHint == 0 &&
		p.SpecTarget == 0 && p.HP > 0 && p.Area == 0
}

func (s *server) nearRescue(p *player, dock bool) bool {
	return s.reachedTransport(p, dock, false)
}

func (s *server) reachedTransport(p *player, dock, swimmer bool) bool {
	if !rescuePlayer(p) || p.Car != 0 && p.Car != s.evacVehicle {
		return false
	}
	at := s.evacPickup
	// Use matches the native pier box. Walking or swimming right up to
	// the vehicle requires no key, including a brief replication margin.
	if dock {
		// Native prompt opens at 20 m and closes at 22 m. Allow half
		// a metre for the last movement sample in transit.
		return between(p.X, at.x-22.5, at.x+22.5) && between(p.Y, at.y-22.5, at.y+22.5) && between(p.Z, at.z-10.5, at.z+10.5)
	}
	near := func(x, y, z float32) bool {
		d := dist2(p.X, p.Y, x, y)
		if d <= 6*6 && between(p.Z, z-5, z+5) {
			return true
		}
		// Allow a little movement between the last swim sample and the
		// explicit boarding request. Never expand passive victory credit.
		return swimmer && (s.evacModel == 473 || s.evacModel == 15242 || s.evacModel == 15589) &&
			d <= 11*11 && between(p.Z, z-3.5, z+1.5)
	}
	if near(at.x, at.y, at.z) {
		return true
	}
	e := s.world.ents[s.evacVehicle]
	return e != nil && e.Kind == kindVeh && e.Model == s.evacModel && e.Owner == s.evacFrom &&
		dist2(e.X, e.Y, at.x, at.y) <= 12*12 && near(e.X, e.Y, e.Z)
}

func (s *server) waitingForRescue(p *player) bool {
	return s.evacActive && s.evacBoarding && p.rescueWaiting && p.rescueCall == s.evacCall && s.nearRescue(p, true)
}

func (s *server) acceptBoarding(p *player, gear []byte) {
	p.rescueWaiting = true
	// A reservation and its first native confirmation may save fresh
	// equipment even after a regular save. Never spawn on the boat.
	if s.accounts != nil && len(gear) == gearBytes && gear[4]&128 != 0 {
		r := rbuf{b: gear}
		if v, ok := r.u32(); ok && v == p.profileVersion {
			s.applyGear(p, gear, false)
		}
	}
}

func (s *server) rescueJoin(p *player, b []byte) {
	if (len(b) != 5 && len(b) != 5+gearBytes) || !s.evacActive || !rescuePlayer(p) {
		return
	}
	r := rbuf{b: b}
	call, _ := r.u32()
	if call != s.evacCall || b[4] > 4 || b[4] == 0 && len(b) != 5 {
		return
	}
	if b[4] == 4 {
		if p.ID != s.evacFrom && p.rescueAttachUntil > s.now && s.now < s.evacUntil && s.waitingForRescue(p) {
			p.rescueAttachUntil = 0
			s.acceptBoarding(p, b[5:])
			if s.evacAwaiting && !s.awaitingSwimmers() {
				s.syncEvac()
			}
		}
		return
	}
	if p.rescueCall != call {
		p.rescueCall, p.rescueWaiting, p.rescueAttachUntil = call, false, 0
	}
	// The controller is already inside the native boarding branch.
	// This only cues the other cameras. Winning still requires evEscaped.
	if b[4] == 3 {
		if p.ID == s.evacFrom && s.evacBoarding && s.now < s.evacUntil && !p.rescueWaiting && s.nearRescue(p, true) {
			s.acceptBoarding(p, b[5:])
			s.syncEvac()
		}
		return
	}
	if b[4] == 0 || !s.evacBoarding || s.now > s.evacUntil || p.ID == s.evacFrom || s.waitingForRescue(p) || !s.reachedTransport(p, b[4] == 1, b[4] == 2) {
		return
	}
	if s.evacVehicle == 0 && s.byID[s.evacFrom] != nil {
		s.evacVehicle = s.rescueVehicle(s.byID[s.evacFrom], s.evacPickup, s.evacModel)
	}
	if s.evacVehicle == 0 || !p.stream[s.evacVehicle] {
		return
	}
	if len(b) == 5+gearBytes {
		p.rescueAttachUntil = s.now + 1750
	}
	s.acceptBoarding(p, b[5:])
	s.evacSeq++
	s.sendEvac(p)
	s.sysL(p, "Вы на борту. Ждём остальных.", "On board. Waiting for the others.")
}

func (s *server) finishRescue(p *player) {
	names := []string{p.Nick}
	if s.evacVehicle == 0 {
		s.evacVehicle = s.rescueVehicle(p, s.evacPickup, s.evacModel)
	}
	for _, o := range s.players {
		if o != p {
			if o.rescueCall != s.evacCall || !s.nearRescue(o, o.rescueWaiting) {
				continue
			}
			names = append(names, o.Nick)
		}
		if !o.profileReady {
			continue
		}
		o.profile.Rescues++
		o.profile.Achievements[3] = 1
		o.queueProfile()
		if s.accounts != nil {
			o.extracted = true
			w := wbuf{}
			w.u32(o.profileVersion)
			if o != p {
				w.u32(s.evacCall)
				w.u32(s.evacVehicle)
				w.u16(s.evacModel)
				w.u8(s.evacSite)
			}
			s.sendRel(o, msgProfile, w.b)
		}
	}
	s.cancelEvac()
	if len(names) == 1 {
		s.sysAllL(p.Nick+" спасся!", p.Nick+" escaped!")
	} else {
		team := strings.Join(names, ", ")
		s.sysAllL("Спаслись: "+team, "Escaped: "+team)
	}
}

// An absent caller does not cancel the team's signal. A defender on foot
// at the site can take over the native vehicle sequence after a respawn.
func (s *server) findDefender() uint16 {
	var next uint16
	for _, o := range s.players {
		if rescuePlayer(o) && o.Car == 0 &&
			dist2(o.X, o.Y, s.evacX, s.evacY) < 30*30 && o.Z > s.evacZ-12 && o.Z < s.evacZ+12 &&
			(next == 0 || o.ID < next) {
			next = o.ID
		}
	}
	return next
}
func (s *server) leaveEvac(p *player) {
	p.rescueCall, p.rescueWaiting, p.rescueAttachUntil = 0, false, 0
	if !s.evacActive || s.evacFrom != p.ID {
		return
	}
	s.evacFrom = 0
	// A replacement SALVAT controller must fly/drive the transport in
	// again. Don't spend boarding seconds until it actually arrives.
	if s.evacBoarding {
		if s.now >= s.evacUntil {
			s.cancelEvac()
			return
		}
		s.evacTimeLeft = max(1000, s.evacUntil-s.now)
		for _, q := range s.players {
			q.rescueWaiting, q.rescueAttachUntil = false, 0
		}
		s.evacBoarding = false
		s.evacModel, s.evacVehicle = 0, 0
		s.evacPickup = extractionPoint{s.evacX, s.evacY, s.evacZ}
		s.evacUntil = s.now
	} else if s.now > s.evacUntil && s.evacTimeLeft == 0 {
		// Death during the vehicle approach, after the defence clock expired.
		s.evacUntil = s.now
		s.evacTimeLeft = 30000
	}
	s.syncEvac()
}
func (s *server) tickEvac() {
	if !s.evacActive {
		return
	}
	if len(s.players) == 0 || s.now >= s.evacUntil+60000 || (s.evacBoarding && s.now >= s.evacUntil+1200) {
		s.cancelEvac()
		return
	}
	if s.evacFrom == 0 && s.tickN%5 == 0 {
		// Once the transport has gone, don't start another approach.
		if (s.evacBoarding && s.now >= s.evacUntil) || (!s.evacBoarding && s.now >= s.evacUntil+10000) {
			s.cancelEvac()
			s.sysAllL("Точка спасения оставлена.", "Rescue site abandoned.")
			return
		}
		if next := s.findDefender(); next != 0 {
			s.evacFrom = next
			p := s.byID[next]
			s.evacFlare = extractionPoint{p.X, p.Y, p.Z - 1}
			s.syncEvac()
			s.sysL(s.byID[next], "Вы ведёте спасение. Оставайтесь у точки.", "You have the radio. Hold the rescue site.")
			return
		}
	}
	if s.evacBoarding && s.tickN%4 == 0 && s.awaitingSwimmers() != s.evacAwaiting {
		s.syncEvac()
		return
	}
	if s.now >= s.evacNext && s.now < s.evacUntil {
		if s.evacBoarding && s.evacVehicle == 0 && s.byID[s.evacFrom] != nil {
			s.evacVehicle = s.rescueVehicle(s.byID[s.evacFrom], s.evacPickup, s.evacModel)
		}
		s.syncEvac()
	}
}

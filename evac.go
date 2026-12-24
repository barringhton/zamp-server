package main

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
	return ok && id == s.evacCall && s.evacActive && p.ID == s.evacFrom && !p.Dead && p.Ready && p.Area == 0 && p.SpecTarget == 0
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
	s.sendRel(p, msgEvent, w.b)
}

func (s *server) syncEvac() {
	s.evacSeq++
	s.evacNext = s.now + 5000
	for _, p := range s.players {
		s.sendEvac(p)
	}
}
func (s *server) cancelEvac() {
	if !s.evacActive {
		return
	}
	s.evacActive = false
	s.syncEvac()
}

// An absent caller does not cancel the team's signal. A defender on foot
// at the site can take over the native vehicle sequence after a respawn.
func (s *server) findDefender() uint16 {
	var next uint16
	for _, o := range s.players {
		if o.Ready && o.profileReady && !o.Dead && !o.AFK && o.HP > 0 && o.Area == 0 && o.Car == 0 &&
			dist2(o.X, o.Y, s.evacX, s.evacY) < 30*30 && o.Z > s.evacZ-12 && o.Z < s.evacZ+12 &&
			(next == 0 || o.ID < next) {
			next = o.ID
		}
	}
	return next
}
func (s *server) leaveEvac(p *player) {
	if !s.evacActive || s.evacFrom != p.ID {
		return
	}
	s.evacFrom = 0
	// Keep the same phase and absolute deadline, even when the caller
	// dies during the approach. The vehicle belongs to the old world.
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
			s.syncEvac()
			s.sysL(s.byID[next], "Вы ведёте спасение. Оставайтесь у точки.", "You have the radio. Hold the rescue site.")
			return
		}
	}
	if s.now >= s.evacNext && s.now < s.evacUntil {
		s.syncEvac()
	}
}

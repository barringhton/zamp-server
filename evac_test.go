package main

import (
	"encoding/binary"
	"math"
	"testing"
)

func rescueMessage(id uint32, how byte, gear []byte) []byte {
	w := wbuf{}
	w.u8(evRescueJoin)
	w.u32(id)
	w.u8(how)
	return append(w.b, gear...)
}

func TestRescueWaveAfterNearbyHostChange(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	a.X, a.Y, b.X, b.Y = -390, -1828, -393, -1828
	s.updatePopulation()
	if b.zoneLeader != a.ID || b.zoneFlags != stopBoth {
		t.Fatal("expected a single generator before the call")
	}
	s.evacActive, s.evacFrom, s.evacX, s.evacY = true, b.ID, -390, -1828
	var crowd []*entity
	for i := uint32(1); i <= 8; i++ {
		state := append(pedBlob(a.X+float32(90+i*6), a.Y, 0, 0, 255, 90), 0)
		e, _ := s.world.register(a.ID, i, kindPed, 40, []byte{pedZombie, 0, 0, 0, 0}, state, s.now)
		if e == nil {
			t.Fatal("missing ambient zombie")
		}
		crowd = append(crowd, e)
	}
	s.updatePopulation()
	if a.zoneFlags != stopBoth || b.zoneFlags != 0 || a.zoneLeader != b.ID {
		t.Fatal("distant ambient zombies blocked the rescue wave")
	}
	for _, e := range crowd[:5] {
		e.X, e.Y = s.evacX+49, s.evacY
	}
	s.updatePopulation()
	if b.zoneFlags != stopCommon {
		t.Fatal("nearby attackers must still prevent a second full batch")
	}
	crowd[0].X = s.evacX + 51
	s.updatePopulation()
	if b.zoneFlags != 0 || len(s.world.ents) < len(crowd) {
		t.Fatal("the caller must resume without despawning the previous host's actors")
	}
}

func testRescueBoat(t *testing.T) (*server, *player, *player) {
	t.Helper()
	s, a, b := syncPair(t, "survival")
	s.accounts = &authService{}
	s.cfg.RescueSeconds = 480
	pt := mainland[2]
	for _, p := range []*player{a, b} {
		p.X, p.Y, p.Z = pt.x, pt.y, pt.z
		p.profileReady, p.profileVersion, p.playMode = true, 27, 1
		p.InvKnown, p.Inv[invRadioIdx] = true, 1
	}
	w := wbuf{}
	w.u8(evEvac)
	w.f32(a.X)
	w.f32(a.Y)
	w.f32(a.Z)
	w.u32(1)
	s.onEvent(a, w.b)
	if s.evacSite != 3 || !s.evacActive || s.evacUntil != s.now+480000 {
		t.Fatal("radio did not start native site 3 on the server clock")
	}
	for _, p := range []*player{a, b} {
		s.onEvent(p, rescueMessage(s.evacCall, 0, nil))
	}
	s.now = s.evacUntil
	v := vehBlobWithTrailer(-384, -1845, 0, 0)
	binary.LittleEndian.PutUint32(v[36:], math.Float32bits(873))
	boat, _ := s.world.register(a.ID, 8, kindVeh, 473, nil, v, s.now)
	b.stream[boat.ID] = true
	s.onEvent(a, boardingEvent(evBoarding, s.evacCall, 473, -384, -1845, 0))
	if !s.evacBoarding || s.evacVehicle != boat.ID || !s.evacAwaiting {
		t.Fatal("boat left before swimmers could board")
	}
	return s, a, b
}

func rescueGear(version, ammo uint32) []byte {
	b := make([]byte, gearBytes)
	binary.LittleEndian.PutUint32(b, version)
	b[4] = 128 | 6
	pos := 33 + 7*6
	b[pos] = 38
	binary.LittleEndian.PutUint32(b[pos+1:], ammo)
	binary.LittleEndian.PutUint16(b[pos+5:], uint16(ammo%500))
	return b
}

func TestRescueSeatAndEquipment(t *testing.T) {
	s, a, b := testRescueBoat(t)
	// The caller was first on deck and a team-mate fired through the request.
	s.onEvent(a, rescueMessage(s.evacCall, 3, rescueGear(27, 1677)))
	if !s.waitingForRescue(a) || !s.awaitingSwimmers() {
		t.Fatal("pilot released before defender boarded")
	}
	b.Y = -1824
	s.onEvent(b, rescueMessage(s.evacCall, 2, rescueGear(27, 1111)))
	if b.rescueWaiting {
		t.Fatal("walk-up from the pier was auto-accepted")
	}
	b.profileAt = s.now - 150
	s.onEvent(b, rescueMessage(s.evacCall, 1, rescueGear(27, 613)))
	if !s.waitingForRescue(b) || !s.awaitingSwimmers() || b.profile.Guns[6].Ammo != 613 {
		t.Fatal("missing reservation or pre-seat save")
	}
	s.now += 315
	s.onEvent(b, rescueMessage(s.evacCall, 4, rescueGear(27, 611)))
	s.onEvent(b, rescueMessage(s.evacCall, 4, rescueGear(27, 333)))
	if s.awaitingSwimmers() || b.profile.Guns[6].Ammo != 611 || b.profile.Saved {
		t.Fatal("missed the final rounds, duplicate reply, or bad spawn")
	}
	result := boardingEvent(evEscaped, s.evacCall, 473, -384, -1845, 0)
	s.onEvent(a, result)
	s.onEvent(a, result)
	for _, p := range []*player{a, b} {
		if !p.extracted || p.profile.Rescues != 1 || p.profile.Achievements[3] != 1 {
			t.Fatalf("%v: rescue not awarded exactly once", p.Nick)
		}
		want := 4
		if p == b {
			want = 15
		}
		count := 0
		for _, packet := range p.S.pending {
			if packet.typ == msgProfile {
				count++
				if len(packet.body) != want+2 {
					t.Fatalf("profile result length %d", len(packet.body)-2)
				}
				if p == b && (binary.LittleEndian.Uint32(packet.body[6:]) != s.evacCall || binary.LittleEndian.Uint32(packet.body[10:]) != s.evacVehicle || packet.body[16] != 3) {
					t.Fatal("missing rescue route for passenger")
				}
			}
		}
		if count != 1 {
			t.Fatalf("%s got %d profile results", p.Nick, count)
		}
	}
}

func TestLastSecondSwimmerBelowPier(t *testing.T) {
	s, a, b := testRescueBoat(t)
	s.now = s.evacUntil - 810
	b.X, b.Y, b.Z = -384, -1835.5, 12
	req := rescueMessage(s.evacCall, 2, rescueGear(27, 419))
	s.onEvent(b, req)
	if b.rescueWaiting {
		t.Fatal("auto-boarded from the deck")
	}
	b.Z = -0.5
	if s.nearRescue(b, false) {
		t.Fatal("ordinary extraction radius changed without a request")
	}
	s.now += 300
	s.onEvent(b, req)
	if !s.waitingForRescue(b) {
		t.Fatal("missed the swimmer after a stale position")
	}
	s.onEvent(a, boardingEvent(evEscaped, s.evacCall, 473, -384, -1845, 0))
	if !b.extracted || b.profile.Rescues != 1 {
		t.Fatal("confirmed passenger left behind")
	}
}

func TestRescueWalkUpAndTimeout(t *testing.T) {
	s, _, b := testRescueBoat(t)
	b.X, b.Y, b.Z = -385, -1844, -0.65
	s.onEvent(b, rescueMessage(s.evacCall, 2, rescueGear(27, 398)))
	if !s.waitingForRescue(b) {
		t.Fatal("missed swimmer alongside the boat")
	}
	s.now += 1800
	s.onEvent(b, rescueMessage(s.evacCall, 4, rescueGear(27, 320)))
	if s.awaitingSwimmers() || b.profile.Guns[6].Ammo != 398 {
		t.Fatal("late seat confirmation overwrote fallback")
	}
	s.now = s.evacUntil + 1300
	s.tickEvac()
	if s.evacActive || s.waitingForRescue(b) || b.extracted {
		t.Fatal("unconfirmed ending survived deadline")
	}
}

func TestRescueSeatRestrictions(t *testing.T) {
	s, a, b := testRescueBoat(t)
	// No stale or malformed request can move a character.
	for _, body := range [][]byte{nil, {1, 1, 1, 1}, rescueMessage(s.evacCall-1, 1, nil), rescueMessage(s.evacCall, 1, []byte{2}), rescueMessage(s.evacCall, 5, nil), rescueMessage(s.evacCall, 3, nil), rescueMessage(s.evacCall, 4, nil)} {
		s.onEvent(b, body)
		if b.rescueWaiting {
			t.Fatal("accepted invalid request")
		}
	}
	request := rescueMessage(s.evacCall, 1, nil)
	b.stream[s.evacVehicle] = false
	s.onEvent(b, request)
	if b.rescueWaiting {
		t.Fatal("seated without a vehicle")
	}
	b.stream[s.evacVehicle] = true
	b.Paused = true
	s.onEvent(b, request)
	if b.rescueWaiting || s.awaitingSwimmers() {
		t.Fatal("paused player held departure")
	}
	b.Paused = false
	b.Dead = true
	s.onEvent(b, request)
	if b.rescueWaiting || s.awaitingSwimmers() {
		t.Fatal("dead player held departure")
	}
	b.Dead = false
	b.X += 70
	s.onEvent(b, request)
	if b.rescueWaiting || s.awaitingSwimmers() {
		t.Fatal("distant player held departure")
	}
	s.onEvent(a, boardingEvent(evEscaped, s.evacCall, 473, -384, -1845, 0))
	if !a.extracted || b.extracted || b.profile.Rescues != 0 {
		t.Fatal("gave victory outside extraction")
	}
}

func TestRescueHandoverKeepsRemainingTime(t *testing.T) {
	s, a, b := testRescueBoat(t)
	s.onEvent(b, rescueMessage(s.evacCall, 1, nil))
	s.now = s.evacUntil - 12600
	a.Dead = true
	s.leaveEvac(a)
	if b.rescueWaiting || s.waitingForRescue(b) || s.evacVehicle != 0 || s.evacTimeLeft != 12600 {
		t.Fatal("abandoned old pilot with passengers attached")
	}
	s.tickN = 5
	s.tickEvac()
	if s.evacFrom != b.ID || s.evacBoarding {
		t.Fatal("defender did not take over")
	}
	s.now += 15700
	s.onEvent(a, boardingEvent(evBoarding, s.evacCall, 473, -384, -1845, 0))
	if s.evacBoarding {
		t.Fatal("accepted old pilot")
	}
	s.onEvent(b, boardingEvent(evBoarding, s.evacCall, 473, -384, -1845, 0))
	if !s.evacBoarding || s.evacUntil != s.now+12600 {
		t.Fatal("repeated approach spent the boarding clock")
	}
}

package main

import (
	"encoding/binary"
	"math"
	"testing"
)

// Use the same records as the game wire format. No game files or saved
// accounts are required to exercise packet ordering and ownership.
func syncPair(t *testing.T, mode string) (*server, *player, *player) {
	t.Helper()
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.now = 10000
	s.applyMode(mode, false)
	join := func(id uint16, nick string) *player {
		p := &player{ID: id, Key: nick, Nick: nick, S: newSession(), HP: 100, Seat: 255, Ready: true, sharedSeats: true,
			stream: map[uint32]bool{}, dirty: map[uint32]bool{}, lastSent: map[uint32]int64{}}
		s.players[p.Key], s.byID[id] = p, p
		s.world.register(id, 0, kindPed, 7, []byte{4}, pedBlob(0, 0, 0, 0, 255, 100), s.now)
		return p
	}
	a, b := join(1, "North"), join(2, "South")
	s.host = a.ID
	return s, a, b
}

func TestParkingTwinsTrackSlotsAcrossHandleChanges(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	park := func(p *player, key, slot uint32, x float32) {
		w := wbuf{}
		w.u32(key)
		w.u8(kindVeh)
		w.u16(15472)
		w.blob([]byte{0, 0})
		w.blob(vehBlobWithTrailer(x, 0, 13, 0))
		w.u32(0x5F2400 + slot)
		s.onNew(p, w.b)
	}
	park(a, 501, 77, 0)
	park(a, 502, 78, 4)
	first := s.world.ents[s.world.byKey[ownerKey(a.ID, 501)]]
	second := s.world.ents[s.world.byKey[ownerKey(a.ID, 502)]]
	park(b, 650, 77, 0)
	park(b, 650, 77, 0)
	// The engine released the local vehicle and PARK_C regenerated it
	// beside another identical model before its old handle was retired.
	park(b, 651, 77, 3.9)
	park(b, 652, 78, 4.1)
	if len(s.world.ents) != 4 || first.Twins[b.ID] != 651 || second.Twins[b.ID] != 652 {
		t.Fatalf("wrong parking assignment: entities=%d twins=%v / %v", len(s.world.ents), first.Twins, second.Twins)
	}
	if !s.handOff(first) || first.Owner != b.ID || first.Key != 651 {
		t.Fatal("the latest native vehicle must survive departure of its first owner")
	}
}

func TestParkingPlanSurvivesJoinAndVehicleUse(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	const x, heading, model = 0x629c + 77*4, 0x6b48 + 77*4, 0x698c + 77*4
	update := func(p *player, flags byte, px, angle float32, car uint32) {
		w := wbuf{}
		w.u8(flags)
		w.u16(3)
		w.u32(x)
		w.f32(px)
		w.u32(heading)
		w.f32(angle)
		w.u32(model)
		w.u32(car)
		s.onState(p, w.b)
	}
	update(a, stateSeed, 2124.515, 359.734, 15472)
	update(b, stateSeed|stateSeedAck, 1389.336, 335.442, 0)
	if s.state.vals[model] != 15472 {
		t.Fatal("regeneration removed the original parked vehicle")
	}
	update(b, 0, 1389.336, 335.442, 0)
	if s.state.vals[x] != int32(math.Float32bits(2124.515)) || s.state.vals[heading] != int32(math.Float32bits(359.734)) || s.state.vals[model] != 0 {
		t.Fatal("parking coordinates must stay fixed when the vehicle is taken")
	}
}

func TestSimultaneousDriverApproaches(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	v := vehBlobWithTrailer(0, 0, 0, 0)
	binary.LittleEndian.PutUint32(v[36:], math.Float32bits(1000))
	car, _ := s.world.register(a.ID, 8, kindVeh, 411, nil, v, s.now)
	b.stream[car.ID] = true
	action := func(p *player, act, door byte) bool {
		var payload [23]byte
		payload[0], payload[21], payload[22] = evCarAct, act, door
		binary.LittleEndian.PutUint32(payload[13:], uint32(p.ID))
		binary.LittleEndian.PutUint32(payload[17:], car.ID)
		return s.carAction(p, payload[:])
	}
	cancel := wbuf{}
	cancel.u8(seatCancel)
	cancel.u32(car.ID)
	car.State[45] = 2
	action(a, 1, 0)
	if a.seats.enter != 0 {
		t.Fatal("a locked car was reserved")
	}
	car.State[45] = 0
	if !action(a, 1, 1) || action(b, 1, 0) || a.seats.enter != car.ID || b.seats.enter != 0 {
		t.Fatal("two approaches through different doors won the driver seat")
	}
	if !action(b, 2, 2) {
		t.Fatal("an unrelated passenger door was blocked")
	}
	s.onSeat(b, cancel.b)
	if !s.reserved(car.ID, b) {
		t.Fatal("another player could cancel the first driver's approach")
	}
	s.onSeat(a, cancel.b)
	s.now += 900
	if s.reserved(car.ID, b) || !action(b, 1, 0) || b.seats.enter != car.ID {
		t.Fatal("abandoned approach kept the driver seat")
	}
	s.now += 5600
	if !action(a, 1, 1) || a.seats.enter != car.ID {
		t.Fatal("unconfirmed entry did not expire")
	}
	drive := pedBlob(0, 0, 0, car.ID, 0, 100)
	if got, _, _ := pedCar(s.acceptSeat(b, drive)); got != 0 {
		t.Fatal("late seat snapshot stole a reservation")
	}
	s.notePlayer(a, s.acceptSeat(a, drive))
	if a.seats.enter != 0 || a.Car != car.ID || action(b, 1, 0) {
		t.Fatal("occupied car must use the driver swap path")
	}
}

func TestDriverSwapReservesExactlyOneSeat(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	v := vehBlobWithTrailer(0, 0, 0, 0)
	binary.LittleEndian.PutUint32(v[36:], math.Float32bits(873))
	car, _ := s.world.register(a.ID, 8, kindVeh, 411, nil, v, s.now)
	b.stream[car.ID] = true
	a.Car, a.Seat = car.ID, 0
	driving := pedBlob(0, 0, 0, car.ID, 0, 100)
	s.world.setState(s.world.ents[uint32(a.ID)], driving, s.now)
	w := wbuf{}
	w.u8(seatRequest)
	w.u32(car.ID)
	w.u16(a.ID)
	car.State[45] = 2
	s.onSeat(b, w.b)
	if a.Car != car.ID || b.seats.enter != 0 {
		t.Fatal("locked car changed driver")
	}
	car.State[45] = 0
	binary.LittleEndian.PutUint16(car.State[24:], 1500)
	s.onSeat(b, w.b)
	if a.Car != car.ID || b.seats.enter != 0 {
		t.Fatal("moving car changed driver")
	}
	binary.LittleEndian.PutUint16(car.State[24:], 0)
	a.AFK = true
	s.onSeat(b, w.b)
	if a.Car != 0 || a.Seat != 255 || b.seats.enter != car.ID || s.world.ents[uint32(a.ID)].Car != 0 || a.X == 0 {
		t.Fatal("paused driver was not placed outside")
	}
	s.now += 3001
	a.AFK = false
	if id, _, _ := pedCar(s.acceptSeat(a, driving)); id != 0 {
		t.Fatal("stale driver's snapshot beat the reservation")
	}
	if id, seat, _ := pedCar(s.acceptSeat(b, driving)); id != car.ID || seat != 0 || b.seats.enter != 0 {
		t.Fatal("reserved driver could not finish entry")
	}
	b.Car, b.Seat = car.ID, 0
	s.now += 3000
	if id, _, _ := pedCar(s.acceptSeat(a, driving)); id != 0 {
		t.Fatal("two simultaneous drivers")
	}
	s.now += 1000
	if id, seat, _ := pedCar(s.acceptSeat(a, pedBlob(0, 0, 0, car.ID, 1, 100))); id != car.ID || seat != 1 {
		t.Fatal("old driver could not take the passenger seat")
	}
	a.Car, a.Seat = car.ID, 1
	a.AFK = true
	onBoard := s.acceptSeat(a, pedBlob(500, 500, 0, car.ID, 1, 100))
	if x, y, _, _ := blobPos(onBoard); x != 0 || y != 0 {
		t.Fatal("passenger returned to old point")
	}
	b.Car, b.Seat = 0, 255
	if id, _, _ := pedCar(s.acceptSeat(b, onBoard)); id != 0 {
		t.Fatal("two simultaneous passengers")
	}
}

func TestPauseHitSurvivesLateSnapshots(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	a.AFK = true
	state := pedBlob(1, 1, 1, 0, 255, 90)
	state[pedStateArmour] = 15
	mob, _ := s.world.register(a.ID, 7, kindPed, 40, []byte{pedZombie}, state, s.now)
	send := func(target uint32, damage uint16) {
		b.stream[target] = true
		w := wbuf{}
		w.u32(target)
		w.u32(uint32(b.ID))
		w.u8(31)
		w.u16(damage)
		w.u16(0)
		s.onHit(b, w.b)
	}
	send(uint32(a.ID), 2000)
	if h, ok := entityHealth(kindPed, s.world.ents[uint32(a.ID)].State); !ok || h.hp != 100 {
		t.Fatal("paused player took damage")
	}
	send(mob.ID, 450)
	s.world.setState(mob, state, s.now+50)
	if h, _ := entityHealth(kindPed, mob.State); h.hp != 60 || h.armour != 0 || mob.pausedHP == nil {
		t.Fatalf("damage lost after reordered sync: %+v", h)
	}
	send(mob.ID, 600)
	a.AFK = false
	s.world.register(a.ID, 7, kindPed, 40, []byte{pedZombie}, state, s.now+100)
	if mob.State[pedStateFlags]&pedFlagDead == 0 {
		t.Fatal("late NEW resurrected actor")
	}
	s.world.setState(mob, mob.State, s.now+200)
	if mob.pausedHP != nil {
		t.Fatal("health correction not acknowledged")
	}
	a.AFK = true
	carState := vehBlobWithTrailer(1, 1, 1, 0)
	binary.LittleEndian.PutUint32(carState[36:], math.Float32bits(650.5))
	car, _ := s.world.register(a.ID, 8, kindVeh, 411, nil, carState, s.now)
	send(car.ID, 5000)
	if h, _ := entityHealth(kindVeh, car.State); h.hp != 300.5 {
		t.Fatalf("car damage cap: %+v", h)
	}
	s.world.setState(car, car.State, s.now+300)
	s.world.setState(car, carState, s.now+400)
	if h, _ := entityHealth(kindVeh, car.State); h.hp != 650.5 {
		t.Fatal("subsequent repair ignored")
	}
}

func TestPersonalCrewsAndCampPlacements(t *testing.T) {
	s, a, b := syncPair(t, "survival_lcs")
	const slot = 0x5D7811
	announce := func(p *player, key, anchor uint32, role byte, x float32) {
		w := wbuf{}
		w.u32(key)
		w.u8(kindPed)
		w.u16(15762)
		w.blob([]byte{pedSquad, 0, 0, 0, 0, role, 1})
		w.blob(pedBlob(x, 0, 0, 0, 255, 973))
		w.u32(anchor)
		s.onNew(p, w.b)
	}
	announce(a, 100, slot, 1, 1)
	announce(b, 100, slot, 1, 2)
	id := s.world.byKey[ownerKey(a.ID, 100)]
	other := s.world.byKey[ownerKey(b.ID, 100)]
	if id == 0 || other == 0 || id == other || s.world.ents[id].Anchor != 0 || !s.world.ents[id].squadMember() {
		t.Fatal("merged two different players' companions")
	}
	announce(a, 200, slot, 0, 1)
	guard := s.world.ents[s.world.byKey[ownerKey(a.ID, 200)]]
	if guard == nil || guard.squadMember() {
		t.Fatal("common guard classified as personal")
	}
	announce(b, 201, slot+1, 0, 1)
	if s.world.byKey[ownerKey(b.ID, 201)] == 0 {
		t.Fatal("adjacent guard merged")
	}
	announce(b, 200, slot, 0, 123)
	if guard.Twins[b.ID] != 200 || s.world.byKey[ownerKey(b.ID, 200)] != 0 {
		t.Fatal("same guard duplicated after moving to an alarm")
	}
}

func TestPickupStaysGoneOnlyWhileOccupied(t *testing.T) {
	s, a, b := syncPair(t, "survival_vc")
	a.AFK = true
	drop := func(p *player, key uint32, x float32) uint32 {
		e, _ := s.world.register(p.ID, key, kindPickup, 1242, []byte{3}, posBlob(x, 1, 0), s.now)
		return e.ID
	}
	id, copy, next := drop(a, 1, 1), drop(b, 2, 1.005), drop(a, 3, 1.125)
	s.takePickup(b, 1242, 1, 1, 0)
	if s.world.ents[id] != nil || s.world.ents[copy] != nil || s.world.ents[next] == nil {
		t.Fatal("wrong pickup group removed")
	}
	s.now += 11000
	b.X = 800
	s.trimPickups()
	if len(s.auth.takenPickups) != 1 {
		t.Fatal("paused observer refilled the pile")
	}
	a.X = 900
	s.now += 11000
	s.trimPickups()
	if len(s.auth.takenPickups) != 0 {
		t.Fatal("placement remained blocked after everyone left")
	}
}

func TestSplitPopulationAndWaveHandoff(t *testing.T) {
	s, a, b := syncPair(t, "survival_vc")
	s.preparePopulation(b)
	if !b.zoneKnown || b.zoneFlags != stopBoth {
		t.Fatal("generator started before coordinates")
	}
	s.updatePopulation()
	if a.zoneFlags != 0 || b.zoneLeader != a.ID || b.zoneFlags != stopBoth {
		t.Fatal("duplicate nearby generators")
	}
	b.X = 117
	s.updatePopulation()
	if b.zoneLeader != a.ID {
		t.Fatal("lost hysteresis at zone edge")
	}
	b.X = 129
	s.updatePopulation()
	if b.zoneFlags != 0 || a.zoneFlags != 0 {
		t.Fatal("different streets must spawn independently")
	}
	b.X = 15
	s.evacActive, s.evacFrom = true, b.ID
	s.updatePopulation()
	if a.zoneLeader != b.ID || b.zoneFlags != 0 {
		t.Fatal("rescue caller not preferred")
	}
	b.AFK = true
	s.updatePopulation()
	if a.zoneFlags != 0 {
		t.Fatal("lost leader during pause")
	}
	s.mode = "hold_iii"
	b.AFK = false
	b.X = 500
	s.updatePopulation()
	if a.zoneFlags != 0 || b.zoneFlags != stopBoth || b.zoneLeader != s.host {
		t.Fatal("arena split")
	}
	for key := uint32(1); key <= 5; key++ {
		st := append(pedBlob(3, 3, 0, 0, 255, 90), 0)
		e, _ := s.world.register(a.ID, key, kindPed, 40, []byte{pedZombie, 0, 0, 0, 0}, st, s.now)
		e.inherited = true
	}
	s.updatePopulation()
	if a.zoneFlags != stopCommon {
		t.Fatal("second batch started during handoff")
	}
}

func TestObjectParentAndPose(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	object := make([]byte, 29)
	binary.LittleEndian.PutUint16(object[12:], 32767)
	binary.LittleEndian.PutUint16(object[20:], 32767)
	other := append([]byte(nil), object...)
	if !samePlacement(object, other) || !s.validObject(a, 1238, object) {
		t.Fatal("placement rejected")
	}
	other[28] = 2
	if samePlacement(object, other) {
		t.Fatal("merged different interiors")
	}
	other[28] = 0
	binary.LittleEndian.PutUint16(other[12:], 32769)
	if samePlacement(object, other) {
		t.Fatal("merged rotated props")
	}
	carried := append(object[:28:28], make([]byte, 25)...)
	binary.LittleEndian.PutUint32(carried[24:], uint32(a.ID))
	if samePlacement(carried, object) || !s.validObject(a, 1238, carried) || s.validObject(b, 1238, carried) {
		t.Fatal("bad attachment scope")
	}
	if s.validObject(a, 1238, carried[:45]) {
		t.Fatal("partial transform accepted")
	}
	binary.LittleEndian.PutUint32(carried[28:], math.Float32bits(float32(math.NaN())))
	if s.validObject(a, 1238, carried) {
		t.Fatal("non-finite offset")
	}
}

func TestCrazyLossAndIndependentGenerators(t *testing.T) {
	s, a, b := syncPair(t, "crazy")
	s.match = matchState{Active: true, Kind: matchCrazy, Round: 1, UpdatedAt: s.now, TimerMs: 60000}
	active := func(key uint32, typ, special, role byte) *entity {
		state := append(pedBlob(3, 3, 0, 0, 255, 90), 0)
		e, _ := s.world.register(a.ID, key, kindPed, 40, []byte{typ, 0, 0, 0, special, role, 0}, state, s.now)
		b.stream[e.ID] = true
		return e
	}
	charger := active(1, pedZombie, 3, 0)
	// The host and guest can be on a roof 70 m above street level.
	a.Z, b.Z = 80, 80
	guard := active(2, pedSquad, 0, 1)
	v := vehBlobWithTrailer(3, 3, 20, 0)
	binary.LittleEndian.PutUint32(v[36:], math.Float32bits(4995))
	aircraft, _ := s.world.register(a.ID, 3, kindVeh, 425, nil, v, s.now)
	s.onEvent(a, []byte{evDeath, 0, 0, 0, 0, 0})
	s.updatePopulation()
	if !a.Dead || s.host != a.ID || a.zoneFlags != 0 || b.zoneFlags != 15 || s.world.ents[charger.ID] != charger || s.world.ents[guard.ID] != guard || s.world.ents[aircraft.ID] != aircraft {
		t.Fatal("losing one life reset the arena")
	}
	a.Dead = false
	b.canAdopt, b.humanAI, b.LastSync = true, true, s.now
	s.setAFK(a, true)
	s.updatePopulation()
	if s.host != b.ID || guard.Owner != b.ID || charger.Owner != b.ID || b.zoneFlags != 0x40|stopAircraft|stopFighters {
		t.Fatalf("incomplete host handoff: host %d guard %d charger %d flags %x", s.host, guard.Owner, charger.Owner, b.zoneFlags)
	}
	s.setAFK(a, false)
	s.updatePopulation()
	if guard.Owner != a.ID || charger.Owner != a.ID || b.zoneFlags != 0x40|stopAircraft|stopFighters {
		t.Fatal("old actors duplicated upon unpause")
	}
	s.world.remove(charger.ID)
	s.updatePopulation()
	if b.zoneFlags != stopAircraft|stopFighters {
		t.Fatal("infected held behind a fighter or aircraft")
	}
}

func TestArenaRestartOvertakesReliableReset(t *testing.T) {
	s, a, b := syncPair(t, "crazy")
	e := s.matchEpoch
	packet := func(epoch uint32, center float32, timer uint32) []byte {
		w := wbuf{}
		w.u8(matchCrazy)
		w.u8(0)
		w.u32(1)
		w.u32(0)
		w.f32(center)
		w.f32(1000)
		w.f32(10)
		w.u32(timer)
		w.u32(0)
		w.u32(0)
		w.u32(epoch)
		return w.b
	}
	s.onMatch(a, packet(e, 250, 60000))
	reset := wbuf{}
	reset.u8(0)
	reset.u32(e)
	s.onMatch(b, reset.b)
	if !s.match.Active || s.matchEpoch != e {
		t.Fatal("guest reset the arena")
	}
	s.onMatch(a, reset.b)
	if s.match.Active || s.matchEpoch != e+1 || a.LastSync != s.now {
		t.Fatal("not a fresh game")
	}
	notice := s.matchPayload()
	s.onMatch(a, packet(e+1, 1500, 55000))
	clock := s.matchPayload()
	if len(notice) != 12 || len(clock) != 48 || binary.LittleEndian.Uint32(clock[44:]) != e+1 || binary.LittleEndian.Uint32(notice[8:]) != e+1 {
		t.Fatal("missing generation in either the reset or the next sample")
	}
	s.onMatch(a, reset.b)
	s.onMatch(a, packet(e, 250, 500))
	s.onMatch(a, packet(e+1, 250, 500))
	if !s.match.Active || s.matchEpoch != e+1 || s.match.TimerMs != 55000 || s.match.ArenaX != 1500 {
		t.Fatal("late packet restarted a game or moved the deadline")
	}
}

func TestVersusSharesFightersAndInfected(t *testing.T) {
	s, a, b := syncPair(t, "versus_vc")
	s.match = matchState{Active: true, Kind: matchVersus, Round: 2, ArenaX: 7, ArenaY: 3, ArenaZ: 5, UpdatedAt: s.now, TimerMs: 90000}
	add := func(key uint32, typ, role, special byte) *entity {
		state := append(pedBlob(3, 3, 0, 0, 255, 90), 0)
		e, _ := s.world.register(a.ID, key, kindPed, 40, []byte{typ, 0, 0, 0, special, role, 0}, state, s.now)
		b.stream[e.ID] = true
		return e
	}
	fighter := add(1, pedSquad, 1, 0)
	// The far road can be over 185 m away even when both players
	// are standing on the same bridge in the native arena.
	s.cfg.Stream = 300
	s.world.setState(fighter, append(pedBlob(204, 3, 0, 0, 255, 90), 0), s.now)
	regular := add(2, pedZombie, 0, 0)
	witch := add(3, pedZombie, 0, 4)
	s.updatePopulation()
	if b.zoneFlags != stopBoth|stopFighters || a.zoneFlags != 0 {
		t.Fatal("two native teams on one arena")
	}
	b.canAdopt, b.humanAI, b.LastSync = true, true, s.now
	s.setAFK(a, true)
	s.updatePopulation()
	if s.host != b.ID || fighter.Owner != b.ID || regular.Owner != b.ID || witch.Owner != b.ID || b.zoneFlags != stopFighters|128 {
		t.Fatalf("host %d, fighter %d, zombie %d, witch %d, flags %x", s.host, fighter.Owner, regular.Owner, witch.Owner, b.zoneFlags)
	}
	s.setAFK(a, false)
	if fighter.Owner != a.ID || witch.Owner != a.ID || regular.Owner != b.ID {
		t.Fatal("actor timeslice handed back incorrectly")
	}
	for _, e := range []*entity{fighter, witch} {
		if !e.awaitingBody {
			t.Fatal("late pre-return movement could replace the adopted pose")
		}
		w := wbuf{}
		w.u32(e.ID)
		w.u32(e.Key)
		s.onClaim(a, w.b)
	}
	// A temporary Versus death preserves the script threads and handles.
	a.Dead = true
	s.setAFK(a, true)
	if fighter.Owner != b.ID || witch.Owner != b.ID {
		t.Fatal("live arena actors stalled during a respawn")
	}
	s.setAFK(a, false)
	if fighter.Owner != a.ID || witch.Owner != a.ID || len(a.lent) != 0 {
		t.Fatal("fighters did not return to native scripts during the respawn")
	}
}

func TestVersusContactChecksTeamAndClass(t *testing.T) {
	s, a, b := syncPair(t, "versus")
	src, dst := s.world.ents[uint32(a.ID)], s.world.ents[uint32(b.ID)]
	src.State[pedStateFlags] |= versusInfected
	src.Model = 16988
	a.stream[dst.ID] = true
	dst.State = append(dst.State, 0)
	if act, dmg := s.versusImpact(a, src, dst); act != versusTank || dmg != 150 {
		t.Fatal("tank swing did not reach a survivor")
	}
	if act, _ := s.versusImpact(a, src, dst); act != 0 {
		t.Fatal("second contact on the same animation")
	}
	s.now += 500
	dst.State[pedStateFlags] |= versusInfected
	if act, _ := s.versusImpact(a, src, dst); act != 0 {
		t.Fatal("friendly contact")
	}
	dst.State[pedStateFlags] &^= versusInfected
	dst.X = 7
	if act, _ := s.versusImpact(a, src, dst); act != 0 {
		t.Fatal("out of reach")
	}
	dst.X = 0
	src.Model = 16989
	if act, _ := s.versusImpact(a, src, dst); act != 0 {
		t.Fatal("hunter NPC damage sent to a player")
	}
	npc, _ := s.world.register(b.ID, 5, kindPed, 40, []byte{26, 0, 0, 0, 0, 1, 0}, append(pedBlob(1, 0, 0, 0, 255, 300), 0), s.now)
	a.stream[npc.ID] = true
	if act, dmg := s.versusImpact(a, src, npc); act != versusHunter || dmg != 500 {
		t.Fatal("hunter landing")
	}
	s.now += 460
	if act, dmg := s.versusImpact(a, src, npc); act != versusHunter || dmg != 2800 {
		t.Fatal("hunter follow-up")
	}
	src.Model = 16990
	s.now += 500
	if act, dmg := s.versusImpact(a, src, npc); act != versusWitch || dmg != 9990 {
		t.Fatal("witch strike on fighter")
	}
	src.Model = 16991
	s.now += 500
	if act, dmg := s.versusImpact(a, src, dst); act != versusCharger || dmg != 120 {
		t.Fatal("charger strike on player")
	}
	s.now += 500
	s.auto = 5
	if act, _ := s.versusImpact(a, src, dst); act != 0 {
		t.Fatal("effect escaped Versus")
	}
}

func TestPassengerResumeUsesBoundedPath(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	v, _ := s.world.register(a.ID, 8, kindVeh, 411, nil, vehBlobWithTrailer(0, 0, 0, 0), s.now)
	a.Car, a.Seat, b.Car, b.Seat = v.ID, 0, v.ID, 1
	for i := 0; i <= 30; i++ {
		s.now += 100
		s.world.setState(v, vehBlobWithTrailer(float32(4*i), 0, 0, 0), s.now)
		s.recordRide(a)
		s.recordRide(b)
	}
	for i := 0; i < 60; i++ {
		s.recordRide(b)
	}
	normal := len(newPayload(v, s.now))
	payload := appendTrail(b, v, newPayload(v, s.now))
	if len(payload) != normal+1+24*24 || len(payload) > maxDatagram-hdrLen || payload[normal] != 24 || len(appendTrail(a, v, newPayload(v, s.now))) != normal {
		t.Fatal("incorrect size or recipient for passenger route")
	}
	for i := 0; i < 24; i++ {
		x, _, _, ok := blobPos(payload[normal+1+i*24:])
		if !ok || x != float32(4*(i+7)) {
			t.Fatal("route order after wrap", i, x)
		}
	}
	b.sharedSeats = false
	if len(appendTrail(b, v, newPayload(v, s.now))) != normal {
		t.Fatal("legacy passenger received a route")
	}
	b.sharedSeats = true
	s.world.setState(v, vehBlobWithTrailer(320, 0, 0, 0), s.now+100)
	s.recordRide(b)
	if len(appendTrail(b, v, newPayload(v, s.now))) != normal {
		t.Fatal("route crossed a teleport")
	}
	b.Car = 0
	s.recordRide(b)
	if b.seats.trail != nil {
		t.Fatal("route retained on foot")
	}
}

func TestDriverRoadRequiresGapAndBothEndpoints(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	v, _ := s.world.register(a.ID, 8, kindVeh, 411, nil, vehBlobWithTrailer(0, 0, 0, 0), s.now)
	a.Car, a.Seat, b.Car, b.Seat = v.ID, 0, v.ID, 1
	end := vehBlobWithTrailer(48, 0, 0, 0)
	path := []byte{13}
	for i := 0; i <= 12; i++ {
		path = append(path, vehBlobWithTrailer(float32(4*i), 0, 0, 0)[:24]...)
	}
	if r := driverRoad(a, v, s.now+8100, end, path); len(r) != len(path) {
		t.Fatal("continuous road lost")
	}
	if driverRoad(a, v, s.now+100, end, path) != nil || driverRoad(b, v, s.now+8100, end, path) != nil ||
		driverRoad(a, v, s.now+8100, end, path[:len(path)-1]) != nil ||
		driverRoad(a, v, s.now+8100, vehBlobWithTrailer(70, 0, 0, 0), path) != nil {
		t.Fatal("invalid route accepted")
	}
	binary.LittleEndian.PutUint32(path[1+24*5:], math.Float32bits(70))
	if driverRoad(a, v, s.now+8100, end, path) != nil {
		t.Fatal("implausible detour accepted")
	}
	binary.LittleEndian.PutUint32(path[1+24*5:], math.Float32bits(float32(math.NaN())))
	if driverRoad(a, v, s.now+8100, end, path) != nil {
		t.Fatal("unusable point accepted")
	}
}

func TestCrazyFlightTransfersRealPilotAndVehicleTogether(t *testing.T) {
	s, a, b := syncPair(t, "crazy")
	v := vehBlobWithTrailer(30, 0, 40, 0)
	binary.LittleEndian.PutUint32(v[36:], math.Float32bits(4360))
	car, _ := s.world.register(a.ID, 8, kindVeh, 425, nil, v, s.now)
	state := append(pedBlob(30, 0, 40, car.ID, 0, 7000), 0)
	d, _ := s.world.register(a.ID, 9, kindPed, 287, []byte{27, 0, 0, 0, 0}, state, s.now)
	car.Anchor, d.Anchor = 1, 1
	b.stream[car.ID], b.stream[d.ID] = true, true
	s.host = b.ID
	req := wbuf{}
	req.u32(car.ID)
	req.u32(d.ID)
	carKey, pilotKey := uint32(kindVeh)<<24|331, uint32(kindPed)<<24|321
	req.u32(carKey)
	req.u32(pilotKey)
	reject := func(why string) {
		t.Helper()
		s.onAir(b, req.b)
		if car.Owner != a.ID || d.Owner != a.ID || !b.stream[car.ID] || !b.stream[d.ID] {
			t.Fatalf("partial transfer with %s", why)
		}
	}
	reject("old host active")
	a.AFK = true
	b.Dead = true
	reject("new host dead")
	b.Dead = false
	d.State[pedStateSeat] = 1
	reject("passenger")
	d.State[pedStateSeat] = 0
	a.Car = car.ID
	reject("a player aboard")
	a.Car = 0
	s.world.byKey[ownerKey(b.ID, pilotKey)] = 2345
	reject("occupied pilot slot")
	delete(s.world.byKey, ownerKey(b.ID, pilotKey))
	binary.LittleEndian.PutUint32(car.State[36:], math.Float32bits(240))
	reject("helicopter on fire")
	binary.LittleEndian.PutUint32(car.State[36:], math.Float32bits(3910))
	s.onAir(b, req.b)
	s.onAir(b, req.b)
	for e, key := range map[*entity]uint32{car: carKey, d: pilotKey} {
		if e.Owner != b.ID || e.Key != key || s.world.byKey[ownerKey(b.ID, key)] != e.ID ||
			e.Anchor != 0 || len(e.Twins) != 0 || b.stream[e.ID] || !a.stream[e.ID] {
			t.Fatalf("invalid ownership after transfer %+v", e)
		}
	}
	if hp, _ := entityHealth(car.Kind, car.State); hp.hp != 3910 || d.Car != car.ID {
		t.Fatal("transfer lost pilot or healed damage")
	}
}

package main

import (
	"fmt"
	"testing"
	"time"
)

func TestServerAuthoritySubsystems(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.now = 10000
	s.applyMode("crazy", false)

	// 1. Sky arena coordinates (28, 28, 2801) rejected by match controller.
	a := &player{ID: 1, Key: "A", Nick: "Player1", S: newSession(), Ready: true, HP: 100, stream: map[uint32]bool{}, dirty: map[uint32]bool{}, lastSent: map[uint32]int64{}}
	b := &player{ID: 2, Key: "B", Nick: "Guest", S: newSession(), Ready: true, HP: 100, Ping: 20, stream: map[uint32]bool{}, dirty: map[uint32]bool{}, lastSent: map[uint32]int64{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[b.Key], s.byID[b.ID] = b, b
	s.host = a.ID

	sendMatch := func(x, y, z float32, round uint32) {
		mw := wbuf{}
		mw.u8(matchCrazy)
		mw.u8(0)
		mw.u32(round)
		mw.u32(0)
		mw.f32(x)
		mw.f32(y)
		mw.f32(z)
		mw.u32(60000)
		mw.u32(0)
		mw.u32(0)
		s.onMatch(a, mw.b)
	}
	sendMatch(28, 28, 2801, 1)
	if s.match.Active {
		t.Fatalf("expected sky arena (z=2801) to be rejected")
	}
	sendMatch(250, 2331, 19, 1)
	if !s.match.Active || s.match.ArenaZ != 19 {
		t.Fatalf("expected valid arena to activate, got %+v", s.match)
	}

	// 2. Wave spawn quota never throttles host, but caps excess non-host special infected in hold.
	s.applyMode("hold", false)
	tankSpawn := []byte{pedZombie, 0, 0, 0, 1}
	for i := 0; i < 10; i++ {
		if s.allowWaveSpawn(b, kindPed, tankSpawn) {
			s.world.register(b.ID, uint32(100+i), kindPed, 100, tankSpawn, pedBlob(10, 10, 5, 0, 0, 100), s.now)
		}
	}
	tanks := 0
	for _, e := range s.world.ents {
		if !e.isPlayer() && len(e.Spawn) >= 5 && e.Spawn[4] == 1 {
			tanks++
		}
	}
	if tanks != 8 {
		t.Fatalf("expected non-host hold tanks capped at 8, got %d", tanks)
	}
	if !s.allowWaveSpawn(a, kindPed, tankSpawn) {
		t.Fatalf("expected host spawns never to be throttled")
	}

	// 3. Wave-mode handOff drops transient unanchored wave peds AND AI helicopters instead of transferring.
	eMob, _ := s.world.register(a.ID, 500, kindPed, 100, []byte{pedZombie}, pedBlob(10, 10, 5, 0, 0, 100), s.now)
	b.stream[eMob.ID] = true
	if s.handOff(eMob) {
		t.Fatalf("expected transient wave ped NOT to be handed off in hold mode")
	}
	eHeli, _ := s.world.register(a.ID, 501, kindVeh, 425, nil, pedBlob(10, 10, 50, 0, 0, 100), s.now)
	b.stream[eHeli.ID] = true
	if s.handOff(eHeli) {
		t.Fatalf("expected AI Hunter helicopter NOT to be handed off in wave mode")
	}

	// 4. A pickup can be announced by both games. Consume both
	// registrations, tell the paused game, and keep the adjacent piles.
	left, _ := s.world.register(a.ID, 502, kindPickup, 355, nil, posBlob(1, 2, 3), s.now)
	right, _ := s.world.register(b.ID, 503, kindPickup, 355, nil, posBlob(1, 2, 3), s.now)
	near, _ := s.world.register(b.ID, 504, kindPickup, 355, nil, posBlob(1.5, 2, 3), s.now)
	up, _ := s.world.register(b.ID, 505, kindPickup, 355, nil, posBlob(1, 2, 4), s.now)
	b.AFK = true
	s.takePickup(a, 355, 1, 2, 3)
	pending := len(b.S.pending)
	if pending == 0 || s.world.ents[left.ID] != nil || s.world.ents[right.ID] != nil ||
		s.world.ents[near.ID] == nil || s.world.ents[up.ID] == nil {
		t.Fatal("pickup did not remove exactly the matching placements")
	}
	s.takePickup(a, 355, 1, 2, 3)
	s.takePickup(a, 355, 80, 2, 3)
	if len(b.S.pending) != pending {
		t.Fatal("duplicate or distant pickup was forwarded")
	}
	b.AFK = false

	// 5. Explosion & 3D sound deduplication + boss priority.
	if !s.auth.allowExplosion(50, 50, s.now) {
		t.Fatalf("first explosion should be allowed")
	}
	if s.auth.allowExplosion(51, 51, s.now+100) {
		t.Fatalf("duplicate explosion within 4m/250ms should be deduped")
	}
	ok1, prio1 := s.auth.allowSound3D("AUDIO\\SOUNDS\\infected_sounds\\TANK_sounds\\TANK_YELL1.wav", 10, 10, s.now, 0)
	if !ok1 || !prio1 {
		t.Fatalf("expected tank sound to be allowed and high priority: ok=%v prio=%v", ok1, prio1)
	}
	ok2, _ := s.auth.allowSound3D("AUDIO\\SOUNDS\\infected_sounds\\TANK_sounds\\TANK_YELL1.wav", 11, 11, s.now+100, 0)
	if ok, _ := s.auth.allowSound3D("AUDIO\\SOUNDS\\infected_sounds\\TANK_sounds\\TANK_YELL1.wav", 11, 11, s.now+100, 1); !ok {
		t.Fatal("audio in another interior suppressed")
	}
	if ok2 {
		t.Fatalf("expected duplicate 3D sound within 6m/400ms to be deduped")
	}

	// 6. Map-safe weather clamping on Vice City.
	wVC := clampWeatherForMap("vc", 20)
	if wVC > 6 {
		t.Fatalf("expected VC weather clamped <= 6, got %d", wVC)
	}

	// 7. Server-side HIT validation blocks hits while target has active spawn shield.
	s.world.register(a.ID, 0, kindPed, 0, nil, pedBlob(10, 10, 5, 0, 0, 100), s.now)
	s.world.register(b.ID, 0, kindPed, 0, nil, pedBlob(12, 10, 5, 0, 0, 100), s.now)
	b.SpawnShieldUntil = s.now + 3000
	hw := wbuf{}
	hw.u32(uint32(b.ID))
	hw.u32(uint32(a.ID))
	hw.u8(31)
	hw.u16(250) // 25.0 HP
	hw.u8(3)
	hw.u8(0)
	beforeOut := len(b.S.pending)
	s.onHit(a, hw.b)
	if len(b.S.pending) != beforeOut {
		t.Fatalf("expected HIT to be blocked while target has active SpawnShieldUntil")
	}

	// 8. Inventory wipe protection on fresh join/death.
	saved := inventory{5, 3, 2, 1, 1, 1}
	s.inv.put(b.Nick, saved)
	b.InvKnown = true
	b.JoinedAt = s.now
	s.onInv(b, invPayload(inventory{}))
	if b.Inv != saved {
		t.Fatalf("expected zeroed inventory within 5s of join to be rejected, got %+v", b.Inv)
	}

	// 9. Hold mode rotates holdLoc to a strictly different location on resetMatch().
	s.applyMode("hold", false)
	prevLoc := s.holdLoc
	s.resetMatch()
	if s.holdLoc == prevLoc {
		t.Fatalf("expected holdLoc to change after resetMatch, stayed %d", prevLoc)
	}

	// 10. A paused host must hand the live wave to its nearby peer.
	s.host = a.ID
	a.AFK = true
	a.Heard = s.now - 6000
	b.AFK, b.Dead, b.Ready, b.X, b.Y = false, false, true, 100, 200
	b.canAdopt, b.LastSync = true, s.now
	frozenZ, _ := s.world.register(a.ID, 777, kindPed, 100, []byte{pedZombie, 0, 0, 0, 0}, append(pedBlob(102, 202, 5, 0, 255, 100), 0), s.now)
	b.stream[frozenZ.ID] = true
	s.auth.lastOwnerAt = s.now - 3000
	s.authTick()
	if s.host != b.ID {
		t.Fatalf("expected AFK host %d to migrate to active %d, got %d", a.ID, b.ID, s.host)
	}
	if s.world.ents[frozenZ.ID] != frozenZ || frozenZ.Owner != b.ID || !frozenZ.inherited {
		t.Fatal("paused host lost a live wave zombie")
	}
}

func Test32PlayerScalability(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.now = 10000
	s.applyMode("crazy", false)

	// Connect 32 concurrent players on the exact same arena, each owning
	// 12 peds (including 1 special infected), 4 vehicles, and 4 objects (672 total entities).
	ps := make([]*player, 32)
	for i := 0; i < 32; i++ {
		id := uint16(i + 1)
		nick := fmt.Sprintf("P%02d", id)
		p := &player{
			ID: id, Key: nick, Nick: nick, S: newSession(), Ready: true, HP: 100,
			X: float32(i * 3), Y: float32((i % 8) * 3), Z: 12,
			stream: map[uint32]bool{}, dirty: map[uint32]bool{}, lastSent: map[uint32]int64{},
		}
		s.players[p.Key], s.byID[p.ID] = p, p
		if s.host == 0 {
			s.host = p.ID
		}
		s.world.register(p.ID, 0, kindPed, 0, []byte{0, 1, 0, 0, 0}, pedBlob(p.X, p.Y, p.Z, 0, 0, 100), s.now)
		for k := 1; k <= 12; k++ {
			sp := byte(0)
			if k == 1 {
				sp = 1 // Tank
			}
			s.world.register(p.ID, uint32(100+k), kindPed, 100, []byte{pedZombie, 0, 0, 0, sp}, pedBlob(p.X+float32(k), p.Y, 12, 0, 0, 100), s.now)
		}
		for k := 1; k <= 4; k++ {
			s.world.register(p.ID, uint32(200+k), kindVeh, 425, []byte{0, 0, 0}, pedBlob(p.X, p.Y+float32(k*4), 12, 0, 0, 100), s.now)
		}
		for k := 1; k <= 4; k++ {
			s.world.register(p.ID, uint32(300+k), kindObject, 1210, nil, pedBlob(p.X, p.Y, 12, 0, 0, 100), s.now)
		}
		ps[i] = p
	}

	// Refresh streams & run a full 32-player dirty flushSync tick, measuring CPU time.
	t0 := time.Now()
	for _, p := range ps {
		s.refreshStreams(p)
		playersSeen, npcPeds, vehs, objs := 0, 0, 0, 0
		for id := range p.stream {
			e := s.world.ents[id]
			if e.isPlayer() {
				playersSeen++
			} else if e.Kind == kindPed {
				npcPeds++
			} else if e.Kind == kindVeh {
				vehs++
			} else {
				objs++
			}
			p.dirty[id] = true
		}
		if playersSeen != 31 {
			t.Fatalf("%s expected all 31 remote players streamed, got %d", p.Nick, playersSeen)
		}
		if npcPeds > maxStreamPeds {
			t.Fatalf("%s streamed %d NPC peds > GTA-safe cap %d", p.Nick, npcPeds, maxStreamPeds)
		}
		if vehs > maxStreamVehs {
			t.Fatalf("%s streamed %d vehicles > GTA-safe cap %d", p.Nick, vehs, maxStreamVehs)
		}
		if objs > maxStreamObj {
			t.Fatalf("%s streamed %d objects > cap %d", p.Nick, objs, maxStreamObj)
		}
		s.flushSync(p)
	}
	elapsed := time.Since(t0)
	t.Logf("32 players / %d world ents full refreshStreams + flushSync took %v", len(s.world.ents), elapsed)

	// Verify 32-player minigun storm is capped per receiver (rxPlayerShot <= 36/s).
	shotEv := wbuf{}
	shotEv.u8(evShot)
	shotEv.f32(10)
	shotEv.f32(10)
	shotEv.f32(12)
	shotEv.u32(uint32(ps[0].ID))
	shotEv.u8(38)
	for i := 0; i < 60; i++ {
		s.onEvent(ps[i%31], shotEv.b)
	}
	if ps[31].rxPlayerShot.count > 36 {
		t.Fatalf("expected rxPlayerShot capped at 36/s, got %d", ps[31].rxPlayerShot.count)
	}
}

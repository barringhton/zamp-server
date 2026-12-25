package main

import (
	"fmt"
	"net"
	"testing"
)

func TestDeathHandoff16(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.now = 10000
	s.applyMode("hold_iii", false)
	for i := uint16(1); i <= 16; i++ {
		key := fmt.Sprintf("p%d", i)
		p := &player{ID: i, Key: key, Nick: key, S: newSession(), Ready: true, HP: 100, X: float32(i), canAdopt: true,
			LastSync: s.now, stream: map[uint32]bool{}, dirty: map[uint32]bool{}, lastSent: map[uint32]int64{}}
		s.players[key], s.byID[i] = p, p
		s.world.register(i, 0, kindPed, 0, nil, pedBlob(p.X, 0, 0, 0, 255, 100), s.now)
	}
	s.host = 1
	s.byID[2].canAdopt = false
	s.byID[3].AFK = true
	s.byID[4].Area = 3
	s.byID[5].SpecTarget = 2
	s.byID[6].Dead = true
	var mobs []*entity
	del := wbuf{}
	del.u8(48)
	for i := 0; i < 48; i++ {
		e, _ := s.world.register(1, uint32(i+100), kindPed, 7, []byte{23, 0, 0, 0, 0}, append(pedBlob(1, 0, 0, 0, 255, 91), 0), s.now)
		e.Anchor = 1
		mobs = append(mobs, e)
		del.u32(e.ID)
	}
	for _, p := range s.players {
		s.refreshStreams(p)
	}
	s.onEvent(s.byID[1], []byte{evDeath, 0, 0, 0, 0, 0})
	s.onDel(s.byID[1], del.b)
	owners := map[uint16]int{}
	for _, e := range mobs {
		hp, _, _ := pedHealth(e.State)
		if s.world.ents[e.ID] != e || e.Owner < 7 || hp != 91 || s.byID[e.Owner].stream[e.ID] {
			t.Fatalf("bad transfer %d -> %d", e.ID, e.Owner)
		}
		owners[e.Owner]++
	}
	if len(owners) < 4 {
		t.Fatal("handoffs concentrated on too few peers", owners)
	}
	t.Log("48 zombies distributed:", owners)

	// The selected peer lost its local copy before OWNER arrived. A second
	// eligible peer must accept the same ID, not a newly spawned zombie.
	e := mobs[0]
	first := s.byID[e.Owner]
	reject := wbuf{}
	reject.u8(1)
	reject.u32(e.ID)
	s.onDel(first, reject.b)
	if s.world.ents[e.ID] != e || e.Owner == first.ID || e.Owner < 7 {
		t.Fatal("rejected handoff was not retried")
	}
	ack := wbuf{}
	ack.u32(e.ID)
	ack.u32(0x1000020)
	second := s.byID[e.Owner]
	s.onClaim(second, ack.b)
	if e.adoptionTried != nil || e.Key != 0x1000020 {
		t.Fatal("local handle was not bound")
	}
	s.onEvent(second, []byte{evDeath, 0, 0, 0, 0, 0})
	s.onDel(second, reject.b)
	if s.world.ents[e.ID] != e || e.Owner == second.ID || e.Owner < 7 {
		t.Fatal("stale deletion after second death")
	}
	final := s.byID[e.Owner]
	s.onClaim(final, ack.b)
	s.onDel(final, reject.b)
	if s.world.ents[e.ID] != nil {
		t.Fatal("confirmed despawn resurrected an NPC")
	}
}

func TestAudioReserve(t *testing.T) {
	var p player
	for i := 0; i < 100; i++ {
		p.allowAudio(1000, 60*60, false)
	}
	if p.allowAudio(1000, 60*60, false) || !p.allowAudio(1000, 4, false) {
		t.Fatal("distant noise drowned nearby effects")
	}
	for i := 0; i < 100; i++ {
		p.allowAudio(1000, 4, false)
	}
	if !p.allowAudio(1000, 4, true) || !p.allowAudio(2000, 60*60, false) {
		t.Fatal("boss reserve or refill failed")
	}
}

func TestHumanHandoffWithoutRecruitment(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.applyMode("survival", false)
	s.now = 1000
	p := &player{ID: 2, Ready: true, canAdopt: true, humanAI: true, S: newSession(), LastSync: s.now, stream: map[uint32]bool{}}
	s.players["peer"], s.byID[2] = p, p
	for i, c := range []struct {
		pt, role byte
		want     bool
	}{
		{26, 0, false}, {26, 1, true}, {26, 1, true}, {26, 2, true}, {25, 2, false}, {25, 0, false}, {25, 1, true}, {27, 1, true}, {28, 1, true}, {29, 1, true}, {4, 1, false},
	} {
		e, _ := s.world.register(1, uint32(i+1), kindPed, 7, []byte{c.pt, 0, 0, 0, 0, c.role}, append(pedBlob(1, 0, 0, 0, 255, 91), 0), s.now)
		p.stream[e.ID] = true
		if s.adoptZombie(e, s.pedLoad()) != c.want {
			t.Fatalf("case %d type %d", i, c.pt)
		}
		if c.want && c.pt == 26 && (e.Owner != p.ID || e.squadMember() || e.Spawn[5] != independentSurvivor) {
			t.Fatal("simulation owner became squad leader")
		}
	}
}

func TestSquadThreatLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		drop, ally bool
		gap        int64
		want       uint16
	}{
		{"death", "survival", false, false, 4999, 2},
		{"disconnect", "survival_vc", true, false, 5000, 2},
		{"expired", "survival", false, false, 5001, 0},
		{"ally", "survival", false, true, 10, 0},
		{"coop", "crazy", false, false, 10, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(loadConfig("server.json"), t.TempDir())
			s.applyMode(tc.mode, false)
			s.now = 10000
			for i := uint16(1); i <= 3; i++ {
				key := fmt.Sprintf("p%d", i)
				p := &player{ID: i, Key: key, Nick: key, S: newSession(), Ready: true, HP: 100, X: float32(i), canAdopt: true, humanAI: true, stream: map[uint32]bool{}, dirty: map[uint32]bool{}, lastSent: map[uint32]int64{}}
				s.players[key], s.byID[i] = p, p
				s.world.register(i, 0, kindPed, 0, nil, pedBlob(p.X, 0, 0, 0, 255, 100), s.now)
			}
			a, b, c := s.byID[1], s.byID[2], s.byID[3]
			if tc.ally {
				a.Group, b.Group = 8, 8
			}
			e, _ := s.world.register(1, 44, kindPed, 7, []byte{26, 0, 0, 0, 0, 1}, append(pedBlob(3, 0, 0, 0, 255, 91), 0), s.now)
			for _, p := range s.players {
				s.refreshStreams(p)
			}
			h := wbuf{}
			h.u32(1)
			h.u32(2)
			h.u8(0)
			h.u16(225)
			h.u8(3)
			h.u8(0)
			s.onHit(b, h.b)
			s.now += tc.gap
			s.onHit(b, h.b)
			b.LastSync, c.LastSync = s.now, s.now
			if tc.drop {
				s.drop(a, "test")
			} else {
				s.onEvent(a, []byte{evDeath, 0, 0, 0, 0, 0})
			}
			if isWaveMode(tc.mode) {
				if s.world.ents[e.ID] != nil || e.threat.id != 0 {
					t.Fatal("native respawn kept the old squad or its target")
				}
				return
			}
			if e.Owner != 3 || e.threat.id != tc.want || e.squadMember() {
				t.Fatalf("owner=%d target=%d", e.Owner, e.threat.id)
			}
			s.drop(b, "test")
			if e.threat.id != 0 || s.world.ents[e.ID] != e {
				t.Fatal("stale target or lost actor after disconnect")
			}
		})
	}
}

func TestSpecialSlotReservation(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.applyMode("survival", false)
	s.now = 1000
	for i := uint16(1); i <= 4; i++ {
		name := fmt.Sprint(i)
		p := &player{ID: i, Key: name, Ready: true, S: newSession(), canAdopt: true, LastSync: s.now,
			X: float32(i), stream: map[uint32]bool{}, dirty: map[uint32]bool{}, lastSent: map[uint32]int64{}}
		s.players[name], s.byID[i] = p, p
	}
	a := s.byID[1]
	s.byID[2].specialSlots = 1 // free Tank thread, not a Hunter
	s.byID[3].specialSlots = 2
	s.byID[4].specialSlots = 2
	spawn := []byte{23, 0, 0, 0, 2}
	e, _ := s.world.register(1, 123, kindPed, 16989, spawn, append(pedBlob(1, 0, 0, 0, 255, 275), 0), s.now)
	for _, p := range s.players {
		if p != a {
			p.stream[e.ID] = true
		}
	}
	if s.adoptZombie(e, s.pedLoad()) {
		t.Fatal("stole active script")
	}
	a.Dead = true
	if !s.adoptZombie(e, s.pedLoad()) || e.Owner != 3 || s.byID[3].specialSlots != 0 {
		t.Fatal("wrong slot or double reservation")
	}
	del := wbuf{}
	del.u8(1)
	del.u32(e.ID)
	s.onDel(s.byID[3], del.b)
	if e.Owner != 4 || s.world.ents[e.ID] != e {
		t.Fatal("no retry after unavailable script")
	}
	s.onDel(s.byID[4], del.b)
	if s.world.ents[e.ID] != nil {
		t.Fatal("assigned to incompatible peer")
	}
}

func TestBusySpecialDisconnect(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.applyMode("survival", false)
	s.now = 10000
	for i := uint16(1); i <= 2; i++ {
		k := fmt.Sprint(i)
		p := &player{ID: i, Key: k, Nick: k, Ready: true, canAdopt: true, LastSync: s.now, S: newSession(), stream: map[uint32]bool{}}
		s.players[k], s.byID[i] = p, p
	}
	for sp := byte(1); sp <= 4; sp++ {
		e, _ := s.world.register(1, uint32(sp), kindPed, 7, []byte{23, 0, 0, 0, sp}, append(pedBlob(0, 0, 0, 0, 255, 99), 0), s.now)
		s.byID[2].stream[e.ID] = true
	}
	s.drop(s.byID[1], "test")
	if len(s.world.ents) != 0 || len(s.byID[2].stream) != 0 {
		t.Fatal("busy slots received orphaned special")
	}
}

func TestArenaUDP16(t *testing.T) {
	s := startTestServer(t)
	var bots []*bot
	for i := 0; i < 16; i++ {
		// Exercise two loopback hosts with the production per-IP cap intact.
		local := &net.UDPAddr{IP: net.IPv4(127, 0, 0, byte(1+i/8))}
		b := dialBotFrom(t, s, fmt.Sprintf("Arena%02d", i), local)
		b.announce(0, kindPed, 7, pedBlob(100+float32(i), 100, 10, 0, 255, 100))
		bots = append(bots, b)
	}
	for _, b := range bots {
		seen := map[uint32]bool{}
		for len(seen) < 15 {
			id, owner, kind, _ := readNew(b.wait(msgNew))
			if kind == kindPed && id == uint32(owner) && owner != b.id {
				seen[id] = true
			}
		}
	}
	// Check delivery at the receiver, not just a successful server send.
	for i, b := range bots {
		w := wbuf{}
		w.u8(evSound3D)
		w.f32(100 + float32(i))
		w.f32(100)
		w.f32(10)
		w.u8(220)
		w.str(fmt.Sprintf("audio\\sounds\\test%d.wav", i), 150)
		b.unrel(msgEvent, w.b)
	}
	for _, b := range bots {
		seen := map[uint16]bool{}
		for len(seen) < 15 {
			r := rbuf{b: b.wait(msgEvent)}
			from, _ := r.u16()
			kind, _ := r.u8()
			if kind == evSound3D && from != b.id {
				seen[from] = true
			}
		}
	}
}

package main

import (
	"strings"
	"testing"
	"time"
)

func statePayload(flags byte, es ...stateEntry) []byte {
	w := wbuf{}
	w.u8(flags)
	w.u16(uint16(len(es)))
	for _, e := range es {
		w.u32(e.Off)
		w.u32(uint32(e.Val))
	}
	return w.b
}

func readState(p []byte) (byte, map[uint32]int32) {
	r := rbuf{b: p}
	flags, _ := r.u8()
	n, _ := r.u16()
	out := map[uint32]int32{}
	for i := 0; i < int(n); i++ {
		off, _ := r.u32()
		v, _ := r.u32()
		out[off] = int32(v)
	}
	return flags, out
}

func TestWorldSeedChangeRespawn(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")
	a.wait(msgStateDef)
	b.wait(msgStateDef)
	a.wait(msgState)
	b.wait(msgState)

	model := stateEntry{0x11E4, 11692}
	dead := stateEntry{0x1484, 1}
	a.rel(msgState, statePayload(stateSeed, model, stateEntry{0x0004, 5}))
	_, got := readState(b.wait(msgState))
	if got[model.Off] != model.Val || len(got) != 1 {
		t.Fatalf("seed reached Guest as %v", got)
	}

	// Guest generated another skin for the same trader: the world keeps the first
	// and sends the authoritative value back to Guest to avoid split-brain.
	b.rel(msgState, statePayload(stateSeed, stateEntry{0x11E4, 261}))
	_, got = readState(b.wait(msgState))
	if len(got) != 1 || got[model.Off] != model.Val {
		t.Fatalf("Guest reconcile got %v, want %d=%d", got, model.Off, model.Val)
	}
	b.rel(msgState, statePayload(0, dead))
	_, got = readState(a.wait(msgState))
	if len(got) != 1 || got[dead.Off] != 1 {
		t.Fatalf("Player1 got %v, want only the death", got)
	}
	s.mu.Lock()
	if s.state.vals[model.Off] != model.Val {
		t.Fatalf("model %d, want %d", s.state.vals[model.Off], model.Val)
	}
	s.state.since[dead.Off] -= (31 * time.Minute).Milliseconds()
	s.mu.Unlock()

	_, got = readState(a.wait(msgState))
	if v, ok := got[dead.Off]; !ok || v != 0 {
		t.Fatalf("trader not back for Player1: %v", got)
	}
	_, got = readState(b.wait(msgState))
	if v, ok := got[dead.Off]; !ok || v != 0 {
		t.Fatalf("trader not back for Guest: %v", got)
	}
}

func TestWorldSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	cfg := loadConfig("server.json")
	s := newServer(cfg, dir)
	s.state.set(0x698C, 599, wallMs())
	s.state.save()
	s2 := newServer(cfg, dir)
	if s2.state.vals[0x698C] != 599 {
		t.Fatalf("parking slot after restart: %v", s2.state.vals)
	}
}

func boardingEvent(kind byte, id uint32, model uint16, x, y, z float32) []byte {
	w := wbuf{}
	w.u8(kind)
	w.u32(id)
	w.u16(model)
	w.f32(x)
	w.f32(y)
	w.f32(z)
	return w.b
}

func TestEscapeAnnounced(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")
	pt := mainland[0]
	a.announce(0, kindPed, 7, pedBlob(pt.x, pt.y, pt.z, 0, 255, 100))
	call := wbuf{}
	call.u8(evEvac)
	call.f32(pt.x)
	call.f32(pt.y)
	call.f32(pt.z)
	call.u32(1)
	a.rel(msgEvent, call.b)
	a.wait(msgEvent)
	s.mu.Lock()
	id := s.evacCall
	s.mu.Unlock()
	report := boardingEvent(evBoarding, id, 511, pt.x, pt.y, pt.z)
	a.rel(msgEvent, report)
	report[0] = evEscaped
	a.rel(msgEvent, report)
	for {
		r := rbuf{b: b.wait(msgChat)}
		r.u16()
		r.u8()
		if text, _ := r.str16(); strings.Contains(text, "Player1 спасся") {
			return
		}
	}
}

func (b *bot) announceAt(key uint32, kind byte, model uint16, state []byte, anchor uint32) {
	w := wbuf{}
	w.u32(key)
	w.u8(kind)
	w.u16(model)
	w.blob([]byte{26, 0, 0, 0})
	w.blob(state)
	w.u32(anchor)
	b.rel(msgNew, w.b)
}

func TestTwinTakesOver(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")
	a.announce(0, kindPed, 7, pedBlob(100, 100, 10, 0, 0, 100))
	b.announce(0, kindPed, 7, pedBlob(110, 100, 10, 0, 0, 100))

	const anchor = 1
	a.announceAt(5, kindPed, 11692, pedBlob(105, 100, 10, 0, 0, 100), anchor)
	r := rbuf{b: a.wait(msgBind)}
	r.u32()
	trader, _ := r.u32()

	// Guest's camp script made the same trader: it becomes a twin, no second entity.
	b.announceAt(9, kindPed, 11692, pedBlob(105.8, 100.6, 10, 0, 0, 100), anchor)
	r = rbuf{b: b.wait(msgTwin)}
	key, _ := r.u32()
	id, _ := r.u32()
	if key != 9 || id != trader {
		t.Fatalf("twin %d of %d, want 9 of %d", key, id, trader)
	}
	s.mu.Lock()
	n := 0
	for _, e := range s.world.ents {
		if e.Anchor == anchor {
			n++
		}
	}
	s.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d entities at the anchor", n)
	}

	// Player1 walks away and his script deletes the trader: Guest's twin takes over.
	w := wbuf{}
	w.u8(1)
	w.u32(trader)
	a.rel(msgDel, w.b)
	r = rbuf{b: b.wait(msgOwner)}
	id, _ = r.u32()
	owner, _ := r.u16()
	if id != trader || owner != b.id {
		t.Fatalf("owner of %d is %d, want %d of Guest", id, owner, b.id)
	}
	s.mu.Lock()
	e := s.world.ents[trader]
	s.mu.Unlock()
	if e == nil || e.Owner != b.id || e.Key != 9 {
		t.Fatalf("trader after hand-off: %+v", e)
	}
}

// The cells after the world arrays are the game's own variables. Found by
// direct uses in main.scm: camp audio streams, flags, a screen timer.
func TestWorldGroupsStopAtTheirSlots(t *testing.T) {
	ws := newWorldState(worldGroups(loadConfig("server.json")), "")
	for _, off := range []uint32{4740, 5076, 4812, 4156, 5164, 27904, 0x0F98 + traders*4, 0x57F8 + camps*4} {
		if g, ok := ws.shared(off); ok {
			t.Errorf("$%d is shared as %s", off, g.Name)
		}
	}
	for _, off := range []uint32{0x0F98 + (traders-1)*4, 0x1484 + (traders-1)*4, 0x698C + (parks-1)*4, 0x57F8 + (camps-1)*4} {
		if _, ok := ws.shared(off); !ok {
			t.Errorf("$%d is not shared", off)
		}
	}
}

func TestCarWheelsEventDeliveredToOwner(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")
	a.announce(0, kindPed, 7, pedBlob(100, 100, 10, 0, 0, 100))
	b.announce(0, kindPed, 7, pedBlob(110, 100, 10, 0, 0, 100))

	// Player1 announces a vehicle; Guest shoots out tire bit 2 and sends evCarWheels.
	carID := a.announce(20, kindVeh, 411, pedBlob(105, 100, 10, 0, 0, 100))

	w := wbuf{}
	w.u8(evCarWheels)
	w.f32(105)
	w.f32(100)
	w.f32(10)
	w.u32(carID)
	w.u8(0x04)
	b.rel(msgEvent, w.b)

	ev := rbuf{b: a.wait(msgEvent)}
	from, _ := ev.u16()
	typ, _ := ev.u8()
	ev.f32()
	ev.f32()
	ev.f32()
	gotCar, _ := ev.u32()
	gotMask, _ := ev.u8()
	if from != b.id || typ != evCarWheels || gotCar != carID || gotMask != 0x04 {
		t.Fatalf("got from=%d typ=%d car=%d mask=%d", from, typ, gotCar, gotMask)
	}
}

func TestTeleportPropagatesTargetInterior(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")
	// Full ped blob with trailing interior byte = 1 for Player1, 0 for Guest.
	blobA := append(pedBlob(286.0, -40.0, 1001.5, 0, 0, 100), 1)
	blobB := append(pedBlob(100.0, 100.0, 10.0, 0, 0, 100), 0)
	a.announce(0, kindPed, 7, blobA)
	b.announce(0, kindPed, 7, blobB)

	s.mu.Lock()
	s.cfg.Rcon = "testpass"
	s.mu.Unlock()
	wLogin := wbuf{}
	wLogin.str16("/rcon login testpass")
	b.rel(msgChat, wLogin.b)
	_ = b.wait(msgSpawn) // flags=25 RCON login notification

	w := wbuf{}
	w.str16("/tp Player1")
	b.rel(msgChat, w.b)

	sp := rbuf{b: b.wait(msgSpawn)}
	x, _ := sp.f32()
	y, _ := sp.f32()
	z, _ := sp.f32()
	_, _ = sp.f32()
	_, _ = sp.u8()
	area, ok := sp.u8()
	if !ok || area != 1 || x < 287 || y != -40 || z != 1001.5 {
		t.Fatalf("spawn got pos=(%.1f,%.1f,%.1f) area=%d ok=%v", x, y, z, area, ok)
	}
}

func TestBaseDestructionGlobalsSharedAndSafe(t *testing.T) {
	ws := newWorldState(worldGroups(loadConfig("server.json")), "")
	for _, off := range []uint32{
		0xD4DC, 0xD4E8, 0xD4F0, 0xD50C, 0xD51C, 0x0568,
		0x9898, 0x9AD8 + 14*4, 0xB9F0, 0xB9F0 + 14*4, 0x1AF8, 0x1AFC, 0xD4C8, 0xD4CC,
	} {
		if _, ok := ws.shared(off); !ok {
			t.Errorf("world flag 0x%X is not shared", off)
		}
	}
	for _, off := range []uint32{0xD4D8, 0xD4EC, 0xD520, 0x9898 + 15*4, 0xB9F0 + 15*4, 0x1B00, 0xD4C4} {
		if g, ok := ws.shared(off); ok {
			t.Errorf("non-shared global 0x%X should not be shared (got %s)", off, g.Name)
		}
	}
}

func TestAFKHandOffAndBroadcast(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")
	a.announce(0, kindPed, 7, pedBlob(100, 100, 10, 0, 0, 100))
	b.announce(0, kindPed, 7, pedBlob(110, 100, 10, 0, 0, 100))

	// Player1 spawns a zombie; Guest streams it.
	zID := a.announce(10, kindPed, 162, pedBlob(105, 100, 10, 0, 0, 100))
	b.wait(msgNew)

	// Player1 Alt-Tabs (paused=1 in msgPing).
	pw := wbuf{}
	pw.u32(1000)
	pw.u16(20)
	pw.u8(1)
	a.unrel(msgPing, pw.b)

	// Guest receives AFK notification for Player1 and takes ownership of the zombie.
	ar := rbuf{b: b.wait(msgAfk)}
	aid, _ := ar.u16()
	aflag, _ := ar.u8()
	if aid != a.id || aflag != 1 {
		t.Fatalf("afk msg got id=%d flag=%d, want %d/1", aid, aflag, a.id)
	}
	or := rbuf{b: b.wait(msgOwner)}
	oid, _ := or.u32()
	oowner, _ := or.u16()
	if oid != zID || oowner != b.id {
		t.Fatalf("handoff got ent=%d owner=%d, want %d/%d", oid, oowner, zID, b.id)
	}
	// Host should have migrated to active Guest.
	s.mu.Lock()
	hostNow := s.host
	s.mu.Unlock()
	if hostNow != b.id {
		t.Fatalf("host=%d, want %d after Player1 went AFK", hostNow, b.id)
	}

	// Late joiner immediately receives Player1's AFK status.
	c := dialBot(t, s, "Third")
	cr := rbuf{b: c.wait(msgAfk)}
	cid, _ := cr.u16()
	cflag, _ := cr.u8()
	if cid != a.id || cflag != 1 {
		t.Fatalf("late joiner afk got id=%d flag=%d, want %d/1", cid, cflag, a.id)
	}
}

func TestCarFuelEventDeliveredToOwner(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")
	a.announce(0, kindPed, 7, pedBlob(100, 100, 10, 0, 0, 100))
	b.announce(0, kindPed, 7, pedBlob(110, 100, 10, 0, 0, 100))

	carID := a.announce(21, kindVeh, 411, pedBlob(105, 100, 10, 0, 0, 100))
	w := wbuf{}
	w.u8(evCarFuel)
	w.f32(105)
	w.f32(100)
	w.f32(10)
	w.u32(carID)
	w.u8(2)
	w.f32(85.125)
	b.rel(msgEvent, w.b)

	ev := rbuf{b: a.wait(msgEvent)}
	from, _ := ev.u16()
	typ, _ := ev.u8()
	ev.f32()
	ev.f32()
	ev.f32()
	gotCar, _ := ev.u32()
	gotFl, _ := ev.u8()
	gotFuel, _ := ev.f32()
	if from != b.id || typ != evCarFuel || gotCar != carID || gotFl != 2 || gotFuel != 85.125 {
		t.Fatalf("got from=%d typ=%d car=%d fl=%d fuel=%g", from, typ, gotCar, gotFl, gotFuel)
	}
}

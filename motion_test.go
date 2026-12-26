package main

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func runBlob(x, y float32) []byte {
	b := append(pedBlob(x, y, 0, 0, 255, 75), make([]byte, 36)...)
	b[36], b[37], b[38] = 254, 255, 24
	b[46] = 160 // passive partial layer on a running ZA zombie
	return b
}

func TestZombieCanRunBeforeBindArrives(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	const key, stamp = 1317, 9910
	w := wbuf{}
	w.u32(key)
	w.u8(kindPed)
	w.u16(18687)
	w.blob([]byte{pedZombie, 0, 0, 0, 0})
	w.blob(runBlob(0, 0))
	w.u32(0)
	w.u32(stamp)
	s.onNew(a, w.b)
	id := s.world.byKey[ownerKey(a.ID, key)]
	e := s.world.ents[id]
	if e == nil || e.StateAt != stamp {
		t.Fatal("lost original creation time")
	}
	b.stream[id] = true
	send := func(p *player, seq uint16, ref uint32, token uint32, x float32) {
		state := wbuf{}
		if ref == 0 {
			state.u32(key)
			state.u32(token)
		}
		state.b = append(state.b, runBlob(x, 0)...)
		f := wbuf{}
		f.u32(uint32(s.now - 40))
		f.u8(1)
		f.u32(ref)
		f.blob(state.b)
		s.onSync(p, seq, f.b)
	}
	send(b, 1, 0, stamp, 7)
	send(a, 2, 0, stamp-1, 8)
	if e.X != 0 || e.HaveSeq || b.dirty[id] {
		t.Fatal("wrong owner or generation moved a body")
	}
	send(a, 3, 0, stamp, .5)
	if e.X != .5 || !b.dirty[id] || s.world.ents[0] != nil {
		t.Fatal("early update lost or created a duplicate")
	}
	s.now += 50
	send(a, 4, id, 0, 1)
	if e.X != 1 || !e.run.ready {
		t.Fatal("motion lost on binding")
	}
	s.now += 50
	send(a, 5, 0, stamp, 3)
	if e.X != 1 {
		t.Fatal("accepted temporary key after binding")
	}
}

func TestZombieRelayUsesSenderClockAndPreservesBody(t *testing.T) {
	s, a, other := syncPair(t, "survival")
	z, _ := s.world.register(a.ID, 10, kindPed, 18688, []byte{23, 0, 0, 0, 0}, runBlob(0, 0), s.now)
	send := func(seq uint16, stamp uint32, x, y float32) {
		w := wbuf{}
		w.u32(stamp)
		w.u8(1)
		w.u32(z.ID)
		w.blob(runBlob(x, y))
		s.onSync(a, seq, w.b)
	}
	s.now += 280
	send(1, 10050, -0.3, 0.4)
	if z.run.ready {
		t.Fatal("predicted from one step")
	}
	send(3, 10150, -0.9, 1.2)
	send(2, 10100, 50, 50) // late packet
	if !z.run.ready {
		t.Fatal("failed to recognize continuous run")
	}
	w := wbuf{}
	w.u32(z.ID)
	w.u16(130)
	z.writeSyncState(&w)
	want := runBlob(-0.9, 1.2)
	if !bytes.Equal(z.State, want) {
		t.Fatal("changed the authoritative body")
	}
	binary.LittleEndian.PutUint16(want[23:], 65536-1200)
	binary.LittleEndian.PutUint16(want[25:], 1600)
	if len(w.b) != 7+len(want) || int(w.b[6]) != len(want) || !bytes.Equal(w.b[7:], want) {
		t.Fatal("sent a different body, speed or layout")
	}
	s.world.transfer(z, other.ID, 9)
	if z.run != (zombieRun{}) {
		t.Fatal("inherited previous owner's velocity")
	}
}

func TestZombieRelayStopsAtDiscontinuities(t *testing.T) {
	for name, modify := range map[string]func(*entity, []byte){
		"turn":    func(e *entity, b []byte) { copy(b, runBlob(1, 0.5)) },
		"stopped": func(e *entity, b []byte) { copy(b, runBlob(1, 0)) },
		"late":    func(e *entity, b []byte) { e.StateAt -= 350 },
		"attack":  func(e *entity, b []byte) { b[44], b[45], b[46] = 254, 255, 32 },
		"dead":    func(e *entity, b []byte) { b[20] = 1 },
		"pinned":  func(e *entity, b []byte) { b[52] = 2 },
		"area":    func(e *entity, b []byte) { b[56] = 4 },
		"special": func(e *entity, b []byte) { e.Spawn[4] = 1 },
		"player":  func(e *entity, b []byte) { e.ID = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			e, _ := w.register(1, 2, kindPed, 18687, []byte{23, 0, 0, 0, 0}, runBlob(0, 0), 100)
			w.setState(e, runBlob(.5, 0), 150)
			w.setState(e, runBlob(1, 0), 200)
			if !e.run.ready {
				t.Fatal("missing initial run")
			}
			b := runBlob(1.5, 0)
			modify(e, b)
			w.setState(e, b, 250)
			out := wbuf{}
			e.writeSyncState(&out)
			if !bytes.Equal(out.b[1:], b) {
				t.Fatal("velocity survived discontinuity")
			}
		})
	}
}

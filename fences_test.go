package main

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestPanelBreakRequiresLocalDriver(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	v := vehBlobWithTrailer(0, 0, 0, 0)
	binary.LittleEndian.PutUint32(v[36:], math.Float32bits(890))
	car, _ := s.world.register(a.ID, 8, kindVeh, 500, nil, v, s.now)
	a.Car, a.Seat = car.ID, 0
	b.Car, b.Seat = car.ID, 1
	b.stream[car.ID] = true
	hit := func(x float32, model uint16, elapsed int64) []byte {
		w := wbuf{}
		w.u8(evFence)
		w.f32(x)
		w.f32(2)
		w.f32(1)
		w.u16(model)
		w.u32(uint32(s.now - elapsed))
		return w.b
	}
	event := hit(3, 1412, 100)
	s.onEvent(b, event)
	b.Seat = 0
	s.onEvent(b, event)
	b.Seat = 1
	s.onEvent(a, hit(3, 411, 50))
	s.onEvent(a, hit(30, 1412, 50))
	s.onEvent(a, hit(3, 1412, 1050))
	s.onEvent(a, hit(3, 1412, -3000))
	s.onEvent(a, hit(float32(math.NaN()), 1412, 50))
	a.Paused = true
	s.onEvent(a, event)
	a.Paused = false
	if len(s.fences) != 0 {
		t.Fatal("accepted invalid fence contact")
	}
	s.onEvent(a, event)
	s.onEvent(a, event)
	if len(s.fences) != 1 || len(b.S.pending) != 1 {
		t.Fatal("impact missing or duplicated")
	}
	for _, packet := range b.S.pending {
		if packet.typ != msgEvent || len(packet.body) != 19 || packet.body[4] != evFence || binary.LittleEndian.Uint16(packet.body[2:]) != 0 || binary.LittleEndian.Uint16(packet.body[17:]) != 1412 {
			t.Fatal("unexpected world event")
		}
	}
	b.X = 200
	s.tickFences()
	if len(b.fenceSeen) != 0 {
		t.Fatal("did not release streamed panel")
	}
	b.X = 10
	s.now += 500
	s.tickFences()
	if len(b.S.pending) != 2 {
		t.Fatal("missing replay for returning car")
	}
	a.X, b.X = 240, 240
	s.now += 46000
	s.tickFences()
	if len(s.fences) != 0 {
		t.Fatal("abandoned panel outlived unloaded map")
	}
}

func TestCloseZombieContact(t *testing.T) {
	s, a, b := syncPair(t, "survival")
	z, _ := s.world.register(a.ID, 12, kindPed, 14, []byte{pedZombie, 0, 0, 0, 0}, pedBlob(1, 1, 1, 0, 255, 140), s.now)
	a.stream[uint32(b.ID)] = true
	w := wbuf{}
	w.u32(uint32(b.ID))
	w.u32(z.ID)
	w.u8(0)
	w.u16(150)
	w.u8(3)
	w.u8(0)
	s.onHit(a, w.b)
	if len(b.S.pending) != 1 {
		t.Fatal("missing bite")
	}
	for _, packet := range b.S.pending {
		if packet.typ != msgHit || len(packet.body) != 21 || binary.LittleEndian.Uint32(packet.body[17:]) != uint32(s.now) {
			t.Fatal("missing server time on melee contact")
		}
	}
	s.world.setState(z, pedBlob(9, 0, 0, 0, 255, 140), s.now)
	s.onHit(a, w.b)
	s.world.setState(z, pedBlob(0, 0, -6, 0, 255, 140), s.now)
	s.onHit(a, w.b)
	s.world.setState(z, pedBlob(0, 0, 0, 0, 255, 0), s.now)
	s.onHit(a, w.b)
	if len(b.S.pending) != 1 {
		t.Fatal("sent distant or dead zombie contact")
	}
}

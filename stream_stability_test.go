package main

import "testing"

func TestStreamKeepsNativeTwinUntilRelease(t *testing.T) {
	s, a, b := syncPair(t, "survival_vc")
	park := func(p *player, key uint32) {
		w := wbuf{}
		w.u32(key)
		w.u8(kindVeh)
		w.u16(405)
		w.blob([]byte{0, 0})
		w.blob(vehBlobWithTrailer(0, 0, 4, 0))
		w.u32(0x5F2400 + 51)
		s.onNew(p, w.b)
	}
	park(a, 100)
	b.X = s.cfg.Stream + 50 // owner still advertises here (stream + 60)
	park(b, 101)
	id := s.world.byKey[ownerKey(a.ID, 100)]
	for range 10 {
		s.refreshStreams(b)
		if !b.stream[id] || s.world.ents[id].Twins[b.ID] != 101 {
			t.Fatal("gave an active PARK_C slot back to the local generator")
		}
	}
	del := wbuf{}
	del.u8(1)
	del.u32(id)
	s.onDel(b, del.b)
	s.refreshStreams(b)
	if b.stream[id] || s.world.ents[id] == nil {
		t.Fatal("releasing a local handle must leave only its distant owner")
	}
}

func TestStableStreamAtCapacity(t *testing.T) {
	for _, kind := range []byte{kindVeh, kindPed} {
		s, a, b := syncPair(t, "survival_vc")
		publish := func(key uint32, x float32) uint32 {
			w := wbuf{}
			w.u32(key)
			w.u8(kind)
			if kind == kindVeh {
				w.u16(405)
				w.blob([]byte{0, 0})
				w.blob(vehBlobWithTrailer(x, 0, 4, 0))
			} else {
				w.u16(7)
				w.blob([]byte{23, 0, 0, 0, 0})
				w.blob(runBlob(x, 0))
			}
			w.u32(0)
			s.onNew(a, w.b)
			id := s.world.byKey[ownerKey(a.ID, key)]
			if id == 0 {
				t.Fatal("missing entity", kind, key)
			}
			return id
		}
		var first []uint32
		for i := range streamCap(kind) {
			first = append(first, publish(uint32(i+1), 100))
		}
		s.refreshStreams(b)
		extra := publish(500, 140)
		if b.stream[extra] {
			t.Fatal("unranked NEW bypassed the full stream", kind)
		}
		for i := range 40 {
			s.world.ents[extra].X = 97 + float32(i%6)
			s.refreshStreams(b)
			for _, id := range first {
				if !b.stream[id] {
					t.Fatal("small movement evicted an existing body", kind, id)
				}
			}
		}
		s.world.ents[extra].X = 5
		s.refreshStreams(b)
		if !b.stream[extra] || b.stream[first[len(first)-1]] {
			t.Fatal("near body should replace the last tied candidate", kind)
		}
	}
}

package main

import "testing"

func TestIndependentZombieHitWhileOrderedGapIsOpen(t *testing.T) {
	s, shooter, owner := syncPair(t, "survival")
	z, _ := s.world.register(owner.ID, 123, kindPed, 18681, []byte{pedZombie, 0, 0, 0, 0}, runBlob(1, 0), s.now)
	shooter.stream[z.ID] = true
	hit := func(id uint32, gun byte) []byte {
		w := wbuf{}
		w.u32(id)
		w.u32(uint32(shooter.ID))
		w.u8(gun)
		w.u16(200)
		w.u8(3)
		w.u8(0)
		return w.b
	}
	tx, rx := newSession(), shooter.S
	tx.outR, rx.inR = 65535, 65535
	gap := tx.reliable(msgNew, []byte{9}, 0)
	h := tx.reliable(msgHit, hit(z.ID, 30), 1)
	melee := tx.reliable(msgHit, hit(z.ID, 0), 2)
	pvp := tx.reliable(msgHit, hit(uint32(owner.ID), 30), 3)
	pass := func(pkt []byte) []delivered {
		header, body, _, err := decode(pkt)
		if err != nil {
			t.Fatal(err)
		}
		return rx.receiveReady(header, body, func(b []byte) bool { return s.readyZombieHit(shooter, b) })
	}
	if msg := pass(h); len(msg) != 1 || msg[0].typ != msgHit {
		t.Fatal("blocked a live zombie hit")
	}
	if len(pass(h)) != 0 || len(pass(melee)) != 0 || len(pass(pvp)) != 0 {
		t.Fatal("duplicate, player or melee hit escaped ordering")
	}
	retry := tx.resend(121, 600)
	if len(retry) != 1 || len(pass(retry[0])) != 0 {
		t.Fatal("early retry missing or dealt damage twice")
	}
	msg := pass(gap)
	if len(msg) != 3 || msg[0].typ != msgNew || msg[1].payload[8] != 0 || msg[2].payload[8] != 30 ||
		rx.inR != 3 || len(rx.held) != 0 || len(pass(h)) != 0 {
		t.Fatal("replayed damage or lost ordering at sequence wrap")
	}
	for _, gun := range []byte{22, 38, 81, 89, 100, 116, 144, 170, 200, 228} {
		if !s.readyZombieHit(shooter, hit(z.ID, gun)) {
			t.Fatalf("bullet weapon %d blocked by unrelated reliable data", gun)
		}
	}
	for _, other := range []byte{0, 9, 17, 35, 37, 39, 51, 92, 93, 107, 109, 119, 148, 183, 214, 230} {
		if s.readyZombieHit(shooter, hit(z.ID, other)) {
			t.Fatalf("non-bullet or scripted weapon %d delivered out of order", other)
		}
	}
	owner.Paused = true
	if s.readyZombieHit(shooter, hit(z.ID, 30)) {
		t.Fatal("early damage on a paused owner")
	}
	owner.Paused = false
	z.Spawn[4] = 1
	if s.readyZombieHit(shooter, hit(z.ID, 30)) {
		t.Fatal("early damage on a scripted infected")
	}
}

func TestLateReliableDoesNotRewindAckWindow(t *testing.T) {
	for _, start := range []uint16{0, 65520} {
		tx, rx := newSession(), newSession()
		tx.localSeq = start
		pass := func(s *session, pkt []byte) []delivered {
			h, p, _, err := decode(pkt)
			if err != nil {
				t.Fatal(err)
			}
			return s.receive(h, p)
		}
		old := tx.reliable(msgBind, []byte{1}, 0)
		for i := 0; i < 44; i++ {
			pass(rx, tx.unreliable(msgSync, nil, 10))
		}
		later := tx.reliable(msgHit, []byte{2}, 10)
		if len(pass(rx, later)) != 0 {
			t.Fatal("delivered a hit ahead of its binding")
		}
		top, mask := rx.remoteSeq, rx.recvBits
		got := pass(rx, old)
		if len(got) != 2 || got[0].typ != msgBind || got[1].typ != msgHit ||
			!rx.lateAck || rx.remoteSeq != top || rx.recvBits != mask {
			t.Fatal("late delivery corrupted ordering or the current ACK window")
		}
		pass(tx, rx.unreliable(msgAck, nil, 700))
		if tx.pending[0] != nil || tx.pending[1] == nil || !rx.needAck {
			t.Fatal("wrong message acknowledged")
		}
		pass(tx, rx.unreliable(msgAck, nil, 703))
		if len(tx.pending) != 0 {
			t.Fatal("the current window was not acknowledged")
		}
		if len(pass(rx, old)) != 0 || !rx.lateAck {
			t.Fatal("duplicate delivered or not acknowledged")
		}
	}
}

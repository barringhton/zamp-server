package main

import (
	"fmt"
	"math/rand"
	"net"
	"strings"
	"testing"
	"time"
)

func TestSessionOrderedUnderLoss(t *testing.T) {
	a, b := newSession(), newSession()
	rng := rand.New(rand.NewSource(1))
	var wire [][]byte
	now := int64(0)
	for i := 0; i < 200; i++ {
		wire = append(wire, a.reliable(msgChat, []byte{byte(i)}, now))
		wire = append(wire, a.unreliable(msgSync, []byte{0}, now))
	}
	var got []byte
	for round := 0; round < 400 && len(got) < 200; round++ {
		now += 130
		rng.Shuffle(len(wire), func(i, j int) { wire[i], wire[j] = wire[j], wire[i] })
		for _, pkt := range wire {
			if rng.Intn(3) == 0 {
				continue
			}
			h, p, _, err := decode(pkt)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range b.receive(h, p) {
				if m.typ == msgChat {
					got = append(got, m.payload[0])
				}
			}
		}
		ack := b.unreliable(msgAck, nil, now)
		if rng.Intn(4) != 0 {
			h, p, _, _ := decode(ack)
			a.receive(h, p)
		}
		wire = a.resend(now, resendAfter)
	}
	if len(got) != 200 {
		t.Fatalf("delivered %d of 200", len(got))
	}
	for i, v := range got {
		if int(v) != i {
			t.Fatalf("out of order at %d: %d", i, v)
		}
	}
	if len(a.pending) != 0 {
		// The last acks may still be in flight; one more exchange clears them.
		h, p, _, _ := decode(b.unreliable(msgAck, nil, now))
		a.receive(h, p)
	}
}

// A long freeze leaves thousands of reliable messages in flight. The ones
// that arrive ahead of a lost one are acked, so they must be held up to maxHeld.
func TestSessionHoldsFarAhead(t *testing.T) {
	a, b := newSession(), newSession()
	const n = 2000
	wire := make([][]byte, n)
	for i := range wire {
		wire[i] = a.reliable(msgChat, []byte{byte(i), byte(i >> 8)}, 0)
	}
	var got []int
	take := func(pkt []byte) {
		h, p, _, _ := decode(pkt)
		for _, m := range b.receive(h, p) {
			got = append(got, int(m.payload[0])|int(m.payload[1])<<8)
		}
		h, p, _, _ = decode(b.unreliable(msgAck, nil, 0))
		a.receive(h, p)
	}
	for _, pkt := range wire[1:] {
		take(pkt)
	}
	if len(got) != 0 || len(a.pending) != 1 {
		t.Fatalf("delivered %d early, %d pending", len(got), len(a.pending))
	}
	if a.stalled(relStallMs/2, relStallMs) || !a.stalled(relStallMs+1, relStallMs) {
		t.Fatal("stall detection")
	}
	for _, pkt := range a.resend(resendAfter, resendAfter) {
		take(pkt)
	}
	if len(got) != n {
		t.Fatalf("delivered %d of %d", len(got), n)
	}
	for i, v := range got {
		if v != i {
			t.Fatalf("out of order at %d: %d", i, v)
		}
	}
}

// A burst longer than the 32-datagram ack window is fully acked when the
// receiver acks every ackEvery datagrams.
func TestSessionAcksBurst(t *testing.T) {
	a, b := newSession(), newSession()
	ack := func() {
		h, p, _, _ := decode(b.unreliable(msgAck, nil, 0))
		a.receive(h, p)
	}
	for i := 0; i < 100; i++ {
		h, p, _, _ := decode(a.reliable(msgChat, []byte{byte(i)}, 0))
		b.receive(h, p)
		if b.heard >= ackEvery {
			ack()
		}
	}
	ack()
	if len(a.pending) != 0 {
		t.Fatalf("%d of 100 left unacked", len(a.pending))
	}
}

func startTestServer(t *testing.T) *server {
	t.Helper()
	cfg := loadConfig("server.json")
	cfg.Bind = "127.0.0.1:0"
	cfg.Rcon = "secret"
	s := newServer(cfg, t.TempDir())
	if err := s.listen(); err != nil {
		t.Fatal(err)
	}
	go s.readLoop()
	go func() {
		for {
			select {
			case <-s.quit:
				return
			default:
			}
			s.tick()
			time.Sleep(10 * time.Millisecond)
		}
	}()
	t.Cleanup(func() {
		select {
		case <-s.quit:
		default:
			close(s.quit)
		}
		_ = s.conn.Close()
	})
	return s
}

type bot struct {
	t    *testing.T
	conn *net.UDPConn
	s    *session
	id   uint16
	box  []delivered
}

func dialBot(t *testing.T, s *server, nick string) *bot {
	t.Helper()
	return dialBotFrom(t, s, nick, nil)
}

func dialBotFrom(t *testing.T, s *server, nick string, local *net.UDPAddr) *bot {
	t.Helper()
	raddr, _ := net.ResolveUDPAddr("udp4", s.conn.LocalAddr().String())
	c, err := net.DialUDP("udp4", local, raddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	b := &bot{t: t, conn: c, s: newSession()}
	w := wbuf{}
	w.str(nick, maxName)
	w.u16(protoVersion)
	b.raw(b.s.unreliable(msgHello, w.b, 0))
	m := b.wait(msgWelcome)
	r := rbuf{b: m}
	b.id, _ = r.u16()
	if b.id == 0 {
		t.Fatal("no id")
	}
	return b
}

func (b *bot) raw(pkt []byte) { _, _ = b.conn.Write(pkt) }

func (b *bot) rel(typ byte, payload []byte) { b.raw(b.s.reliable(typ, payload, 0)) }

func (b *bot) unrel(typ byte, payload []byte) { b.raw(b.s.unreliable(typ, payload, 0)) }

// wait returns the payload of the next message of type typ.
func (b *bot) wait(typ byte) []byte {
	b.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		for i, m := range b.box {
			if m.typ == typ {
				b.box = append(b.box[:i], b.box[i+1:]...)
				return m.payload
			}
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("bot %d: no message %d", b.id, typ)
		}
		_ = b.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		buf := make([]byte, 2048)
		n, err := b.conn.Read(buf)
		if err != nil {
			b.unrel(msgAck, nil)
			continue
		}
		h, p, _, err := decode(buf[:n])
		if err != nil {
			continue
		}
		b.box = append(b.box, b.s.receive(h, append([]byte(nil), p...))...)
		if b.s.needAck {
			b.unrel(msgAck, nil)
		}
	}
}

func pedBlob(x, y, z float32, car uint32, seat byte, hp uint16) []byte {
	w := wbuf{}
	w.f32(x)
	w.f32(y)
	w.f32(z)
	w.u32(car)
	w.u8(seat)
	w.u16(hp)
	w.u8(0)
	w.u8(0)
	return w.b
}

func posBlob(x, y, z float32) []byte {
	w := wbuf{}
	w.f32(x)
	w.f32(y)
	w.f32(z)
	return w.b
}

func (b *bot) announce(key uint32, kind byte, model uint16, state []byte) uint32 {
	w := wbuf{}
	w.u32(key)
	w.u8(kind)
	w.u16(model)
	w.blob([]byte{7})
	w.blob(state)
	b.rel(msgNew, w.b)
	for {
		r := rbuf{b: b.wait(msgBind)}
		k, _ := r.u32()
		id, _ := r.u32()
		if k == key {
			return id
		}
	}
}

func readNew(p []byte) (id uint32, owner uint16, kind byte, model uint16) {
	r := rbuf{b: p}
	id, _ = r.u32()
	owner, _ = r.u16()
	kind, _ = r.u8()
	model, _ = r.u16()
	return
}

func TestStreamClaimTake(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")

	if id := a.announce(0, kindPed, 7, pedBlob(100, 100, 10, 0, 0, 100)); id != uint32(a.id) {
		t.Fatalf("player entity %d, want %d", id, a.id)
	}
	b.announce(0, kindPed, 9, pedBlob(105, 100, 10, 0, 0, 100))

	zombie := a.announce(77, kindPed, 162, pedBlob(110, 100, 10, 0, 0, 100))
	car := a.announce(78, kindVeh, 411, posBlob(103, 100, 10))
	loot := a.announce(79, kindPickup, 1240, posBlob(104, 100, 10))
	far := a.announce(80, kindPed, 162, pedBlob(3000, 3000, 10, 0, 0, 100))

	seen := map[uint32]bool{}
	for len(seen) < 4 {
		id, owner, _, _ := readNew(b.wait(msgNew))
		if id == far {
			t.Fatal("far entity streamed")
		}
		if id != uint32(a.id) && owner != a.id {
			t.Fatalf("owner %d", owner)
		}
		seen[id] = true
	}
	if !seen[zombie] || !seen[car] || !seen[loot] || !seen[uint32(a.id)] {
		t.Fatalf("missing streams: %v", seen)
	}

	w := wbuf{}
	w.u32(uint32(s.clock()))
	w.u8(1)
	w.u32(zombie)
	w.blob(pedBlob(111, 100, 10, 0, 0, 55))
	a.unrel(msgSync, w.b)
	for {
		r := rbuf{b: b.wait(msgSync)}
		r.u32()
		n, _ := r.u8()
		hit := false
		for i := 0; i < int(n); i++ {
			id, _ := r.u32()
			r.u16()
			st, _ := r.blob()
			if hp, _, _ := pedHealth(st); id == zombie && hp == 55 {
				hit = true
			}
		}
		if hit {
			break
		}
	}

	hw := wbuf{}
	hw.u32(zombie)
	hw.u32(uint32(b.id))
	hw.u8(24)
	hw.u16(40)
	hw.u8(9)
	hw.u8(0)
	b.rel(msgHit, hw.b)
	r := rbuf{b: a.wait(msgHit)}
	if target, _ := r.u32(); target != zombie {
		t.Fatalf("hit target %d", target)
	}

	cw := wbuf{}
	cw.u32(car)
	cw.u32(5000)
	b.rel(msgClaim, cw.b)
	r = rbuf{b: b.wait(msgOwner)}
	if id, _ := r.u32(); id != car {
		t.Fatal("owner for wrong entity")
	}
	if owner, _ := r.u16(); owner != b.id {
		t.Fatalf("claim denied, owner %d", owner)
	}
	r = rbuf{b: a.wait(msgOwner)}
	r.u32()
	if owner, _ := r.u16(); owner != b.id {
		t.Fatal("old owner not told")
	}

	tw := wbuf{}
	tw.u32(loot)
	b.rel(msgTake, tw.b)
	r = rbuf{b: a.wait(msgTake)}
	if id, _ := r.u32(); id != loot {
		t.Fatal("take not forwarded")
	}
	if key, _ := r.u32(); key != 79 {
		t.Fatal("take key")
	}
	r = rbuf{b: b.wait(msgDel)}
	r.u8()
	if id, _ := r.u32(); id != loot {
		t.Fatal("loot not removed for taker")
	}

	a.rel(msgBye, nil)
	r = rbuf{b: b.wait(msgLeave)}
	if id, _ := r.u16(); id != a.id {
		t.Fatal("leave")
	}
	if e := s.world.ents[car]; e == nil || e.Owner != b.id {
		t.Fatal("claimed car must survive its creator leaving")
	}
}

func TestQueryV1(t *testing.T) {
	s := startTestServer(t)
	raddr, _ := net.ResolveUDPAddr("udp4", s.conn.LocalAddr().String())
	c, err := net.DialUDP("udp4", nil, raddr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pkt := make([]byte, 12)
	pkt[0], pkt[1], pkt[2], pkt[3] = 0x5A, 0x41, 1, msgQuery
	_, _ = c.Write(pkt)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	h, p, _, err := decode(buf[:n])
	if err != nil || h.Type != msgInfo {
		t.Fatalf("type %d err %v", h.Type, err)
	}
	r := rbuf{b: p}
	if name, ok := r.str(maxName); !ok || name == "" {
		t.Fatal("empty name")
	}
}

func TestOversizedDatagramKeepsListening(t *testing.T) {
	s := startTestServer(t)
	raddr, _ := net.ResolveUDPAddr("udp4", s.conn.LocalAddr().String())
	c, err := net.DialUDP("udp4", nil, raddr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write(make([]byte, 3000))
	time.Sleep(100 * time.Millisecond)
	dialBot(t, s, "after")
}

func TestModeChangeReachesPlayers(t *testing.T) {
	s := startTestServer(t)
	a, b := dialBot(t, s, "Player1"), dialBot(t, s, "Guest")
	s.mu.Lock()
	out := s.console("mode survival_vc", nil)
	s.mu.Unlock()
	if !strings.Contains(out, "map=vc") {
		t.Fatalf("mode: %q", out)
	}
	for _, bt := range []*bot{a, b} {
		r := rbuf{b: bt.wait(msgMode)}
		mode, _ := r.str(maxName)
		mapName, _ := r.str(maxName)
		auto, _ := r.u8()
		if mode != "survival_vc" || mapName != "vc" || auto != 1 {
			t.Fatalf("bot %d: %s %s %d", bt.id, mode, mapName, auto)
		}
	}
	s.mu.Lock()
	out = s.console("mode nosuch", nil)
	s.mu.Unlock()
	if !strings.Contains(out, "нет такого режима") || !strings.Contains(out, "mode=survival_vc") {
		t.Fatalf("unknown mode: %q", out)
	}
}

func TestCampTurnsOnAttackersGroup(t *testing.T) {
	s := startTestServer(t)
	a, b, c := dialBot(t, s, "Player1"), dialBot(t, s, "Guest"), dialBot(t, s, "Third")
	for _, bt := range []*bot{a, b, c} {
		bt.announce(0, kindPed, 0, pedBlob(100, 100, 10, 0, 0, 100))
	}
	s.mu.Lock()
	s.byID[a.id].Group, s.byID[c.id].Group = 7, 7
	s.mu.Unlock()

	read := func(p []byte) (byte, []uint16) {
		r := rbuf{b: p}
		camp, _ := r.u8()
		n, _ := r.u8()
		ids := make([]uint16, n)
		for i := range ids {
			ids[i], _ = r.u16()
		}
		return camp, ids
	}
	want := fmt.Sprint([]uint16{a.id, c.id})
	// a's own game saw its camp turn on it
	a.rel(msgCamp, []byte{3, 0, 0})
	for _, bt := range []*bot{a, b, c} {
		if camp, ids := read(bt.wait(msgCamp)); camp != 3 || fmt.Sprint(ids) != want {
			t.Fatalf("bot %d: camp %d ids %v, want 3 %s", bt.id, camp, ids, want)
		}
	}
	// b owns the NPC a hit
	b.rel(msgCamp, []byte{4, byte(a.id), byte(a.id >> 8)})
	for _, bt := range []*bot{a, b, c} {
		if camp, ids := read(bt.wait(msgCamp)); camp != 4 || fmt.Sprint(ids) != want {
			t.Fatalf("bot %d: camp %d ids %v, want 4 %s", bt.id, camp, ids, want)
		}
	}
}

func TestGiveOnlyWithinGroup(t *testing.T) {
	s := startTestServer(t)
	a, b, c := dialBot(t, s, "Player1"), dialBot(t, s, "Guest"), dialBot(t, s, "Third")
	for _, bt := range []*bot{a, b, c} {
		bt.announce(0, kindPed, 0, pedBlob(100, 100, 10, 0, 0, 100))
	}
	s.mu.Lock()
	s.byID[a.id].Group, s.byID[b.id].Group = 7, 7
	s.mu.Unlock()
	a.rel(msgInv, invPayload(inventory{3, 1, 0, 0, 2, 0}))
	b.rel(msgInv, invPayload(inventory{0, 0, 0, 0, 0, 0}))
	c.rel(msgInv, invPayload(inventory{0, 0, 0, 0, 0, 0}))

	give := func(from *bot, to uint16, item byte, n uint16) {
		w := wbuf{}
		w.u16(to)
		w.u8(item)
		w.u16(n)
		from.rel(msgGive, w.b)
	}
	reply := func(p []byte) (byte, uint16, byte, uint16) {
		r := rbuf{b: p}
		kind, _ := r.u8()
		other, _ := r.u16()
		item, _ := r.u8()
		n, _ := r.u16()
		return kind, other, item, n
	}
	give(a, b.id, 0, 2)
	if k, o, i, n := reply(a.wait(msgGive)); k != giveDone || o != b.id || i != 0 || n != 2 {
		t.Fatalf("giver: %d %d %d %d", k, o, i, n)
	}
	if k, o, i, n := reply(b.wait(msgGive)); k != giveGot || o != a.id || i != 0 || n != 2 {
		t.Fatalf("receiver: %d %d %d %d", k, o, i, n)
	}
	give(a, c.id, 4, 1)
	if k, _, _, n := reply(a.wait(msgGive)); k != giveReturned || n != 1 {
		t.Fatalf("outside the group: kind %d n %d", k, n)
	}
	give(a, b.id, 1, 5)
	if k, _, _, _ := reply(a.wait(msgGive)); k != giveReturned {
		t.Fatalf("more than held: kind %d", k)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID[a.id].Inv != (inventory{1, 1, 0, 0, 2, 0}) || s.byID[b.id].Inv != (inventory{2, 0, 0, 0, 0, 0}) {
		t.Fatalf("after: %v %v", s.byID[a.id].Inv, s.byID[b.id].Inv)
	}
	if s.inv.byNick["guest"] != (inventory{2, 0, 0, 0, 0, 0}) {
		t.Fatalf("kept: %v", s.inv.byNick)
	}
}

func TestInventoryComesBack(t *testing.T) {
	dir := t.TempDir()
	st := newInvStore(dir)
	st.put("Player1", inventory{4, 0, 1, 0, 0, 2})
	st.save()
	s := newServer(loadConfig("server.json"), dir)
	if s.inv.byNick["player1"] != (inventory{4, 0, 1, 0, 0, 2}) {
		t.Fatalf("after restart: %v", s.inv.byNick)
	}
}

func TestDeathLine(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1"}
	g := &player{ID: 2, Key: "g", Nick: "Guest"}
	for _, p := range []*player{a, g} {
		s.players[p.Key], s.byID[p.ID] = p, p
		s.world.register(p.ID, 0, kindPed, 0, []byte{28, 1}, pedBlob(0, 0, 0, 0, 0, 100), 0)
	}
	zombie, _ := s.world.register(1, 5, kindPed, 162, []byte{pedZombie, 0}, pedBlob(0, 0, 0, 0, 0, 100), 0)
	squad, _ := s.world.register(1, 6, kindPed, 285, []byte{pedSquad, 0}, pedBlob(0, 0, 0, 0, 0, 100), 0)
	cop, _ := s.world.register(2, 7, kindPed, 280, []byte{6, 0}, pedBlob(0, 0, 0, 0, 0, 100), 0)
	car, _ := s.world.register(2, 8, kindVeh, 411, []byte{0, 0}, posBlob(0, 0, 0), 0)
	g.Car, g.Seat = car.ID, 0

	for _, c := range []struct {
		killer uint32
		weapon byte
		want   string
	}{
		{2, 24, "Guest убил Player1"},
		{1, 24, "Player1 погиб"},
		{zombie.ID, 0, "Player1 убит зомби"},
		{squad.ID, 31, "Player1 убит отрядом"},
		{cop.ID, 22, "Player1 убит NPC"},
		{car.ID, 49, "Guest сбил Player1"},
		{0, 53, "Player1 утонул"},
		{zombie.ID, 54, "Player1 разбился"},
		{0, 54, "Player1 разбился"},
		{0, 0, "Player1 погиб"},
	} {
		if got := s.deathLine(a, c.killer, c.weapon); got != c.want {
			t.Errorf("killer %d weapon %d: %q, want %q", c.killer, c.weapon, got, c.want)
		}
	}
	g.Car = 0
	if got := s.deathLine(a, car.ID, 49); got != "Player1 сбит машиной" {
		t.Errorf("empty car: %q", got)
	}
}

func TestMatchSyncAndHostHandoff(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.applyMode("versus", false)
	s.now = 10000
	a := &player{ID: 1, Key: "a", Nick: "Player1", S: newSession()}
	g := &player{ID: 2, Key: "g", Nick: "Guest", S: newSession()}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[g.Key], s.byID[g.ID] = g, g
	s.host = 1

	// Non-host update is ignored.
	w := wbuf{}
	w.u8(matchVersus)
	w.u8(0)
	w.u32(2)
	w.u32(0)
	w.f32(100)
	w.f32(200)
	w.f32(15)
	w.u32(90000)
	w.u32(3)
	w.u32(4)
	w.u32(13)
	w.u32(24)
	s.onMatch(g, w.b)
	if s.match.Active {
		t.Fatal("non-host updated match")
	}

	// Host update is accepted and timer ticks down for late joiners.
	s.onMatch(a, w.b)
	if !s.match.Active || s.match.Round != 2 || s.match.ArenaX != 100 || s.match.ScoreA != 3 || s.match.ScoreB != 4 || s.match.TotalA != 13 || s.match.TotalB != 24 {
		t.Fatalf("unexpected match state: %+v", s.match)
	}
	s.now = 15000
	r := rbuf{b: s.matchPayload()}
	serial, _ := r.u32()
	if serial != s.matchSerial || serial == 0 {
		t.Fatal("missing match serial")
	}
	host, _ := r.u16()
	kind, _ := r.u8()
	_, _ = r.u8()
	round, _ := r.u32()
	_, _ = r.u32()
	ax, _ := r.f32()
	ay, _ := r.f32()
	az, _ := r.f32()
	rem, _ := r.u32()
	if host != 1 || kind != matchVersus || round != 2 || ax != 100 || ay != 200 || az != 15 || rem != 85000 {
		t.Fatalf("unexpected payload: host=%d kind=%d round=%d pos=(%.1f,%.1f,%.1f) rem=%d", host, kind, round, ax, ay, az, rem)
	}
}

func TestDropHandsOffStreamedVehAndPed(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1", S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	g := &player{ID: 2, Key: "g", Nick: "Guest", X: 10, Y: 10, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[g.Key], s.byID[g.ID] = g, g
	s.host = 1

	car, _ := s.world.register(1, 100, kindVeh, 405, []byte{0, 0}, posBlob(12, 12, 5), 0)
	npc, _ := s.world.register(1, 101, kindPed, 162, []byte{pedZombie, 0}, pedBlob(15, 15, 5, 0, 0, 100), 0)
	deadNpc, _ := s.world.register(1, 102, kindPed, 162, []byte{pedZombie, 0}, pedBlob(15, 15, 5, 0, 0, 0), 0)
	g.stream[car.ID] = true
	g.stream[npc.ID] = true
	g.stream[deadNpc.ID] = true

	s.drop(a, "вышел")

	if got := s.world.ents[car.ID]; got == nil || got.Owner != g.ID {
		t.Fatalf("car not handed off to Guest: %+v", got)
	}
	if got := s.world.ents[npc.ID]; got == nil || got.Owner != g.ID {
		t.Fatalf("live npc not handed off to Guest: %+v", got)
	}
	if got := s.world.ents[deadNpc.ID]; got != nil {
		t.Fatalf("dead npc should be removed, got: %+v", got)
	}
}

func TestEvacBroadcastToAll(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, S: newSession()}
	g := &player{ID: 2, Key: "g", Nick: "Guest", Ready: true, X: 2500, Y: 2500, S: newSession()}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[g.Key], s.byID[g.ID] = g, g

	w := wbuf{}
	w.u8(evEvac)
	w.f32(100)
	w.f32(200)
	w.f32(15)
	w.u32(90000)
	s.onEvent(a, w.b)

	if len(g.S.pending) < 2 {
		t.Fatalf("expected chat + EV_EVAC reliable packets to distant player, got %d", len(g.S.pending))
	}
}

func TestSyncClockDriftDoesNotDropNewerSeq(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.now = 5000
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	e, _ := s.world.register(1, 0, kindPed, 0, []byte{0, 1}, pedBlob(0, 0, 5, 0, 0, 100), 4950)

	mkSync := func(at uint32, x float32) []byte {
		w := wbuf{}
		w.u32(at)
		w.u8(1)
		w.u32(e.ID)
		w.blob(pedBlob(x, 0, 5, 0, 0, 100))
		return w.b
	}

	// Seq 10 arrives at t=5040.
	s.onSync(a, 10, mkSync(5040, 10))
	if e.X != 10 || e.StateAt != 5040 {
		t.Fatalf("seq 10 failed: x=%.1f at=%d", e.X, e.StateAt)
	}
	// Seq 11 arrives after clock offset adjusted back 25ms (t=5015 < 5040): must still be accepted.
	s.now = 5033
	s.onSync(a, 11, mkSync(5015, 20))
	if e.X != 20 || e.StateAt != 5041 || a.LateSyncs != 0 {
		t.Fatalf("seq 11 should advance monotonically: x=%.1f at=%d late=%d", e.X, e.StateAt, a.LateSyncs)
	}
	// Out-of-order older seq 9 must be rejected.
	s.onSync(a, 9, mkSync(5050, 5))
	if e.X != 20 || a.LateSyncs != 1 {
		t.Fatalf("seq 9 should be rejected: x=%.1f late=%d", e.X, a.LateSyncs)
	}
}

func TestOccupiedVehicleStreamMarginAndRekey(t *testing.T) {
	cfg := loadConfig("server.json")
	cfg.Stream = 250
	s := newServer(cfg, t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, X: 280, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	g := &player{ID: 2, Key: "g", Nick: "Guest", Ready: true, X: 0, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[g.Key], s.byID[g.ID] = g, g

	car, _ := s.world.register(1, 100, kindVeh, 405, []byte{0, 0}, posBlob(280, 0, 5), 0)
	if s.wants(g, car, false) {
		t.Fatal("unoccupied car at 280m should not stream at 250m")
	}
	a.Car = car.ID
	if !s.wants(g, car, false) {
		t.Fatal("player-occupied car at 280m should stream with +50m margin")
	}

	// Rekey after handoff prevents duplicate registration under new local key.
	g.X = 100
	g.stream[car.ID] = true
	if !s.handOff(car) || car.Owner != g.ID {
		t.Fatal("expected car handoff to Guest")
	}
	w := wbuf{}
	w.u32(car.ID)
	w.u32(0x02000123)
	s.onClaim(g, w.b)
	if car.Key != 0x02000123 || s.world.byKey[ownerKey(g.ID, 0x02000123)] != car.ID {
		t.Fatalf("rekey failed: key=%#x", car.Key)
	}
}

func TestResendIntervalRTTAwareness(t *testing.T) {
	cases := []struct {
		ping int
		want int64
	}{
		{0, 120},
		{20, 120},
		{40, 120},
		{100, 240},
		{150, 340},
		{250, 540},
		{300, 600},
		{600, 600},
	}
	for _, c := range cases {
		if got := resendInterval(c.ping); got != c.want {
			t.Errorf("resendInterval(%d) = %d, want %d", c.ping, got, c.want)
		}
	}

	a := newSession()
	a.reliable(msgChat, []byte("hi"), 1000)
	after := resendInterval(200) // 440ms
	if pkts := a.resend(1200, after); len(pkts) != 0 {
		t.Fatalf("premature resend at +200ms for 200ms ping: got %d", len(pkts))
	}
	if pkts := a.resend(1440, after); len(pkts) != 1 {
		t.Fatalf("expected resend at +440ms for 200ms ping: got %d", len(pkts))
	}
}

func TestSessionHeldCapAndRecovery(t *testing.T) {
	a, b := newSession(), newSession()
	const n = maxHeld + 200
	wire := make([][]byte, n)
	for i := range wire {
		wire[i] = a.reliable(msgChat, []byte{byte(i), byte(i >> 8)}, 0)
	}
	var got []int
	take := func(pkt []byte) {
		h, p, _, _ := decode(pkt)
		for _, m := range b.receive(h, p) {
			got = append(got, int(m.payload[0])|int(m.payload[1])<<8)
		}
		h, p, _, _ = decode(b.unreliable(msgAck, nil, 0))
		a.receive(h, p)
	}
	for _, pkt := range wire[1:] {
		take(pkt)
	}
	if len(b.held) != maxHeld {
		t.Fatalf("held=%d, want cap %d", len(b.held), maxHeld)
	}
	// Overflow packets must NOT be acked, so a.pending still holds packet 0 + overflow.
	wantPending := 1 + (n - 1 - maxHeld)
	if len(a.pending) != wantPending {
		t.Fatalf("pending=%d, want %d", len(a.pending), wantPending)
	}
	now := int64(0)
	for round := 0; round < 20 && len(got) < n; round++ {
		now += resendAfter
		for _, pkt := range a.resend(now, resendAfter) {
			take(pkt)
		}
	}
	if len(got) != n {
		t.Fatalf("delivered %d of %d", len(got), n)
	}
	for i, v := range got {
		if v != i {
			t.Fatalf("out of order at %d: %d", i, v)
		}
	}
}

func TestSessionWrapAroundNoFalseAck(t *testing.T) {
	a, b := newSession(), newSession()
	// Send reliable r=0 at transport seq=10, pretend it was lost and resent at seq=11.
	a.localSeq = 10
	a.reliable(msgChat, []byte("first"), 0)
	// Later, localSeq wraps back to 10 and sends an unreliable packet; r=0 is still pending.
	a.localSeq = 10
	unrel := a.unreliable(msgSync, []byte{1}, 10)
	h, p, _, _ := decode(unrel)
	b.receive(h, p)
	ack := b.unreliable(msgAck, nil, 10)
	h, p, _, _ = decode(ack)
	a.receive(h, p)
	if len(a.pending) != 1 {
		t.Fatalf("unreliable ack at wrapped seq falsely cleared pending reliable message")
	}
}

func TestSessionResendPrioritizesOldest(t *testing.T) {
	a := newSession()
	for i := 0; i < resendBudget+30; i++ {
		a.reliable(msgChat, []byte{byte(i)}, int64(i))
	}
	pkts := a.resend(1000, resendAfter)
	if len(pkts) != resendBudget {
		t.Fatalf("got %d resends, want %d", len(pkts), resendBudget)
	}
	for i, pkt := range pkts {
		_, payload, _, err := decode(pkt)
		if err != nil {
			t.Fatal(err)
		}
		if got := int(payload[2]); got != i {
			t.Fatalf("resend[%d] was msg %d, want %d (oldest first)", i, got, i)
		}
	}
}

func TestOnDelHandsVehicleToOccupant(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, X: 0, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	passenger := &player{ID: 2, Key: "b", Nick: "Pass", Ready: true, X: 20, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	bystander := &player{ID: 3, Key: "c", Nick: "Near", Ready: true, X: 1, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	for _, p := range []*player{a, passenger, bystander} {
		s.players[p.Key], s.byID[p.ID] = p, p
	}
	car, _ := s.world.register(a.ID, 100, kindVeh, 405, []byte{0, 0}, posBlob(0, 0, 5), 0)
	passenger.Car, passenger.Seat = car.ID, 1
	passenger.stream[car.ID] = true
	bystander.stream[car.ID] = true

	w := wbuf{}
	w.u8(1)
	w.u32(car.ID)
	s.onDel(a, w.b)

	if got := s.world.ents[car.ID]; got == nil || got.Owner != passenger.ID {
		t.Fatalf("car should hand off to passenger (id=%d), got %+v", passenger.ID, got)
	}
	if a.stream[car.ID] {
		t.Fatal("deleting old owner must not keep car in its stream map")
	}
	if passenger.stream[car.ID] {
		t.Fatal("new owner must not keep car in its stream map")
	}
}

func TestOnNewReplacedClearsDirty(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, X: 0, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	b := &player{ID: 2, Key: "b", Nick: "Guest", Ready: true, X: 5, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[b.Key], s.byID[b.ID] = b, b

	e, _ := s.world.register(a.ID, 55, kindPed, 162, []byte{pedZombie}, pedBlob(2, 0, 5, 0, 0, 100), 0)
	e.HaveSeq, e.SyncSeq = true, 99
	b.stream[e.ID] = true
	b.dirty[e.ID] = true

	// Re-announce key 55 with a new model so replaced == true.
	w := wbuf{}
	w.u32(55)
	w.u8(kindPed)
	w.u16(163)
	w.blob([]byte{pedZombie})
	w.blob(pedBlob(2, 0, 5, 0, 0, 100))
	s.onNew(a, w.b)

	if b.dirty[e.ID] {
		t.Fatal("replaced entity should clear dirty flag on streamed peers")
	}
	if e.HaveSeq {
		t.Fatal("replaced entity should reset HaveSeq")
	}
}

func vehBlobWithTrailer(x, y, z float32, trailerID uint32) []byte {
	b := make([]byte, vehStateMin)
	setBlobPos(b, x, y, z)
	if trailerID != 0 {
		b[vehStateFlags] = vehFlagTrailer
		w := wbuf{b: b}
		w.u32(trailerID)
		return w.b
	}
	return b
}

func TestHandOffMarginAndTrailerStreaming(t *testing.T) {
	cfg := loadConfig("server.json")
	cfg.Stream = 250
	s := newServer(cfg, t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, X: 280, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	g := &player{ID: 2, Key: "g", Nick: "Guest", Ready: true, X: 0, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[g.Key], s.byID[g.ID] = g, g

	trailer, _ := s.world.register(a.ID, 200, kindVeh, 435, []byte{0, 0}, vehBlobWithTrailer(280, 0, 5, 0), 0)
	cab, _ := s.world.register(a.ID, 201, kindVeh, 515, []byte{0, 0}, vehBlobWithTrailer(280, 0, 5, trailer.ID), 0)
	if cab.Trailer != trailer.ID {
		t.Fatalf("cab.Trailer = %d, want %d", cab.Trailer, trailer.ID)
	}

	// Cab with attached trailer and the trailer itself both stream consistently at 280m.
	a.Car = cab.ID
	if !s.wants(g, cab, false) {
		t.Fatal("cab at 280m should stream with +50m margin")
	}
	g.stream[cab.ID] = true
	if !s.wants(g, trailer, false) {
		t.Fatal("attached trailer at 280m should stream consistently with its cab")
	}

	// handOff must succeed at 280m (within Stream+50 = 300m).
	g.stream[trailer.ID] = true
	if !s.handOff(trailer) || trailer.Owner != g.ID {
		t.Fatalf("expected trailer handoff at 280m within Stream+50, owner=%d", trailer.Owner)
	}
	// Beyond Stream+50 (310m), non-occupied vehicle should not hand off.
	farCar, _ := s.world.register(a.ID, 202, kindVeh, 405, []byte{0, 0}, posBlob(310, 0, 5), 0)
	g.stream[farCar.ID] = true
	if s.handOff(farCar) {
		t.Fatal("vehicle at 310m (> Stream+50) should not hand off")
	}
}

func TestTeleportImmediateRefreshStreams(t *testing.T) {
	cfg := loadConfig("server.json")
	cfg.Stream = 250
	s := newServer(cfg, t.TempDir())
	s.now = 1000
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, X: 0, Y: 0, Z: 5, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	g := &player{ID: 2, Key: "g", Nick: "Guest", Ready: true, X: 0, Y: 0, Z: 5, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[g.Key], s.byID[g.ID] = g, g
	gPed, _ := s.world.register(g.ID, 0, kindPed, 7, []byte{0, 1}, pedBlob(0, 0, 5, 0, 0, 100), 1000)

	nearEnt, _ := s.world.register(a.ID, 100, kindVeh, 405, []byte{0, 0}, posBlob(10, 0, 5), 1000)
	farEnt, _ := s.world.register(a.ID, 101, kindVeh, 411, []byte{0, 0}, posBlob(1000, 0, 5), 1000)
	s.refreshStreams(g)
	if !g.stream[nearEnt.ID] || g.stream[farEnt.ID] {
		t.Fatalf("initial stream wrong: near=%v far=%v", g.stream[nearEnt.ID], g.stream[farEnt.ID])
	}

	mkSync := func(at uint32, x, y, z float32) []byte {
		w := wbuf{}
		w.u32(at)
		w.u8(1)
		w.u32(gPed.ID)
		w.blob(pedBlob(x, y, z, 0, 0, 100))
		return w.b
	}

	// Small move (< 50m) should not trigger immediate refreshStreams.
	s.onSync(g, 1, mkSync(1010, 20, 0, 5))
	if !g.stream[nearEnt.ID] || g.stream[farEnt.ID] {
		t.Fatalf("small move unexpectedly changed streams: near=%v far=%v", g.stream[nearEnt.ID], g.stream[farEnt.ID])
	}

	// >50m jump in onSync must immediately refresh streams without waiting for tick.
	s.onSync(g, 2, mkSync(1020, 1000, 0, 5))
	if g.stream[nearEnt.ID] || !g.stream[farEnt.ID] {
		t.Fatalf("teleport jump did not immediately refresh streams: near=%v far=%v", g.stream[nearEnt.ID], g.stream[farEnt.ID])
	}

	// /tp back to Player1 (at 0, 0, 5) keeps player coords and streams immediately consistent.
	a.X, a.Y, a.Z = -1.5, 0, 5
	s.cmdTp(g, []string{"/tp", "Player1"})
	if g.X != 0 || g.Y != 0 || g.Z != 5 {
		t.Fatalf("/tp did not update coords: (%.1f, %.1f, %.1f)", g.X, g.Y, g.Z)
	}
	if !g.stream[nearEnt.ID] || g.stream[farEnt.ID] {
		t.Fatalf("/tp did not refresh streams: near=%v far=%v", g.stream[nearEnt.ID], g.stream[farEnt.ID])
	}
	// Input keeps flowing from the old street until SPAWN reaches GTA.
	s.now = 1400
	s.onSync(g, 3, mkSync(1350, 1002, 0, 5))
	if g.X != 0 || !g.stream[nearEnt.ID] || g.stream[farEnt.ID] {
		t.Fatal("late pre-teleport state removed the new crowd")
	}
	s.now = 1900
	s.onSync(g, 5, mkSync(1800, 2, 0, 5))
	s.onSync(g, 4, mkSync(1650, 1003, 0, 5))
	if g.X != 2 || g.tpUntil != 0 || !g.stream[nearEnt.ID] || g.stream[farEnt.ID] {
		t.Fatal("destination was not confirmed or an older sample won")
	}
	s.teleportPlayer(g, 1000, 0, 5, 0)
	s.now += 2600
	s.onSync(g, 6, mkSync(uint32(s.now), 3, 0, 5))
	if g.X != 3 || g.tpUntil != 0 || !g.stream[nearEnt.ID] || g.stream[farEnt.ID] {
		t.Fatal("failed teleport left a player stuck at the destination")
	}
}

func TestPedInVehicleStreamingConsistency(t *testing.T) {
	cfg := loadConfig("server.json")
	cfg.Stream = 250
	s := newServer(cfg, t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, X: 280, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	g := &player{ID: 2, Key: "g", Nick: "Guest", Ready: true, X: 0, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[g.Key], s.byID[g.ID] = g, g

	car, _ := s.world.register(a.ID, 100, kindVeh, 405, []byte{0, 0}, posBlob(280, 0, 5), 0)
	npc, _ := s.world.register(a.ID, 101, kindPed, 162, []byte{pedSquad, 0}, pedBlob(280, 0, 5, car.ID, 1, 100), 0)
	if npc.Car != car.ID {
		t.Fatalf("npc.Car = %d, want %d", npc.Car, car.ID)
	}

	// Unoccupied car at 280m does not stream, so neither does npc.
	if s.wants(g, npc, false) {
		t.Fatal("npc in unstreamed non-margin car at 280m should not stream")
	}

	// Player enters car: both car and npc inside it get the +50m margin.
	a.Car = car.ID
	if !s.wants(g, car, false) || !s.wants(g, npc, false) {
		t.Fatalf("expected car and npc passenger to stream at 280m: car=%v npc=%v", s.wants(g, car, false), s.wants(g, npc, false))
	}

	// Even without a player inside, if g already has car streamed, npc gets +50m margin.
	a.Car = 0
	g.stream[car.ID] = true
	if !s.wants(g, npc, false) {
		t.Fatal("npc inside already-streamed car at 280m should stream with +50m margin")
	}

	// When npc exits the car, npc.Car resets to 0 and margin no longer applies.
	s.world.setState(npc, pedBlob(280, 0, 5, 0, 0, 100), 10)
	if npc.Car != 0 || s.wants(g, npc, false) {
		t.Fatalf("on-foot npc at 280m should not have margin: car=%d wants=%v", npc.Car, s.wants(g, npc, false))
	}
}

func TestCarLockAndCarFlagsAlwaysReachOwner(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	// Owner a is 400m away from the car event (outside 350m).
	a := &player{ID: 1, Key: "a", Nick: "Owner", Ready: true, X: 900, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	b := &player{ID: 2, Key: "b", Nick: "Actor", Ready: true, X: 500, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	near := &player{ID: 3, Key: "c", Nick: "Near", Ready: true, X: 600, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	far := &player{ID: 4, Key: "d", Nick: "Far", Ready: true, X: 2000, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	for _, p := range []*player{a, b, near, far} {
		s.players[p.Key], s.byID[p.ID] = p, p
	}
	car, _ := s.world.register(a.ID, 100, kindVeh, 405, []byte{0, 0}, posBlob(500, 0, 5), 0)

	mkCarEv := func(typ byte, val byte) []byte {
		w := wbuf{}
		w.u8(typ)
		w.f32(500)
		w.f32(0)
		w.f32(5)
		w.u32(car.ID)
		w.u8(val)
		return w.b
	}

	s.onEvent(b, mkCarEv(evCarLock, 2))
	s.onEvent(b, mkCarEv(evCarFlags, 1))

	if len(a.S.pending) != 2 {
		t.Fatalf("vehicle owner at 400m got %d reliable events, want 2 (EV_CARLOCK + EV_CARFLAGS)", len(a.S.pending))
	}
	if len(near.S.pending) != 2 {
		t.Fatalf("nearby player got %d reliable events, want 2", len(near.S.pending))
	}
	if len(far.S.pending) != 0 {
		t.Fatalf("distant non-owner got %d events, want 0", len(far.S.pending))
	}

	// EV_EXPLOSION and EV_THROW reach nearby players reliably and skip distant ones.
	exp := wbuf{}
	exp.u8(evExplosion)
	exp.f32(500)
	exp.f32(0)
	exp.f32(5)
	exp.u8(7)
	s.onEvent(b, exp.b)

	thr := wbuf{}
	thr.u8(evThrow)
	thr.f32(500)
	thr.f32(0)
	thr.f32(5)
	thr.u32(uint32(b.ID))
	thr.u8(16)
	thr.f32(1)
	thr.f32(2)
	thr.f32(3)
	s.onEvent(b, thr.b)

	if len(near.S.pending) != 4 {
		t.Fatalf("nearby player got %d reliable events after explosion+throw, want 4", len(near.S.pending))
	}
	if len(far.S.pending) != 0 {
		t.Fatalf("distant player got %d events after explosion+throw, want 0", len(far.S.pending))
	}
}

func TestDrivenVehicleNotMatchedAsTwin(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Driver", Ready: true, X: 100, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	b := &player{ID: 2, Key: "b", Nick: "Near", Ready: true, X: 102, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	c := &player{ID: 3, Key: "c", Nick: "Third", Ready: true, X: 103, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	for _, p := range []*player{a, b, c} {
		s.players[p.Key], s.byID[p.ID] = p, p
	}

	car, _ := s.world.register(a.ID, 50, kindVeh, 411, []byte{0, 0}, posBlob(100, 100, 10), 0)
	car.Anchor = 1
	a.Car, a.Seat = car.ID, 0

	// b announces a parked car of the same model at the same spot while a is driving car.
	mkNew := func(key uint32, x, y, z float32) []byte {
		w := wbuf{}
		w.u32(key)
		w.u8(kindVeh)
		w.u16(411)
		w.blob([]byte{0, 0})
		w.blob(posBlob(x, y, z))
		w.u32(1) // anchor
		return w.b
	}
	s.onNew(b, mkNew(60, 102, 100, 10))
	if _, twinned := car.Twins[b.ID]; twinned {
		t.Fatal("driven vehicle must NOT swallow newly spawned parked car as twin")
	}
	if _, ok := s.world.byKey[ownerKey(b.ID, 60)]; !ok {
		t.Fatal("parked car should be registered as its own entity when nearby match is driven")
	}

	// Once a exits the car, c's parked car at the same spot can match as a twin.
	a.Car = 0
	s.world.remove(s.world.byKey[ownerKey(b.ID, 60)])
	s.onNew(c, mkNew(70, 102, 100, 10))
	if car.Twins[c.ID] != 70 {
		t.Fatalf("empty anchored car should match twin: twins=%v", car.Twins)
	}
}

func TestOnClaimRejectsDriverAndResetsSeq(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Driver", Ready: true, X: 100, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	b := &player{ID: 2, Key: "b", Nick: "Claimer", Ready: true, X: 110, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[b.Key], s.byID[b.ID] = b, b

	car, _ := s.world.register(a.ID, 50, kindVeh, 411, []byte{0, 0}, posBlob(100, 100, 10), 0)
	car.HaveSeq, car.SyncSeq = true, 42
	a.Car, a.Seat = car.ID, 0
	b.stream[car.ID] = true

	claim := wbuf{}
	claim.u32(car.ID)
	claim.u32(900)
	s.onClaim(b, claim.b)
	if car.Owner != a.ID {
		t.Fatalf("claim should be rejected while driver is in seat 0, owner=%d", car.Owner)
	}

	a.Car = 0
	s.onClaim(b, claim.b)
	if car.Owner != b.ID {
		t.Fatalf("claim should succeed once driver leaves seat 0, owner=%d", car.Owner)
	}
	if car.HaveSeq {
		t.Fatal("transfer must reset HaveSeq")
	}
}

func TestFlushSyncAntiStarvation(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	p := &player{ID: 1, Key: "a", Nick: "Viewer", Ready: true, X: 0, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	other := &player{ID: 2, Key: "b", Nick: "Other", Ready: true, X: 200, Y: 0, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[p.Key], s.byID[p.ID] = p, p
	s.players[other.Key], s.byID[other.ID] = other, other

	otherPed, _ := s.world.register(other.ID, 0, kindPed, 7, []byte{0, 1}, pedBlob(200, 0, 5, 0, 0, 100), 1000)
	occCar, _ := s.world.register(other.ID, 50, kindVeh, 411, []byte{0, 0}, make([]byte, vehStateMin), 1000)
	setBlobPos(occCar.State, 200, 0, 5)
	occCar.X, occCar.Y, occCar.Z = 200, 0, 5
	other.Car, other.Seat = occCar.ID, 0

	// 400 zombies with 40-byte state blobs (~25 per packet -> ~200 per 8-packet tick).
	const horde = 400
	zombies := make([]uint32, horde)
	for i := 0; i < horde; i++ {
		blob := make([]byte, 40)
		setBlobPos(blob, float32(10+i), 0, 5)
		z, _ := s.world.register(other.ID, uint32(1000+i), kindPed, 162, []byte{pedZombie}, blob, 1000)
		zombies[i] = z.ID
		p.stream[z.ID] = true
	}
	p.stream[otherPed.ID] = true
	p.stream[occCar.ID] = true

	markAllDirty := func() {
		p.dirty[otherPed.ID] = true
		p.dirty[occCar.ID] = true
		for _, id := range zombies {
			p.dirty[id] = true
		}
	}

	// Over 3 ticks, every zombie must be sent at least once, while player and
	// player-occupied vehicle are sent on every single tick.
	for tick := 0; tick < 3; tick++ {
		s.now = int64(1000 + tick*33)
		markAllDirty()
		s.flushSync(p)
		if p.lastSent[otherPed.ID] != s.now {
			t.Fatalf("tick %d: player entity was not prioritized", tick)
		}
		if p.lastSent[occCar.ID] != s.now {
			t.Fatalf("tick %d: player-occupied vehicle was not prioritized", tick)
		}
	}
	for i, id := range zombies {
		if _, ok := p.lastSent[id]; !ok {
			t.Fatalf("zombie %d (id=%d) starved across 3 ticks", i, id)
		}
	}

	// After >150ms, the earliest-sent zombies become stale and must be promoted
	// ahead of the closest zombies that were sent more recently.
	farthest := zombies[horde-1]
	p.lastSent[farthest] = s.now - syncStaleMs - 10
	s.now += 33
	markAllDirty()
	s.flushSync(p)
	if p.lastSent[farthest] != s.now {
		t.Fatalf("stale farthest zombie was not promoted ahead of recently-sent near zombies")
	}
}

func TestEvDeathClearsOccupiedState(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Driver", Ready: true, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	car, _ := s.world.register(a.ID, 50, kindVeh, 411, []byte{0, 0}, posBlob(0, 0, 5), 0)
	a.Car, a.Seat, a.Dead = car.ID, 0, false

	if !s.vehHasPlayer(car.ID) || s.occupant(car.ID) != a {
		t.Fatal("precondition: driver should occupy car")
	}

	w := wbuf{}
	w.u8(evDeath)
	w.u32(0)
	w.u8(54)
	s.onEvent(a, w.b)

	if !a.Dead || a.Car != 0 || a.Seat != 255 {
		t.Fatalf("evDeath did not immediately clear state: Dead=%v Car=%d Seat=%d", a.Dead, a.Car, a.Seat)
	}
	if s.vehHasPlayer(car.ID) || s.occupant(car.ID) != nil {
		t.Fatal("dead player should no longer be reported as vehicle occupant")
	}
}

func TestHelloRapidReconnectReplacesGhost(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	hello := func(nick string) []byte {
		w := wbuf{}
		w.str(nick, maxName)
		w.u16(protoVersion)
		return w.b
	}

	addr1 := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40001}
	addr2 := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40002}
	addr3 := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40003}

	s.now = 1000
	s.onHello(addr1, header{Type: msgHello, Seq: 1}, hello("Player1"))
	orig := s.players[addr1.String()]
	if orig == nil || orig.Nick != "Player1" {
		t.Fatalf("initial connect failed: %+v", orig)
	}

	// Active session (Heard 500ms ago <= 1000ms) must NOT be dropped.
	s.now = 1500
	s.onHello(addr2, header{Type: msgHello, Seq: 1}, hello("Player1"))
	if s.players[addr1.String()] != orig {
		t.Fatal("active session was prematurely dropped on same-IP hello")
	}
	if second := s.players[addr2.String()]; second == nil || second.Nick != "Player12" {
		t.Fatalf("expected second active client to get unique nick Player12, got %+v", second)
	}

	// Rapid reconnect after >1000ms silence from a new port drops the old ghost.
	s.now = 2200
	s.onHello(addr3, header{Type: msgHello, Seq: 1}, hello("Player1"))
	if s.players[addr1.String()] != nil {
		t.Fatal("silent ghost session should have been dropped after >1000ms")
	}
	if third := s.players[addr3.String()]; third == nil || third.Nick != "Player1" {
		t.Fatalf("reconnecting client should reclaim nick Player1, got %+v", third)
	}
}

func TestRefreshStreamsSendsVehiclesBeforeOccupants(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Player1", Ready: true, X: 100, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	b := &player{ID: 2, Key: "b", Nick: "Guest", Ready: true, X: 105, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[b.Key], s.byID[b.ID] = b, b

	// Register a mix of vehicles, occupants, pickups, and objects.
	car1, _ := s.world.register(a.ID, 10, kindVeh, 411, []byte{0, 0}, posBlob(100, 100, 10), 0)
	car2, _ := s.world.register(a.ID, 11, kindVeh, 405, []byte{0, 0}, posBlob(102, 100, 10), 0)
	driver, _ := s.world.register(a.ID, 0, kindPed, 7, []byte{0, 1}, pedBlob(100, 100, 10, car1.ID, 0, 100), 0)
	npc, _ := s.world.register(a.ID, 12, kindPed, 162, []byte{pedZombie}, pedBlob(102, 100, 10, car2.ID, 1, 100), 0)
	loot, _ := s.world.register(a.ID, 13, kindPickup, 1240, []byte{0}, posBlob(103, 100, 10), 0)
	obj, _ := s.world.register(a.ID, 14, kindObject, 1225, []byte{0}, posBlob(104, 100, 10), 0)

	s.refreshStreams(b)

	const wantTotal = 6
	if int(b.S.outR) != wantTotal {
		t.Fatalf("expected %d msgNew packets, got %d", wantTotal, b.S.outR)
	}
	seenNonVeh := false
	seenIDs := map[uint32]bool{}
	for r := uint16(0); r < b.S.outR; r++ {
		m := b.S.pending[r]
		if m == nil || m.typ != msgNew {
			t.Fatalf("pending[%d]: unexpected message %+v", r, m)
		}
		id, _, kind, _ := readNew(m.body[2:])
		seenIDs[id] = true
		if kind == kindVeh {
			if seenNonVeh {
				t.Fatalf("vehicle id=%d sent at seq %d after a non-vehicle entity", id, r)
			}
		} else {
			seenNonVeh = true
		}
	}
	for _, id := range []uint32{car1.ID, car2.ID, driver.ID, npc.ID, loot.ID, obj.ID} {
		if !seenIDs[id] {
			t.Fatalf("entity %d was not streamed", id)
		}
	}
}

func TestOnHitDropsDeadPed(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	a := &player{ID: 1, Key: "a", Nick: "Owner", Ready: true, X: 100, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	b := &player{ID: 2, Key: "b", Nick: "Shooter", Ready: true, X: 105, Y: 100, S: newSession(), stream: map[uint32]bool{}, dirty: map[uint32]bool{}}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.players[b.Key], s.byID[b.ID] = b, b
	s.world.register(b.ID, 0, kindPed, 7, []byte{0, 1}, pedBlob(105, 100, 10, 0, 0, 100), 0)

	livePed, _ := s.world.register(a.ID, 20, kindPed, 162, []byte{pedZombie}, pedBlob(101, 100, 10, 0, 0, 100), 0)
	deadHP, _ := s.world.register(a.ID, 21, kindPed, 162, []byte{pedZombie}, pedBlob(102, 100, 10, 0, 0, 0), 0)
	deadFlagState := pedBlob(103, 100, 10, 0, 0, 50)
	deadFlagState[pedStateFlags] |= pedFlagDead
	deadFlag, _ := s.world.register(a.ID, 22, kindPed, 162, []byte{pedZombie}, deadFlagState, 0)

	mkHit := func(target uint32) []byte {
		w := wbuf{}
		w.u32(target)
		w.u32(uint32(b.ID))
		w.u8(24)
		w.u16(40)
		w.u8(9)
		w.u8(0)
		return w.b
	}

	s.onHit(b, mkHit(deadHP.ID))
	s.onHit(b, mkHit(deadFlag.ID))
	if len(a.S.pending) != 0 {
		t.Fatalf("expected dead ped hits to be dropped, owner got %d pending messages", len(a.S.pending))
	}

	s.onHit(b, mkHit(livePed.ID))
	if len(a.S.pending) != 1 {
		t.Fatalf("expected live ped hit to be forwarded, owner got %d pending messages", len(a.S.pending))
	}
}

func TestLateJoinerReceivesActiveEvac(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	hello := func(nick string) []byte {
		w := wbuf{}
		w.str(nick, maxName)
		w.u16(protoVersion)
		return w.b
	}
	findEvac := func(p *player) (from uint16, x, y, z float32, rem uint32, found bool) {
		for r := uint16(0); r < p.S.outR; r++ {
			m := p.S.pending[r]
			if m == nil || m.typ != msgEvent {
				continue
			}
			rd := rbuf{b: m.body[2:]}
			f, ok0 := rd.u16()
			typ, ok1 := rd.u8()
			if !ok0 || !ok1 || typ != evEvac {
				continue
			}
			ex, ok2 := rd.f32()
			ey, ok3 := rd.f32()
			ez, ok4 := rd.f32()
			ms, ok5 := rd.u32()
			if !ok2 || !ok3 || !ok4 || !ok5 {
				t.Fatalf("malformed evEvac payload")
			}
			return f, ex, ey, ez, ms - uint32(s.now), true
		}
		return 0, 0, 0, 0, 0, false
	}

	s.now = 10000
	addrA := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 41001}
	s.onHello(addrA, header{Type: msgHello, Seq: 1}, hello("Player1"))
	a := s.players[addrA.String()]
	a.Ready = true

	ev := wbuf{}
	ev.u8(evEvac)
	ev.f32(123.5)
	ev.f32(-456.25)
	ev.f32(18.0)
	ev.u32(90000)
	s.onEvent(a, ev.b)

	// Late joiner arrives 15s later -> gets active evac with 75000ms remaining.
	s.now = 25000
	addrB := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 41002}
	s.onHello(addrB, header{Type: msgHello, Seq: 1}, hello("Late"))
	b := s.players[addrB.String()]
	from, x, y, z, rem, found := findEvac(b)
	if !found {
		t.Fatal("late joiner did not receive active evEvac")
	}
	if from != a.ID || x != 123.5 || y != -456.25 || z != 18.0 || rem != 75000 {
		t.Fatalf("unexpected evEvac: from=%d pos=(%.2f,%.2f,%.2f) rem=%d", from, x, y, z, rem)
	}

	// Expired evac is not sent to a later joiner.
	// The deadline is absolute. After it, allow SALVAT its full
	// boarding grace period before expiring an unreported rescue.
	s.now = s.evacUntil + 60000
	s.tickEvac()
	addrC := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 41003}
	s.onHello(addrC, header{Type: msgHello, Seq: 1}, hello("TooLate"))
	if _, _, _, _, _, found := findEvac(s.players[addrC.String()]); found {
		t.Fatal("expired evac should not be sent to late joiner")
	}

	// evEscaped clears active evac.
	s.now += 1000
	a.X, a.Y, a.Z = 123.5, -456.25, 18
	s.onEvent(a, ev.b)
	s.onEvent(a, []byte{evEscaped})
	if !s.evacActive {
		t.Fatal("escape without boarding accepted")
	}
	s.now = s.evacUntil
	report := boardingEvent(evBoarding, s.evacCall, 511, a.X, a.Y, a.Z)
	s.onEvent(a, report)
	if !s.evacBoarding {
		t.Fatal("valid boarding report rejected")
	}
	report[0] = evEscaped
	s.onEvent(a, report)
	if s.evacActive {
		t.Fatal("evEscaped should clear evacActive")
	}
	addrD := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 41004}
	s.onHello(addrD, header{Type: msgHello, Seq: 1}, hello("AfterEscape"))
	if _, _, _, _, _, found := findEvac(s.players[addrD.String()]); found {
		t.Fatal("evac should not be sent after evEscaped")
	}

	// applyMode clears active evac.
	s.onEvent(a, ev.b)
	if !s.evacActive {
		t.Fatal("precondition: evacActive should be true")
	}
	s.applyMode(s.mode, false)
	if s.evacActive {
		t.Fatal("applyMode should clear evacActive")
	}
}

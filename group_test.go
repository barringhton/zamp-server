package main

import (
	"encoding/binary"
	"testing"
)

func TestGroupInviteAcceptLeave(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	mk := func(id uint16, nick string, x float32) *player {
		p := &player{ID: id, Key: nick, Nick: nick, S: newSession(), Ready: true, X: x, HP: 100}
		s.players[p.Key], s.byID[p.ID] = p, p
		return p
	}
	a, g, far := mk(1, "Player1", 0), mk(2, "Guest", 5), mk(3, "Far", 500)

	s.command(a, "/invite")
	if g.InvitedBy != a.ID || far.InvitedBy != 0 {
		t.Fatalf("/invite without id should pick the nearest: guest %d far %d", g.InvitedBy, far.InvitedBy)
	}
	s.command(g, "/accept")
	if a.Group == 0 || g.Group != a.Group {
		t.Fatalf("groups after accept: %d %d", a.Group, g.Group)
	}
	pl := s.groupPayload(a)
	if pl[0] != 1 || binary.LittleEndian.Uint16(pl[1:]) != g.ID {
		t.Fatalf("Player1's group payload %v", pl)
	}

	s.command(a, "/invite Far")
	s.command(far, "/accept")
	if far.Group != a.Group || s.groupPayload(far)[0] != 2 {
		t.Fatalf("third member: group %d payload %v", far.Group, s.groupPayload(far))
	}

	s.command(a, "/leave")
	if a.Group != 0 || g.Group == 0 || g.Group != far.Group {
		t.Fatalf("after leave: %d %d %d", a.Group, g.Group, far.Group)
	}
	s.drop(far, "test")
	if g.Group != 0 {
		t.Fatalf("a group of one should dissolve, guest still in %d", g.Group)
	}

	s.command(g, "/invite 1")
	s.now += inviteMs + 1
	s.command(a, "/accept")
	if a.Group != 0 {
		t.Fatal("an expired invitation was accepted")
	}

	// A new group never reuses the id of one that still has members.
	s.command(a, "/invite 2")
	s.command(g, "/accept")
	old := a.Group
	c := mk(4, "Cop", 1)
	s.command(a, "/invite 4")
	s.command(c, "/accept")
	s.command(a, "/leave")
	s.command(a, "/invite 2")
	if a.Group != 0 {
		t.Fatal("inviting must not put the inviter in a group yet")
	}
	d := mk(5, "Dan", 2)
	s.command(a, "/invite 5")
	s.command(d, "/accept")
	if a.Group == old || a.Group != d.Group {
		t.Fatalf("new group %d, old %d, dan %d", a.Group, old, d.Group)
	}
}

func TestGroupThreeMemberSyncAndDropClearsInvite(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	mk := func(id uint16, nick string) *player {
		p := &player{ID: id, Key: nick, Nick: nick, S: newSession(), Ready: true, HP: 100}
		s.players[p.Key], s.byID[p.ID] = p, p
		return p
	}
	a, b, c := mk(1, "Player1"), mk(2, "Bob"), mk(3, "Carl")

	s.command(a, "/invite 2")
	s.command(b, "/accept")
	beforeAccept := len(b.S.pending)
	s.command(a, "/invite 3")
	s.command(c, "/accept")
	// Bob (existing 2nd member) must get an immediate reliable msgGroup update when Carl joins.
	if len(b.S.pending) <= beforeAccept+1 {
		t.Fatalf("expected immediate reliable group update for existing member Bob")
	}

	beforeLeave := len(b.S.pending)
	s.command(c, "/leave")
	// Bob and Player1 still form a 2-person group and must immediately get reliable msgGroup.
	if len(b.S.pending) <= beforeLeave+1 {
		t.Fatalf("expected immediate reliable group update for remaining member Bob on leave")
	}

	// Dropping an inviter must clear pending InvitedBy on other players.
	s.command(b, "/invite 3")
	if c.InvitedBy != b.ID {
		t.Fatalf("expected Carl InvitedBy=%d, got %d", b.ID, c.InvitedBy)
	}
	s.drop(b, "test")
	if c.InvitedBy != 0 {
		t.Fatalf("dropping inviter must clear Carl.InvitedBy, got %d", c.InvitedBy)
	}
}

func TestGroupSquadSync(t *testing.T) {
	s := startTestServer(t)
	a := dialBot(t, s, "Player1")
	b := dialBot(t, s, "Guest")
	a.announce(0, kindPed, 7, pedBlob(100, 100, 10, 0, 0, 100))
	b.announce(0, kindPed, 7, pedBlob(105, 100, 10, 0, 0, 100))

	// Player1 reports 2 NPC squadmates via STATUS (exact HUD_SYS GXT keys).
	sw := wbuf{}
	sw.u16(95)
	sw.u8(3)
	sw.u8(2)
	sw.str("N_176", 8)
	sw.u16(88)
	sw.u8(3)
	sw.str("N_285", 8)
	sw.u16(145)
	sw.u8(4)
	a.unrel(msgStatus, sw.b)

	// Form group: Player1 invites Guest, Guest accepts -> Guest gets GROUP with Player1's 2 squadmates.
	w := wbuf{}
	w.str16("/invite")
	a.rel(msgChat, w.b)
	w = wbuf{}
	w.str16("/accept")
	b.rel(msgChat, w.b)

	gr := rbuf{b: b.wait(msgGroup)}
	cnt, _ := gr.u8()
	if cnt != 1 {
		t.Fatalf("group count=%d, want 1", cnt)
	}
	// Skip member 1 fixed fields: u16 id + 3*f32 + u16 hp + u8 flags + u8 ar + u16 pct + u8 tier = 21 bytes
	gr.u16()
	gr.f32()
	gr.f32()
	gr.f32()
	gr.u16()
	gr.u8()
	gr.u8()
	gr.u16()
	gr.u8()
	sn, ok := gr.u8()
	if !ok || sn != 2 {
		t.Fatalf("squad count=%d ok=%v, want 2", sn, ok)
	}
	k1, _ := gr.str(8)
	p1, _ := gr.u16()
	t1, _ := gr.u8()
	k2, _ := gr.str(8)
	p2, _ := gr.u16()
	t2, _ := gr.u8()
	if k1 != "N_176" || p1 != 88 || t1 != 3 || k2 != "N_285" || p2 != 145 || t2 != 4 {
		t.Fatalf("got squad (%s,%d,%d) (%s,%d,%d)", k1, p1, t1, k2, p2, t2)
	}
}

func TestGroupPersistsAcrossDeathAndRelaunch(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	mk := func(id uint16, nick string, x float32) *player {
		p := &player{ID: id, Key: nick, Nick: nick, S: newSession(), Ready: true, X: x, HP: 100}
		s.players[p.Key], s.byID[p.ID] = p, p
		return p
	}
	a, b := mk(1, "Player1", 10), mk(2, "Guest", 12)
	s.command(a, "/invite")
	s.command(b, "/accept")
	gBefore := a.Group
	if gBefore == 0 || b.Group != gBefore {
		t.Fatalf("group not created: a=%d b=%d", a.Group, b.Group)
	}

	// Death must keep both players in the group.
	dw := wbuf{}
	dw.u8(evDeath)
	dw.u32(0)
	dw.u8(51)
	s.onEvent(b, dw.b)
	if a.Group != gBefore || b.Group != gBefore {
		t.Fatalf("group lost on death: a=%d b=%d", a.Group, b.Group)
	}

	// Both disconnect (/mode relaunch) and reconnect -> group restored automatically!
	s.drop(b, "вышел")
	s.drop(a, "вышел")
	a2 := mk(1, "Player1", 10)
	s.restoreGroup(a2)
	b2 := mk(2, "Guest", 12)
	s.restoreGroup(b2)
	if a2.Group != gBefore || b2.Group != gBefore {
		t.Fatalf("group not restored after relaunch: a=%d b=%d want %d", a2.Group, b2.Group, gBefore)
	}

	// Explicit /leave removes permanently (does not restore on reconnect).
	s.command(b2, "/leave")
	if a2.Group != 0 || b2.Group != 0 {
		t.Fatalf("group did not dissolve on /leave: a=%d b=%d", a2.Group, b2.Group)
	}
	s.drop(b2, "вышел")
	b3 := mk(2, "Guest", 12)
	s.restoreGroup(b3)
	if b3.Group != 0 {
		t.Fatalf("group restored after explicit /leave: %d", b3.Group)
	}
}

func TestMatchHostMigratesOnDeathAndResetsOnTeamWipe(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.applyMode("hold", false)
	s.holdLoc = 2
	mk := func(id uint16, nick string) *player {
		p := &player{ID: id, Key: nick, Nick: nick, S: newSession(), Ready: true, HP: 100}
		s.players[p.Key], s.byID[p.ID] = p, p
		return p
	}
	a, b := mk(1, "Player1"), mk(2, "Guest")
	s.host = a.ID

	mw := wbuf{}
	mw.u8(matchHold)
	mw.u8(1)
	mw.u32(3)
	mw.u32(2)
	mw.f32(100)
	mw.f32(200)
	mw.f32(10)
	mw.u32(60000)
	mw.u32(0)
	mw.u32(0)
	s.onMatch(a, mw.b)
	if !s.match.Active || s.match.Round != 3 {
		t.Fatalf("match not active: %+v", s.match)
	}

	// Host A dies while B is alive & active -> host migrates to B, match stays active!
	dw := wbuf{}
	dw.u8(evDeath)
	dw.u32(0)
	dw.u8(0)
	s.onEvent(a, dw.b)
	if s.host != b.ID || !s.match.Active {
		t.Fatalf("after host death with alive teammate: host=%d (want %d) active=%v", s.host, b.ID, s.match.Active)
	}

	// Now B also dies (team wipe, or only AFK players left) -> match resets!
	s.onEvent(b, dw.b)
	if s.match.Active {
		t.Fatalf("expected match reset on team wipe, still active")
	}
}

func TestMatchRejectsWaveRegression(t *testing.T) {
	s := newServer(loadConfig("server.json"), t.TempDir())
	s.applyMode("hold", false)
	s.holdLoc = 2
	a := &player{ID: 1, Key: "A", Nick: "Player1", S: newSession(), Ready: true, HP: 100}
	s.players[a.Key], s.byID[a.ID] = a, a
	s.host = a.ID

	sendWave := func(phase byte, round uint32) {
		mw := wbuf{}
		mw.u8(matchHold)
		mw.u8(phase)
		mw.u32(round)
		mw.u32(2)
		mw.f32(100)
		mw.f32(200)
		mw.f32(10)
		mw.u32(60000)
		mw.u32(0)
		mw.u32(0)
		s.onMatch(a, mw.b)
	}
	sendWave(1, 2)
	if s.match.Round != 2 || s.match.Phase != 1 {
		t.Fatalf("want wave 2 phase 1, got %+v", s.match)
	}
	// Regressing back to wave 1 or wave 2 prep must be rejected by server!
	sendWave(0, 1)
	if s.match.Round != 2 || s.match.Phase != 1 {
		t.Fatalf("server allowed regression to wave 1: %+v", s.match)
	}
	sendWave(0, 2)
	if s.match.Round != 2 || s.match.Phase != 1 {
		t.Fatalf("server allowed phase regression on wave 2: %+v", s.match)
	}
	// Advancing to wave 3 succeeds.
	sendWave(1, 3)
	if s.match.Round != 3 {
		t.Fatalf("want wave 3, got %+v", s.match)
	}
}

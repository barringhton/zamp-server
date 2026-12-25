package main

import (
	"encoding/binary"
	"strings"
)

// Infected, confirmed armed attackers and active companions can fight
// while its SCM thread is suspended. Only the original game owns that
// thread. The peer runs a GTA combat task on its existing copy temporarily.
type pausedScript struct {
	home        *player
	key, anchor uint32
}

func (e *entity) clearScript() {
	if h := e.script; h != nil {
		if h.home.lent[h.key] == e {
			delete(h.home.lent, h.key)
		}
		e.script = nil
	}
}

// Store only the actor represented by this native party slot. A pause can
// end in a disconnect without another snapshot from the original client.
func (e *entity) rememberCompanion(p *player) {
	if !e.squadMember() || !p.profile.HasParty || len(e.Spawn) < 7 || e.Spawn[5] != 1 {
		return
	}
	i := int(e.Spawn[6]) - 1
	v := &p.profile.Party
	if i < 0 || i >= len(v.Crew) || v.Members&(1<<i) == 0 {
		return
	}
	m := &v.Crew[i]
	hp, ar, ok := pedHealth(e.State)
	// The client may have restored this slot with the stock temporary
	// ped. Match the original model too, never just the placeholder.
	temporary := e.Model == 7 && len(e.Spawn) == 9 && binary.LittleEndian.Uint16(e.Spawn[7:]) == m.Model
	if !ok || m.Model != e.Model && !temporary {
		return
	}
	if hp == 0 {
		v.Members &^= 1 << i
		*m = companion{}
		return
	}
	m.HP, m.Armour = float32(hp), float32(ar)
	if e.Car != 0 {
		return
	}
	pos := savedPlace{X: e.X, Y: e.Y, Z: e.Z, Heading: m.Place.Heading}
	if pos.valid() && dist2(pos.X, pos.Y, m.Place.X, m.Place.Y) < 150*150 {
		m.Place, m.At = pos, savedSeat{}
	}
	if len(e.State) >= 32 {
		w, ammo := e.State[29], uint32(binary.LittleEndian.Uint16(e.State[30:]))
		for j := range m.Guns {
			g := &m.Guns[j]
			if w != 0 && g.ID == w && ammo < g.Ammo && g.Ammo <= 65535 {
				g.Ammo = ammo
				if uint32(g.Clip) > ammo {
					g.Clip = uint16(ammo)
				}
			}
		}
	}
}

// A borrowed private guard must leave with the original squad. Its current
// simulator is not a spectator and will not receive a normal stream-out.
func (s *server) retireGuard(e *entity) {
	if q := s.byID[e.Owner]; q != nil {
		s.sendDel(q, []uint32{e.ID})
	}
	s.world.remove(e.ID)
	s.unstream([]uint32{e.ID})
}

func (s *server) forgetScripts(p *player) {
	for _, e := range p.lent {
		if e.squadMember() {
			e.rememberCompanion(p)
			s.retireGuard(e)
		} else {
			e.clearScript()
			e.inherited = true
		}
	}
}

func (s *server) resumeScripts(p *player) {
	for _, e := range p.lent {
		s.returnScript(e)
	}
}

func (s *server) lendScript(owner *player, e *entity, load map[uint16]int) bool {
	if !owner.sharedSeats || !owner.AFK || owner.Dead && !s.arenaLife(owner) || e.script != nil || e.Car != 0 ||
		e.adoptionTried != nil || len(e.Twins) > 0 || len(e.Spawn) < 5 || e.Spawn[1] != 0 ||
		len(e.State) <= pedStateMin || e.State[pedStateFlags]&pedFlagDead != 0 {
		return false
	}
	mode, _, _ := strings.Cut(s.mode, "_")
	if mode != "survival" && mode != "escape" && mode != "crazy" && mode != "hold" && mode != "versus" {
		return false
	}
	switch e.Spawn[0] {
	case pedZombie:
		// In wave modes a common infected belongs to the round. In a
		// persistent street retain its original roaming script on return.
		if e.Spawn[4] > 4 || e.Spawn[4] == 0 && (e.inherited || isWaveMode(s.mode)) {
			return false
		}
	case pedSquad, 25, 27, 28, 29:
		if len(e.Spawn) < 6 || e.Spawn[5] != 1 || e.Spawn[4] != 0 {
			return false
		}
	default:
		// No players, passive actors, camp guards or traders.
		return false
	}
	if hp, _, ok := pedHealth(e.State); !ok || hp == 0 {
		return false
	}
	peer := s.actorPeer(e, load, 0, true)
	if peer == nil {
		return false
	}
	load[peer.ID]++
	e.script = &pausedScript{home: owner, key: e.Key, anchor: e.Anchor}
	if owner.lent == nil {
		owner.lent = make(map[uint32]*entity)
	}
	owner.lent[e.Key] = e
	e.Anchor = 0
	s.moveScript(e, peer, 0x7f000000|e.ID, 3)
	return true
}

// Restore the last authoritative pose, not the pre-pause position. The
// previous simulation may still have a few old UDP packets in flight.
func (s *server) returnScript(e *entity) bool {
	h := e.script
	if h == nil {
		return false
	}
	e.clearScript()
	p := h.home
	e.rememberCompanion(p)
	if e.squadMember() && p.profile.HasParty {
		p.queueProfile()
	}
	if s.byID[p.ID] != p || p.Dead && !s.arenaLife(p) || !p.Ready || !p.stream[e.ID] || p.changing || s.world.ents[e.ID] != e {
		return false
	}
	if other := s.world.byKey[ownerKey(p.ID, h.key)]; other != 0 && other != e.ID {
		return false
	}
	s.moveScript(e, p, h.key, 4)
	e.Anchor = h.anchor
	e.awaitingBody = true
	return true
}

func (s *server) moveScript(e *entity, next *player, key uint32, action byte) {
	old := s.byID[e.Owner]
	s.world.transfer(e, next.ID, key)
	delete(next.stream, e.ID)
	delete(next.dirty, e.ID)
	delete(next.lastSent, e.ID)
	if old != nil {
		old.stream[e.ID] = true
		old.needRefresh = true
	}
	w := wbuf{}
	w.u32(e.ID)
	w.u16(next.ID)
	for _, q := range s.players {
		if q == next {
			continue
		}
		if q.stream[e.ID] {
			msg := wbuf{}
			msg.u32(e.ID)
			msg.u16(next.ID)
			if action == 3 && q == old {
				// Retain the real handle until the original mission thread resumes.
				msg.u8(3)
				msg.u8(e.Spawn[4])
				msg.u8(e.Spawn[0])
				msg.blob(e.State)
			}
			s.sendRel(q, msgOwner, msg.b)
			q.dirty[e.ID] = true
		}
	}
	w.u8(action)
	w.u8(e.Spawn[4])
	w.u8(e.Spawn[0])
	w.blob(e.State)
	s.sendRel(next, msgOwner, w.b)
	if action == 4 && old != nil && !old.AFK && !old.Dead && s.wants(old, e, true) {
		// If OWNER arrived before local model streaming completed, the peer
		// refused by sending DEL. Recreate its copy using the original id.
		s.sendRel(old, msgNew, newPayload(e, s.now))
	}
}

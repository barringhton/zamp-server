package main

import (
	"fmt"
	"sort"
	"strings"
)

// Groups of real players, the multiplayer side of Zombie Andreas's squad of
// strangers: members see each other on the radar anywhere on the map (the
// stream only covers what is near) and talk in /g.

const (
	msgMeet        = 40
	inviteMs       = 60000
	inviteRange    = 15
	groupEveryMs   = 500
	groupInCar     = 1
	groupDead      = 2
	groupPersistMs = 180000
)

type savedGroupEntry struct {
	Group uint32
	Until int64
}

type squadEntry struct {
	Key  string
	Pct  uint16
	Tier byte
}

func (s *server) members(g uint32) []*player {
	var out []*player
	if g == 0 {
		return out
	}
	for _, p := range s.players {
		if p.Group == g {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *server) groupSay(g uint32, text string) {
	for _, m := range s.members(g) {
		s.sys(m, tr(m, "[Группа] ", "[Group] ")+text)
	}
}

func (s *server) groupSayL(g uint32, ru, en string) {
	for _, m := range s.members(g) {
		s.sysL(m, "[Группа] "+ru, "[Group] "+en)
	}
}

func (s *server) nearestPlayer(p *player, max float32) *player {
	var best *player
	bestD := max * max
	for _, o := range s.players {
		if o == p || !o.Ready {
			continue
		}
		dx, dy, dz := o.X-p.X, o.Y-p.Y, o.Z-p.Z
		if d := dx*dx + dy*dy + dz*dz; d <= bestD {
			best, bestD = o, d
		}
	}
	return best
}

func (s *server) cmdInvite(p *player, f []string) {
	var t *player
	if len(f) > 1 {
		t = s.findPlayer(f[1])
	} else {
		t = s.nearestPlayer(p, inviteRange)
	}
	switch {
	case t == nil && len(f) > 1:
		s.sysL(p, "Нет такого игрока", "Player not found")
		return
	case t == nil:
		s.sysL(p,
			fmt.Sprintf("Рядом (%d м) никого. /invite id", inviteRange),
			fmt.Sprintf("Nobody nearby (%d m). /invite id", inviteRange),
		)
		return
	case t == p:
		s.sysL(p, "Себя пригласить нельзя", "You cannot invite yourself")
		return
	case p.Group != 0 && t.Group == p.Group:
		s.sysL(p, t.Nick+" уже в группе", t.Nick+" is already in the group")
		return
	}
	t.InvitedBy, t.InviteAt = p.ID, s.now
	s.sysL(t, p.Nick+" зовёт тебя в группу (/accept)", p.Nick+" invites you to a group (/accept)")
	s.sysL(p, "Приглашение отправлено: "+t.Nick, "Invitation sent to: "+t.Nick)
}

func (s *server) cmdAccept(p *player) {
	from := s.byID[p.InvitedBy]
	if from == nil || p.InvitedBy == 0 || s.now-p.InviteAt > inviteMs {
		s.sysL(p, "Приглашений нет", "No pending invitations")
		return
	}
	p.InvitedBy = 0
	if from.Group != 0 && from.Group == p.Group {
		return
	}
	if p.Group != 0 {
		s.leaveGroup(p, "перешёл в другую группу", false)
	}
	if from.Group == 0 {
		s.nextGroup++
		from.Group = s.nextGroup
	}
	p.Group = from.Group
	s.groupSayL(p.Group, p.Nick+" теперь в группе", p.Nick+" joined the group")
	for _, m := range s.members(p.Group) {
		s.sendGroup(m)
	}
}

// leaveGroup takes p out; a group of one is no group. If persist is true
// (disconnect / mode relaunch rather than explicit /leave), remember nick->group
// for groupPersistMs so players stay in their /group across relaunches.
func (s *server) leaveGroup(p *player, why string, persist bool) {
	g := p.Group
	if g == 0 {
		return
	}
	if s.savedGroup == nil {
		s.savedGroup = make(map[string]savedGroupEntry)
	}
	key := strings.ToLower(p.Nick)
	if persist {
		s.savedGroup[key] = savedGroupEntry{Group: g, Until: s.now + groupPersistMs}
	} else {
		delete(s.savedGroup, key)
	}
	p.Group = 0
	if s.players[p.Key] == p {
		s.sendGroup(p)
	}
	rest := s.members(g)
	whyEn := why
	switch why {
	case "вышел из группы":
		whyEn = "left the group"
	case "вышел из игры":
		whyEn = "left the game"
	case "перешёл в другую группу":
		whyEn = "switched to another group"
	}
	if !persist {
		s.groupSayL(g, p.Nick+" "+why, p.Nick+" "+whyEn)
	}
	if len(rest) == 1 {
		if persist {
			s.savedGroup[strings.ToLower(rest[0].Nick)] = savedGroupEntry{Group: g, Until: s.now + groupPersistMs}
		} else {
			delete(s.savedGroup, strings.ToLower(rest[0].Nick))
		}
		rest[0].Group = 0
		if !persist {
			s.sysL(rest[0], "[Группа] Группа распущена.", "[Group] Disbanded.")
		}
		s.sendGroup(rest[0])
	} else {
		for _, m := range rest {
			s.sendGroup(m)
		}
	}
}

func (s *server) restoreGroup(p *player) {
	if p.Group != 0 || s.savedGroup == nil {
		return
	}
	key := strings.ToLower(p.Nick)
	ent, ok := s.savedGroup[key]
	if !ok {
		return
	}
	delete(s.savedGroup, key)
	if s.now > ent.Until || ent.Group == 0 {
		return
	}
	// Restore if another member is already online in this group, OR online & saved for it.
	var mates []*player
	for _, o := range s.players {
		if o == p {
			continue
		}
		if o.Group == ent.Group {
			mates = append(mates, o)
		} else if o.Group == 0 {
			okKey := strings.ToLower(o.Nick)
			if se, ok2 := s.savedGroup[okKey]; ok2 && se.Group == ent.Group && s.now <= se.Until {
				delete(s.savedGroup, okKey)
				o.Group = ent.Group
				mates = append(mates, o)
			}
		}
	}
	if len(mates) == 0 {
		// Another saved teammate may still be reconnecting (e.g. /mode relaunch); keep saved.
		for k, o := range s.savedGroup {
			if k != key && o.Group == ent.Group && s.now <= o.Until {
				s.savedGroup[key] = ent
				return
			}
		}
		return
	}
	p.Group = ent.Group
	s.groupSayL(p.Group, p.Nick+" вернулся в группу.", p.Nick+" rejoined the group.")
	for _, m := range s.members(p.Group) {
		s.sendGroup(m)
	}
}

func (s *server) cmdGroup(p *player) {
	ms := s.members(p.Group)
	if len(ms) == 0 {
		s.sysL(p,
			"Ты не в группе. /invite [id] - позвать, /accept - принять",
			"You are not in a group. /invite [id] to invite, /accept to join",
		)
		return
	}
	names := make([]string, 0, len(ms))
	for _, m := range ms {
		names = append(names, fmt.Sprintf("%s (%d)", m.Nick, m.ID))
	}
	s.sysL(p,
		"Группа: "+strings.Join(names, ", ")+". /g - чат группы, /leave - выйти",
		"Group: "+strings.Join(names, ", ")+". /g - group chat, /leave - leave",
	)
}

func (s *server) cmdGroupChat(p *player, text string) {
	if p.Group == 0 {
		s.sysL(p, "Ты не в группе", "You are not in a group")
		return
	}
	if text = cleanText(text, maxChat); text != "" {
		s.groupSay(p.Group, p.Nick+": "+text)
	}
}

// F_NAME1..3 are local keys. Resolve a custom NPC name from the owning
// player's saved slot, never from a different player's dictionary.
func (m *player) squadLabel(key string) string {
	if len(key) == 7 && key[:6] == "F_NAME" && key[6] >= '1' && key[6] <= '3' {
		i := key[6] - '1'
		party := &m.profile.Party
		if m.profile.HasParty && party.Members&(1<<i) != 0 {
			name := strings.TrimRight(string(party.Crew[i].Name[:]), "\x00")
			if name != "" {
				return "!" + name
			}
		}
		return ""
	}
	if strings.HasPrefix(key, "!") {
		return ""
	}
	return key
}

// groupPayload: u8 n, then n x (u16 id, f32 x, y, z, u16 health, u8 flags,
// u8 armour, u16 squad-list percent, u8 its colour tier), followed by
// n x (u8 squadCount, squadCount x (GXT key or !literal, u16 pct, u8 tier)).
func (s *server) groupPayload(p *player) []byte {
	w := wbuf{}
	ms := s.members(p.Group)
	w.u8(0)
	var shown []*player
	for _, m := range ms {
		if m == p || !m.Ready || len(shown) == 255 {
			continue
		}
		w.u16(m.ID)
		w.f32(m.X)
		w.f32(m.Y)
		w.f32(m.Z)
		w.u16(m.HP)
		var flags byte
		if m.Car != 0 {
			flags |= groupInCar
		}
		if m.Dead {
			flags |= groupDead
		}
		w.u8(flags)
		w.u8(m.Armour)
		w.u16(m.HudPct)
		w.u8(m.HudTier)
		shown = append(shown, m)
	}
	w.b[0] = byte(len(shown))
	for _, m := range shown {
		n := len(m.Squad)
		if n > 8 {
			n = 8
		}
		w.u8(byte(n))
		for i := 0; i < n; i++ {
			sq := m.Squad[i]
			w.str(m.squadLabel(sq.Key), 17)
			w.u16(sq.Pct)
			w.u8(sq.Tier)
		}
	}
	return w.b
}

func (s *server) sendGroup(p *player) {
	s.writeGroup(p, true)
}

// A large group can exceed a datagram even without any recruits. Keep the
// normal one-packet format for small groups. Reassemble a full snapshot
// before replacing radar blips so one lost part doesn't drop teammates.
func (s *server) writeGroup(p *player, reliable bool) {
	emit := s.sendUnrel
	if reliable {
		emit = s.sendRel
	}
	// Membership changes are reliable, movement is not. Sequence both
	// together, including the final empty list, so a delayed movement
	// packet cannot resurrect a player after a disband or a long pause.
	p.groupSeq++
	w := wbuf{b: s.groupPayload(p)}
	w.u32(p.groupSeq)
	b := w.b
	const size = maxDatagram - hdrLen - 2 - 7
	if len(b) <= size+7 {
		emit(p, msgGroup, b)
		return
	}
	n := (len(b) + size - 1) / size
	for i := 0; i < n; i++ {
		w := wbuf{}
		w.u8(255)
		w.u32(p.groupSeq)
		w.u8(byte(i))
		w.u8(byte(n))
		w.b = append(w.b, b[i*size:min(len(b), (i+1)*size)]...)
		emit(p, msgGroup, w.b)
	}
}

// onCamp: u8 camp, u16 attacker (0: the sender). A Zombie Andreas camp was
// attacked, seen by the attacker's own game or by the game that owns the
// NPC that was hit. The camp turns on the attacker and the attacker's group
// in every game: everyone gets u8 camp, u8 n, n x u16 player id.
func (s *server) onCamp(p *player, payload []byte) {
	r := rbuf{b: payload}
	camp, ok1 := r.u8()
	id, ok2 := r.u16()
	if !ok1 || !ok2 || camp >= camps {
		return
	}
	a := p
	if id != 0 && id != p.ID {
		a = s.byID[id]
		if a == nil || !a.Ready || dist2(p.X, p.Y, a.X, a.Y) > 400*400 {
			return
		}
	}
	list := []*player{a}
	for _, m := range s.members(a.Group) {
		if m != a {
			list = append(list, m)
		}
	}
	w := wbuf{}
	w.u8(camp)
	w.u8(byte(len(list)))
	for _, m := range list {
		w.u16(m.ID)
	}
	for _, o := range s.players {
		if o.Ready {
			s.sendRel(o, msgCamp, w.b)
		}
	}
}

func (s *server) groupTick() {
	if s.now-s.groupAt < groupEveryMs {
		return
	}
	s.groupAt = s.now
	for _, p := range s.players {
		if p.Group != 0 && !p.Paused && (!p.AFK || s.now-p.Heard < 3000) {
			s.writeGroup(p, false)
		}
	}
}

// FM broadcasts either the personal waypoint or the sender's position.
// A group receives a separate, temporary blip. This never changes the
// individual waypoint used by the single-player radio's supply drops.
func (s *server) onMeet(p *player, payload []byte) {
	if (!hasRescue(s.auto)) || !p.Ready || !p.profileReady || p.Dead || p.SpecTarget != 0 {
		return
	}
	if p.Group == 0 {
		s.sysL(p, "Сначала вступите в группу.", "Join a group first.")
		return
	}
	if !p.InvKnown || p.Inv[invRadioIdx] == 0 {
		s.sysL(p, "Нужна рация.", "You need a radio.")
		return
	}
	if s.now < p.meetAfter {
		s.sysL(p, "Подождите немного перед следующей передачей.", "Wait a moment before sending another location.")
		return
	}
	x, y, z := p.X, p.Y, p.Z
	switch len(payload) {
	case 8:
		r := rbuf{b: payload}
		x, _ = r.f32()
		y, _ = r.f32()
		z = 0
	case 0:
		if p.Area != 0 {
			s.sysL(p, "Выйдите на улицу или поставьте метку на карте.", "Go outside or set a waypoint on the map.")
			return
		}
	default:
		return
	}
	if !between(x, -15000, 15000) || !between(y, -15000, 15000) || !between(z, -80, 1500) {
		return
	}
	p.meetAfter = s.now + 5000
	w := wbuf{}
	w.f32(x)
	w.f32(y)
	w.f32(z)
	w.u32(uint32(s.now + 120000))
	for _, m := range s.members(p.Group) {
		s.sendRel(m, msgMeet, w.b)
	}
	s.groupSayL(p.Group, p.Nick+" отметил место встречи на карте. Жёлтая метка исчезнет через две минуты.",
		p.Nick+" marked the meeting point. The yellow marker lasts two minutes.")
}

package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
)

const (
	msgProfile    = 38
	skillBytes    = 1 + 2 + 4 + 4 + 50
	gearBytes     = 4 + 1 + 8 + 20 + 13*(1+4+2) + skillBytes
	progressBytes = 147 + 147*4
)

type loadoutSlot struct {
	ID   byte
	Ammo uint32
	Clip uint16
}

// The SCM order is stable. Each of the fifty flags represents one
// purchased rank, including second/third ranks of an existing skill.
type proficiency struct {
	Level      byte
	Points     uint16
	XP, NextXP uint32
	Perks      [50]byte
}

func (v proficiency) write(w *wbuf) {
	w.u8(v.Level)
	w.u16(v.Points)
	w.u32(v.XP)
	w.u32(v.NextXP)
	for _, rank := range v.Perks {
		w.u8(rank)
	}
}

func (v *proficiency) read(r *rbuf) bool {
	level, ok1 := r.u8()
	points, ok2 := r.u16()
	xp, ok3 := r.u32()
	next, ok4 := r.u32()
	if !ok1 || !ok2 || !ok3 || !ok4 || level > 38 || points > 9999 || xp > 2147483647 || next > 2147483647 {
		return false
	}
	v.Level, v.Points, v.XP, v.NextXP = level, points, xp, next
	for i := range v.Perks {
		rank, ok := r.u8()
		if !ok || rank > 1 {
			return false
		}
		v.Perks[i] = rank
	}
	return true
}

// The same native GMD_SRV scenario owns the garage and follower
// slots in War, Survival, Escape and Mutation. War has no food menu.
func timedScenario(mode int) bool { return mode == 2 || mode == 6 || mode == 9 }
func hasRescue(mode int) bool     { return mode == 1 || timedScenario(mode) }
func hasGarage(mode int) bool     { return mode == 0 || hasRescue(mode) }

type progress struct {
	Faction, Origin, Style      byte
	Voice                       uint16
	Journal                     survivorJournal
	HasParty                    bool
	Party                       partySave
	CarKeys                     [11]uint64
	Skills                      proficiency
	Skin                        uint16
	HasSkin                     bool
	Saved                       bool
	X, Y, Z                     float32
	Armour                      byte
	HP                          uint16
	Health, MaxHP, ArmourPoints float32
	Money, LifeSeconds          uint32
	HasMoney                    bool
	Active                      byte
	HasVitals                   bool
	Satiety, Fatigue            float32
	Guns                        [13]loadoutSlot
	Rescues                     uint32
	Pack                        inventory
	HasPack                     bool
	Achievements                [147]byte
	Statistics                  [147]uint32
}

func (s *server) profileFile(nick string) string {
	scope := hex.EncodeToString([]byte(s.mode + "/" + s.mapName))
	return filepath.Join(s.accounts.dir, "save-"+invKey(nick)+"-"+scope+".json")
}
func (s *server) loadProfile(p *player) bool {
	p.profilePath = s.profileFile(p.Nick)
	data, e := os.ReadFile(p.profilePath)
	// A delayed snapshot from a previous connection must not overwrite
	// the result of a reset or a new login. This is a revision, not a credential.
	p.profileVersion = rand.Uint32()
	p.writes = &profileWrites{path: p.profilePath}
	if os.IsNotExist(e) {
		return true
	}
	return e == nil && json.Unmarshal(data, &p.profile) == nil
}

// Only the game loop mutates a player's live profile. The disk worker owns
// value copies (progress contains no slices/maps), never the player itself.
// At most one write and one deferred snapshot per connected player.
type profileWrites struct {
	path string
	mu   sync.Mutex
	next *progress
	done chan struct{}
}

func (p *player) queueProfile() {
	q := p.writes
	if q == nil {
		return
	}
	snapshot := p.profile
	q.mu.Lock()
	q.next = &snapshot
	if q.done == nil {
		q.done = make(chan struct{})
		go q.run()
	}
	q.mu.Unlock()
}

func (q *profileWrites) run() {
	for {
		q.mu.Lock()
		v := q.next
		q.next = nil
		if v == nil {
			close(q.done)
			q.done = nil
			q.mu.Unlock()
			return
		}
		q.mu.Unlock()
		if e := writePrivate(q.path, v); e != nil {
			fmt.Println("profile:", e)
		}
	}
}

// A disconnect, reset or shutdown is a barrier. The caller holds the game
// lock so another save for the same nickname cannot overtake this one.
func (p *player) saveProfile() bool {
	if p.profilePath == "" {
		return true
	}
	if q := p.writes; q != nil {
		q.mu.Lock()
		done := q.done
		q.mu.Unlock()
		if done != nil {
			<-done
		}
	}
	if err := writePrivate(p.profilePath, p.profile); err != nil {
		fmt.Println("profile:", err)
		return false
	}
	return true
}
func (s *server) sendProfile(p *player) {
	if p.profile.HasParty && p.profile.Party.valid() {
		s.currentRides(p)
	}
	s.sendSpawnGates(p)
	s.sendParty(p)
	v := p.profile
	w := wbuf{}
	w.u32(p.profileVersion)
	if v.HasSkin || v.Skin != 0 {
		w.u16(v.Skin)
	} else {
		w.u16(0xffff) // model 0 is a valid native choice
	}
	if v.Saved {
		w.u8(1)
	} else {
		w.u8(0)
	}
	w.f32(v.X)
	w.f32(v.Y)
	w.f32(v.Z)
	w.u16(v.HP)
	w.u8(v.Armour)
	w.u8(v.Active)
	if v.HasVitals {
		w.u8(1)
	} else {
		w.u8(0)
	}
	w.f32(v.Satiety)
	w.f32(v.Fatigue)
	w.f32(v.Health)
	w.f32(v.MaxHP)
	w.f32(v.ArmourPoints)
	if v.HasMoney {
		w.u32(v.Money)
	} else {
		w.u32(0xffffffff)
	}
	w.u32(v.LifeSeconds)
	for _, g := range v.Guns {
		w.u8(g.ID)
		w.u32(g.Ammo)
		w.u16(g.Clip)
	}
	v.Skills.write(&w)
	w.u32(v.Rescues)
	if v.HasPack {
		w.u8(1)
	} else {
		w.u8(0)
	}
	for _, n := range v.Pack {
		w.u16(n)
	}
	for _, n := range v.Achievements {
		w.u8(n)
	}
	for _, n := range v.Statistics {
		w.u32(n)
	}
	v.Journal.write(&w)
	if p.playMode == 0 {
		w.u8(v.Faction)
	} else if p.playMode == 1 {
		w.u8(v.Origin)
		w.u8(v.Style)
		w.u16(v.Voice)
	}
	s.sendRel(p, msgProfile, w.b)
}
func (s *server) resetProfile(p *player) {
	old := p.profile
	p.profile = progress{}
	if !p.saveProfile() {
		p.profile = old
		s.sysL(p, "Не удалось сбросить персонажа", "Could not reset your character")
		return
	}
	s.leaveEvac(p)
	s.reopenProfile(p)
}

// Rotate the save generation so that previous-world fragments cannot
// overwrite the profile while native scripts initialize the next spawn.
func (s *server) reopenProfile(p *player) {
	p.extracted = false
	p.resetUntil = 0
	p.Ready = false
	s.preparePopulation(p)
	p.JoinedAt = s.now
	p.InvKnown = false
	p.invRevision, p.invWeight, p.invKit = 0, 0, 0
	p.profileAt, p.statsAt = 0, 0
	p.Inv = inventory{}
	p.profileReady = false
	p.transfer = partyTransfer{}
	p.partySeq, p.partyAt = 0, 0
	p.profileVersion++
	s.sendProfile(p)
}
func (s *server) onProfile(p *player, data []byte, final bool) {
	if s.accounts == nil {
		return
	}
	r := rbuf{b: data}
	v, ok := r.u32()
	if !ok || v != p.profileVersion {
		return
	}
	// The four-byte continuation is valid once, after a confirmed rescue.
	if !final && len(data) == 4 && p.extracted {
		s.reopenProfile(p)
		return
	}
	if !p.profileReady {
		size := 6
		if p.playMode == 0 {
			size++
		} else if p.playMode == 1 {
			size += 4
		}
		if len(data) != size || final {
			return
		}
		skin, ok := r.u16()
		if !ok {
			return
		}
		// Native ZA sets include the United maps and optional ped packs.
		// Roles and waves have no manual choice. Their models belong to SCM.
		if skin >= 32768 || skin >= 400 && skin <= 611 {
			return
		}
		if p.playMode == 0 {
			faction, ok := r.u8()
			if !ok || faction < 1 || faction > 4 || faction == 3 && s.mapName != "sa" ||
				p.profile.Faction != 0 && p.profile.Faction != faction {
				return
			}
			p.profile.Faction = faction
		} else if hasRescue(p.playMode) && (p.profile.HasSkin || p.profile.Skin != 0) && skin != p.profile.Skin {
			return
		}
		if p.playMode == 1 {
			origin, ok1 := r.u8()
			style, ok3 := r.u8()
			voice, ok2 := r.u16()
			if !ok1 || !ok2 || !ok3 || style > 2 || origin > 10 || voice >= 32768 || voice >= 400 && voice <= 611 {
				return
			}
			if (p.profile.HasSkin || p.profile.Skin != 0) && (p.profile.Origin != origin || p.profile.Voice != voice || p.profile.Style != style) {
				return
			}
			p.profile.Origin, p.profile.Voice, p.profile.Style = origin, voice, style
		}
		p.profile.Skin, p.profile.HasSkin = skin, true
		if !p.saveProfile() {
			s.kick(p, tr(p, "Не удалось сохранить персонажа", "Could not save your character"))
			return
		}
		p.profileReady = true
		return
	}
	// Achievements can still unlock during the departure cutscene or on
	// death. No transient position, weapon or health data travels with them.
	if len(data) == 4+progressBytes {
		if !final && s.now-p.statsAt < 1000 {
			return
		}
		next := p.profile
		if next.readStats(&r) && next != p.profile {
			p.statsAt = s.now
			p.profile = next
			p.queueProfile()
		}
		return
	}
	if p.extracted || p.Dead || (!p.Ready && !(final && p.changing && p.wasReady)) || p.HP == 0 || p.SpecTarget != 0 || (!final && s.now-p.profileAt < 1000) || s.waitingForRescue(p) {
		return
	}
	s.applyGear(p, data, final)
}

// The caller checked the profile version, life and game state. Both
// periodic saves and the final pre-boarding frame use the same decoder.
func (s *server) applyGear(p *player, data []byte, final bool) {
	r := rbuf{b: data[4:]}
	if final {
		if len(data) < gearBytes+finalPackBytes {
			return
		}
		data = data[:len(data)-finalPackBytes]
	}
	hasJournal := len(data) == gearBytes+progressBytes+journalBytes
	if len(data) != gearBytes && len(data) != gearBytes+progressBytes && !hasJournal {
		return
	}
	next := p.profile
	slot, ok := r.u8()
	unsafeSpawn := slot&0x80 != 0
	slot &= 0x7f
	if !ok || slot >= 13 {
		return
	}
	next.Active = slot
	sat, ok1 := r.f32()
	fatigue, ok2 := r.f32()
	if !ok1 || !ok2 || !(sat >= 0 && sat <= 10000 && fatigue >= 0 && fatigue <= 10000) {
		return
	}
	next.Satiety, next.Fatigue, next.HasVitals = sat, fatigue, true
	hp, ok1 := r.f32()
	maxHP, ok2 := r.f32()
	armour, ok3 := r.f32()
	money, ok4 := r.u32()
	seconds, ok5 := r.u32()
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !between(hp, 0, 2000) || !between(maxHP, 0, 2000) ||
		!between(armour, 0, 2000) || seconds > 315360000 {
		return
	}
	// The ped stream rounds HP and clamps armour to a byte. Use the precise
	// sample when it agrees, including the native limits gained from perks.
	next.Health, next.MaxHP, next.ArmourPoints = 0, maxHP, 0
	if between(hp, float32(p.HP)-1, float32(p.HP)+1) {
		next.Health = hp
	}
	if between(armour, float32(p.Armour)-1, float32(p.Armour)+1) || p.Armour == 255 && armour >= 255 {
		next.ArmourPoints = armour
	}
	if money <= 99999999 {
		next.Money, next.HasMoney = money, true
	}
	if p.playMode == 0 || p.playMode == 1 {
		next.LifeSeconds = seconds
	}
	for i := range next.Guns {
		id, ok := r.u8()
		if !ok {
			return
		}
		ammo, ok := r.u32()
		if !ok || ammo > 99999 {
			return
		}
		clip, ok := r.u16()
		if !ok || uint32(clip) > ammo {
			return
		}
		next.Guns[i] = loadoutSlot{id, ammo, clip}
	}
	if !next.Skills.read(&r) {
		return
	}
	if len(data) > gearBytes && !next.readStats(&r) {
		return
	}
	if hasJournal && (!hasRescue(p.playMode) || !next.Journal.read(&r)) {
		return
	}
	if final && p.InvKnown {
		pack, rev, can, fuel, ok := readPack(&r)
		if !ok {
			return
		}
		if rev == p.invRevision {
			next.Pack, next.HasPack = pack, true
			if hasRescue(p.playMode) {
				if can > 0 {
					next.HasParty = true
				}
				next.Party.GasCan, next.Party.CanFuel = can, fuel
			}
		}
	}
	if !unsafeSpawn && (!next.HasParty || next.Party.Player.Car == 0) && p.Area == 0 && p.Z > -80 && p.Z < 1500 && p.X*p.X+p.Y*p.Y > 1 && p.X*p.X+p.Y*p.Y < 20000*20000 {
		next.X, next.Y, next.Z = p.X, p.Y, p.Z
		next.Saved = true
	}
	// ZA perks and armour can take the native HUD well above 100%.
	// Keep the full ped sample instead of truncating it to stock limits.
	next.HP = min(p.HP, 2000)
	next.Armour = p.Armour
	p.profileAt = s.now
	if next != p.profile {
		p.profile = next
		p.queueProfile()
	}
}
func (s *server) keptPack(p *player) (inventory, bool) {
	if s.accounts != nil {
		return p.profile.Pack, p.profile.HasPack
	}
	inv, ok := s.inv.byNick[invKey(p.Nick)]
	return inv, ok
}
func (s *server) savePack(p *player) {
	if s.accounts == nil {
		s.inv.put(p.Nick, p.Inv)
		return
	}
	if !p.profileReady || p.profile.HasPack && p.profile.Pack == p.Inv {
		return
	}
	p.profile.Pack, p.profile.HasPack = p.Inv, true
	p.queueProfile()
}

func (next *progress) readStats(r *rbuf) bool {
	for i := range next.Achievements {
		n, ok := r.u8()
		if !ok || n > 1 {
			return false
		}
		next.Achievements[i] |= n
	}
	for i := range next.Statistics {
		n, ok := r.u32()
		if !ok || n > 2147483647 {
			return false
		}
		next.Statistics[i] = n
	}
	return true
}

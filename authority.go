package main

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
)

// Server-authoritative subsystems:
//  1. Combat & 3D audio event deduplication, rate limiting and prioritization
//     (players & special infected always take priority over generic NPCs).
//  2. Anti-double-pickup registry so two players cannot claim the same world pickup.
//  3. Wave-mode entity & special-infected spawn quotas (prevents 2x mobs/bosses).
//  4. Map-aware server weather scheduler.

type rateBucket struct {
	sec   int64
	count int
}

func (b *rateBucket) allow(now int64, limit int) bool {
	s := now / 1000
	if b.sec != s {
		b.sec = s
		b.count = 0
	}
	if b.count >= limit {
		return false
	}
	b.count++
	return true
}

type authState struct {
	takenPickups  map[string]int64 // "model@gx,gy" -> server ms
	recentExpl    map[string]int64 // "gx,gy" -> server ms
	recentSound3D map[string]int64 // "path@gx,gy" -> server ms
	nextWeatherAt int64
	lastSaveAt    int64
	lastOwnerAt   int64
}

func newAuthState(now int64) authState {
	return authState{
		takenPickups:  make(map[string]int64),
		recentExpl:    make(map[string]int64),
		recentSound3D: make(map[string]int64),
		nextWeatherAt: now + 300000, // rotate weather every ~5 min real time
		lastSaveAt:    now,
		lastOwnerAt:   now,
	}
}

func (a *authState) gc(now int64) {
	if len(a.takenPickups) > 256 {
		for k, t := range a.takenPickups {
			if now-t > 15000 {
				delete(a.takenPickups, k)
			}
		}
	}
	if len(a.recentExpl) > 128 {
		for k, t := range a.recentExpl {
			if now-t > 2000 {
				delete(a.recentExpl, k)
			}
		}
	}
	if len(a.recentSound3D) > 256 {
		for k, t := range a.recentSound3D {
			if now-t > 3000 {
				delete(a.recentSound3D, k)
			}
		}
	}
}

// claimPickup returns true for the first player who picks up an item at (x, y)
// with the given model within 10 seconds, rejecting simultaneous double-pickups.
func (a *authState) claimPickup(model uint16, x, y float32, now int64) bool {
	gx := int(math.Floor(float64(x) / 2.0))
	gy := int(math.Floor(float64(y) / 2.0))
	key := fmt.Sprintf("%d@%d,%d", model, gx, gy)
	if prev, ok := a.takenPickups[key]; ok && now-prev < 10000 {
		return false
	}
	a.takenPickups[key] = now
	return true
}

// allowExplosion deduplicates chained/simultaneous explosions within 4 m / 250 ms.
func (a *authState) allowExplosion(x, y float32, now int64) bool {
	gx := int(math.Floor(float64(x) / 4.0))
	gy := int(math.Floor(float64(y) / 4.0))
	key := fmt.Sprintf("%d,%d", gx, gy)
	if prev, ok := a.recentExpl[key]; ok && now-prev < 250 {
		return false
	}
	a.recentExpl[key] = now
	return true
}

// allowSound3D deduplicates identical 3D audio streams within 6 m / 400 ms and
// returns whether this sound is high-priority (special infected / boss).
func (a *authState) allowSound3D(path string, x, y float32, now int64, area byte) (ok bool, highPrio bool) {
	low := strings.ToLower(path)
	highPrio = strings.Contains(low, "tank") || strings.Contains(low, "hunter") ||
		strings.Contains(low, "witch") || strings.Contains(low, "charger")
	gx := int(math.Floor(float64(x) / 6.0))
	gy := int(math.Floor(float64(y) / 6.0))
	key := fmt.Sprintf("%d:%s@%d,%d", area, low, gx, gy)
	if prev, exists := a.recentSound3D[key]; exists && now-prev < 400 {
		return false, highPrio
	}
	a.recentSound3D[key] = now
	return true, highPrio
}

func isWaveMode(mode string) bool {
	base, _, _ := strings.Cut(mode, "_")
	return base == "hold" || base == "crazy" || base == "versus"
}

// Far ambience must not consume the entire budget before a nearby attack.
func (p *player) allowAudio(now int64, d2 float32, boss bool) bool {
	if !(d2 <= 75*75) {
		return false
	}
	if boss {
		return p.rxBoss.allow(now, 16)
	}
	if d2 <= 30*30 && p.rxNear.allow(now, 16) {
		return true
	}
	return p.rxSound3D.allow(now, 24)
}

func (s *server) pedLoad() map[uint16]int {
	load := make(map[uint16]int)
	for _, e := range s.world.ents {
		if e.Kind == kindPed && !e.isPlayer() {
			load[e.Owner]++
		}
	}
	return load
}

const independentSurvivor = 2

// Match the client's five-second damage window and one-minute retaliation.
// A former squadmate retains its own conflict, not the new peer's enemies.
type squadThreat struct {
	id          uint16
	damage      int
	last, until int64
}

func (s *server) recordSquadHit(owner, attacker *player, damage uint16) {
	if damage == 0 || owner.Dead || attacker.Dead || (owner.Group != 0 && owner.Group == attacker.Group) ||
		!strings.HasPrefix(s.mode, "survival") {
		return
	}
	if owner.squadThreats == nil {
		owner.squadThreats = make(map[uint16]squadThreat)
	}
	t := owner.squadThreats[attacker.ID]
	if s.now-t.last > 5000 {
		t.damage = 0
	}
	t.id, t.last = attacker.ID, s.now
	t.damage += int(damage)
	if t.damage >= 450 || t.until > s.now {
		t.until = s.now + 60000
	}
	owner.squadThreats[t.id] = t
}

func (s *server) forgetThreat(id uint16) {
	for _, p := range s.players {
		delete(p.squadThreats, id)
	}
	for _, e := range s.world.ents {
		if e.threat.id == id {
			e.threat = squadThreat{}
		}
	}
}

func (s *server) saveSquadThreats(p *player) {
	if len(p.squadThreats) == 0 {
		return
	}
	for _, id := range s.world.owned(p.ID) {
		e := s.world.ents[id]
		if e == nil || !e.squadMember() {
			continue
		}
		best := float32(70 * 70)
		for _, t := range p.squadThreats {
			q := s.byID[t.id]
			if t.until <= s.now || q == nil || q.Dead || q.AFK || q.Paused || q.SpecTarget != 0 ||
				!q.Ready || (p.Group != 0 && p.Group == q.Group) || q.Area != p.Area {
				continue
			}
			if d := dist2(e.X, e.Y, q.X, q.Y); d < best {
				best, e.threat = d, t
			}
		}
	}
	p.squadThreats = nil
}

func (e *entity) squadMember() bool {
	return e.Kind == kindPed && len(e.Spawn) > 0 && e.Spawn[0] == pedSquad &&
		(len(e.Spawn) < 6 || e.Spawn[5] != independentSurvivor)
}

func (s *server) adoptZombie(e *entity, load map[uint16]int) bool {
	mode, _, _ := strings.Cut(s.mode, "_")
	if mode != "survival" && mode != "escape" && mode != "crazy" && mode != "hold" {
		return false
	}
	if e.Kind != kindPed || e.Car != 0 || len(e.Twins) != 0 || len(e.Spawn) < 5 ||
		e.Spawn[1] != 0 || e.Spawn[4] > 4 {
		return false
	}
	pt := e.Spawn[0]
	if pt != pedZombie {
		// Never infer allegiance from ped type alone (camp guards and
		// story actors share types with active enemies).
		if len(e.Spawn) < 6 || e.Spawn[4] != 0 || (e.Spawn[5] != 1 && !(pt == pedSquad && e.Spawn[5] == independentSurvivor)) ||
			(pt != pedSquad && pt != 25 && pt != 27 && pt != 28 && pt != 29) {
			return false
		}
		if p := s.byID[e.Owner]; p != nil && !p.Dead && e.adoptionTried == nil {
			return false
		}
	}
	var slot byte
	if sp := e.Spawn[4]; sp != 0 {
		// Never run two original scripts for one actor on an AFK handoff.
		if p := s.byID[e.Owner]; p != nil && !p.Dead && e.adoptionTried == nil {
			return false
		}
		slot = 1 << (sp - 1)
	}
	hp, _, ok := pedHealth(e.State)
	if !ok || hp == 0 || len(e.State) <= pedStateMin {
		return false
	}
	var best *player
	var score float32
	for _, q := range s.players {
		if pt != pedZombie && !q.humanAI {
			continue
		}
		if q.ID == e.Owner || e.adoptionTried[q.ID] || !q.canAdopt || q.specialSlots&slot != slot || !q.Ready || q.Dead || q.AFK || q.Paused ||
			q.SpecTarget != 0 || !q.stream[e.ID] || q.Area != e.State[len(e.State)-1] ||
			s.now-q.LastSync > 2000 || load[q.ID] >= maxStreamPeds {
			continue
		}
		d := dist2(q.X, q.Y, e.X, e.Y)
		if d > 50*50 || math.Abs(float64(q.Z-e.Z)) > 10 {
			continue
		}
		cost := d + float32(load[q.ID]*32+q.Ping)
		if best == nil || cost < score || (cost == score && q.ID < best.ID) {
			best, score = q, cost
		}
	}
	if best == nil {
		return false
	}
	load[best.ID]++
	if pt == pedSquad {
		// Late stream-ins must see the same role as existing observers.
		e.Spawn = append([]byte(nil), e.Spawn...)
		e.Spawn[5] = independentSurvivor
	}
	best.specialSlots &^= slot
	// SCM-created zombies carry the mission flag too, but without a twin
	// there is no original script handle to restore on the new owner.
	e.Anchor = 0
	tried := e.adoptionTried
	if tried == nil {
		tried = make(map[uint16]bool)
	}
	tried[e.Owner] = true
	s.transferOwner(e, best, 0x7F000000|e.ID, true)
	e.adoptionTried = tried
	return true
}

// allowWaveSpawn prevents multi-player wave doubling by capping excess NON-HOST
// ped spawns when 2+ players share an arena. The match host (and solo players)
// are never throttled so crazy/hold waves always spawn at 100% authentic intensity.
func (s *server) allowWaveSpawn(p *player, kind byte, spawn []byte) bool {
	if !isWaveMode(s.mode) || kind != kindPed || p.ID == s.host || len(s.players) < 2 {
		return true
	}
	maxWavePeds, maxNonHostPeds, maxSpecPerKind := 110, 40, 8
	if s.mode == "crazy" {
		maxWavePeds, maxNonHostPeds, maxSpecPerKind = 140, 50, 20
	}
	// Scale per-guest quota fairly when many players share the arena (e.g. 8..32 players).
	if len(s.players) > 3 {
		fair := maxWavePeds / len(s.players)
		if fair < 4 {
			fair = 4
		}
		if fair < maxNonHostPeds {
			maxNonHostPeds = fair
		}
	}
	spec := byte(0)
	if len(spawn) >= 5 {
		spec = spawn[4]
	}
	totalPeds, ownerPeds, specCount := 0, 0, 0
	for _, e := range s.world.ents {
		if e.isPlayer() || e.Kind != kindPed {
			continue
		}
		totalPeds++
		if e.Owner == p.ID {
			ownerPeds++
		}
		if spec > 0 && len(e.Spawn) >= 5 && e.Spawn[4] == spec {
			specCount++
		}
	}
	if spec > 0 && specCount >= maxSpecPerKind {
		return false
	}
	if totalPeds >= maxWavePeds || ownerPeds >= maxNonHostPeds {
		return false
	}
	return true
}

// clampWeatherForMap keeps weather IDs within each map's safe range (prevents
// VC white-sky overexposure and III pitch-black nights).
func clampWeatherForMap(mapName string, id int) uint16 {
	if mapName == "vc" || mapName == "vcs" {
		if id < 0 || id > 6 {
			return vcWeathers[rand.Intn(len(vcWeathers))]
		}
	}
	if id < 0 {
		id = 0
	}
	return uint16(id)
}

// authTick runs periodic server-authoritative maintenance:
//   - weather rotation (map-safe)
//   - proactive AFK vehicle handoff
//   - periodic dirty world/inventory persistence
//   - dedup table GC
func (s *server) authTick() {
	s.auth.gc(s.now)
	if s.now >= s.auth.nextWeatherAt {
		s.auth.nextWeatherAt = s.now + 300000 + int64(rand.Intn(180000))
		s.setWeather(-1)
		s.broadcastTime()
	}
	if s.now-s.auth.lastSaveAt >= 15000 {
		s.auth.lastSaveAt = s.now
		s.inv.save()
		s.state.save()
	}
	if s.now-s.auth.lastOwnerAt >= 2000 {
		s.auth.lastOwnerAt = s.now
		// 1. Migrate match host away from a truly paused/Alt-Tabbed host (> 5 s)
		// to a live non-AFK player who is actually in the world (non-zero coords).
		if s.host != 0 {
			if h := s.byID[s.host]; h != nil && h.AFK && s.now-h.Heard > 5000 {
				var best *player
				for _, o := range s.players {
					if o.ID != s.host && o.Ready && !o.AFK && !o.Dead && (o.X != 0 || o.Y != 0) {
						if best == nil || o.ID < best.ID {
							best = o
						}
					}
				}
				if best != nil {
					s.host = best.ID
					s.broadcastMatch(nil)
				}
			}
		}
		// 2. Proactively migrate vehicles owned by silent-AFK players, and in wave
		// modes remove frozen unanchored wave NPCs/AI vehicles owned by silent-AFK
		// players so active players don't see statue zombies on the arena.
		var dropAfk []uint32
		for id, e := range s.world.ents {
			if e.isPlayer() {
				continue
			}
			owner := s.byID[e.Owner]
			if owner == nil || !owner.AFK || s.now-owner.Heard <= 4000 {
				continue
			}
			if isWaveMode(s.mode) && e.Anchor == 0 && (e.Kind == kindPed || (e.Kind == kindVeh && !s.vehHasPlayer(e.ID))) {
				dropAfk = append(dropAfk, id)
			} else if e.Kind == kindVeh {
				s.handOff(e)
			}
		}
		if len(dropAfk) > 0 {
			for _, id := range dropAfk {
				s.world.remove(id)
			}
			s.unstream(dropAfk)
		}
	}
}

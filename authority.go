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
func (a *authState) allowSound3D(path string, x, y float32, now int64) (ok bool, highPrio bool) {
	low := strings.ToLower(path)
	highPrio = strings.Contains(low, "tank") || strings.Contains(low, "hunter") ||
		strings.Contains(low, "witch") || strings.Contains(low, "charger")
	gx := int(math.Floor(float64(x) / 6.0))
	gy := int(math.Floor(float64(y) / 6.0))
	key := fmt.Sprintf("%s@%d,%d", low, gx, gy)
	if prev, exists := a.recentSound3D[key]; exists && now-prev < 400 {
		return false, highPrio
	}
	a.recentSound3D[key] = now
	return true, highPrio
}

func isWaveMode(mode string) bool {
	return mode == "hold" || mode == "crazy" || mode == "versus"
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
//  - weather rotation (map-safe)
//  - proactive AFK vehicle handoff
//  - periodic dirty world/inventory persistence
//  - dedup table GC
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
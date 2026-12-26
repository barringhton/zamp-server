package main

import (
	"sort"
	"strings"
)

// 81.9e spawn switches. Suppressing an idle spawner must never delete
// a living actor, reset a wave, or stop a different game script.
const (
	msgPopulation      = 42
	stopCommon    byte = 1
	stopSpecial   byte = 2
	stopBoth           = stopCommon | stopSpecial
	stopAircraft  byte = 4 // Crazy's A_HUNT
	stopFighters  byte = 8 // PEPL_S in Crazy and Versus
)

func (s *server) rotatingArena() bool { return s.auto == 5 || s.auto == 4 }

func (s *server) arenaLife(p *player) bool {
	return p.sharedSeats && s.rotatingArena()
}

func (s *server) population(p *player, flags byte) {
	if flags == stopBoth && s.rotatingArena() {
		flags |= stopFighters
		if s.auto == 5 {
			flags |= stopAircraft
		}
	}
	if p.sharedSeats && (!p.zoneKnown || p.zoneFlags != flags) {
		p.zoneKnown, p.zoneFlags = true, flags
		s.sendRel(p, msgPopulation, []byte{flags})
	}
}

// Do not release a joining client's native generators before the first
// real coordinates are known. A loaded player can be right next to the
// existing group even if the opening camera was on the other side of town.
func (s *server) preparePopulation(p *player) {
	base, _, _ := strings.Cut(s.mode, "_")
	if p.sharedSeats && (isWaveMode(s.mode) || base == "survival" || base == "escape") {
		p.zoneLeader = 0
		s.population(p, stopBoth)
	}
}

func (s *server) updatePopulation() {
	wave := isWaveMode(s.mode)
	base, _, _ := strings.Cut(s.mode, "_")
	if !wave && base != "survival" && base != "escape" {
		return
	}
	active := make([]*player, 0, len(s.players))
	for _, p := range s.players {
		if !p.Ready || p.changing || p.AFK || p.Paused || p.SpecTarget != 0 || p.Dead && !(p.ID == s.host && s.arenaLife(p)) {
			continue
		}
		if !wave && p.Area != 0 {
			s.population(p, 0)
			p.zoneLeader = 0
			continue
		}
		active = append(active, p)
	}
	if len(active) == 0 {
		return
	}
	// Keep an incumbent when two players cross. Grant a single arena to
	// the actual match host, and prefer the active rescue caller in town.
	priority := func(p *player) int {
		if wave && p.ID == s.host || !wave && s.evacActive && p.ID == s.evacFrom {
			return 0
		}
		if !p.sharedSeats {
			return 1
		}
		if p.zoneLeader == p.ID {
			return 2
		}
		return 3
	}
	sort.Slice(active, func(i, j int) bool {
		a, b := active[i], active[j]
		return priority(a) < priority(b) || priority(a) == priority(b) && a.ID < b.ID
	})
	leaders := make([]*player, 0, len(active))
	for _, p := range active {
		var lead *player
		for _, q := range leaders {
			r := min(float32(105), s.cfg.Stream*0.55)
			if p.zoneLeader == q.ID {
				r += 20
			}
			if wave || (p.Area == q.Area && p.Z-q.Z < 18 && q.Z-p.Z < 18 && dist2(p.X, p.Y, q.X, q.Y) <= r*r) {
				lead = q
				break
			}
		}
		if lead != nil && p.sharedSeats {
			p.zoneLeader = lead.ID
			s.population(p, stopBoth)
			continue
		}
		leaders = append(leaders, p)
		p.zoneLeader = p.ID
		flags := byte(0)
		if h := s.byID[s.host]; wave && s.host != p.ID && h != nil && !h.Dead && !h.AFK && !h.Paused && !h.changing && h.SpecTarget == 0 && !h.Ready {
			// A new host may still be loading. Its guests must not get a
			// private opening wave before the first match snapshot arrives.
			flags = stopBoth
		}
		// After host migration, let the existing crowd thin out before
		// starting a full native 20-slot batch on the new host.
		live := 0
		defending := !wave && s.evacActive && s.evacFrom == p.ID
		// A rotating arena includes rooftops, airborne actors and the
		// street. A player can also be flung far above the actual fight.
		cx, cy, radius := p.X, p.Y, float32(185)
		if s.rotatingArena() && s.match.Active && validServerArena(s.match.ArenaX, s.match.ArenaY, s.match.ArenaZ) {
			cx, cy, radius = s.match.ArenaX, s.match.ArenaY, 300
		}
		for _, e := range s.world.ents {
			// A_HUNT and PEPL_S keep independent pools. After a migration
			// the former host can still have a live formation, or the new
			// host may be temporarily directing the original fighters.
			if s.rotatingArena() && (e.Owner != p.ID || e.script != nil) && dist2(cx, cy, e.X, e.Y) < 300*300 {
				if s.auto == 5 && e.Kind == kindVeh && e.Model == 425 {
					if h, ok := entityHealth(e.Kind, e.State); ok && h.hp > 250 {
						flags |= stopAircraft
					}
				} else if e.squadMember() {
					if h, ok := entityHealth(e.Kind, e.State); ok && h.hp > 0 {
						flags |= stopFighters
					}
				}
			}
			if e.Kind != kindPed || e.isPlayer() || len(e.Spawn) < 5 || e.Spawn[0] != pedZombie ||
				len(e.State) <= pedStateMin || e.State[len(e.State)-1] != p.Area ||
				dist2(cx, cy, e.X, e.Y) > radius*radius || !s.rotatingArena() && (e.Z-p.Z > 18 || p.Z-e.Z > 18) {
				continue
			}
			if hp, _, ok := pedHealth(e.State); !ok || hp == 0 || e.State[pedStateFlags]&pedFlagDead != 0 {
				continue
			}
			// Do not suppress a separate street or building because an
			// unrelated group has roaming zombies on its far edge.
			if !wave && !e.inherited && e.script == nil && dist2(p.X, p.Y, e.X, e.Y) > 75*75 {
				owner := s.byID[e.Owner]
				if owner == nil || p == owner || owner.Area != p.Area || dist2(p.X, p.Y, owner.X, owner.Y) > 125*125 {
					continue
				}
			}
			if e.Spawn[4] > 0 {
				if e.script != nil || e.Owner != p.ID {
					if s.rotatingArena() && e.Spawn[4] <= 4 {
						// All four pools refill separately. A surviving
						// Charger must not halt Tanks, Hunters and Witches.
						flags |= 16 << (e.Spawn[4] - 1)
					} else {
						flags |= stopSpecial
					}
				}
			} else if e.inherited || e.script != nil || e.Owner != p.ID {
				// The radio transfers the generator to the caller. Ambient
				// zombies from the previous host may stay alive on another
				// street. Only a group in the defence circle can stand in for
				// the caller's first wave.
				if defending && dist2(s.evacX, s.evacY, e.X, e.Y) > 50*50 {
					continue
				}
				live++
			}
		}
		if live >= 5 {
			flags |= stopCommon
		}
		s.population(p, flags)
	}
}

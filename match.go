package main

import (
	"fmt"
	"math/rand"
)

// The active client runs the native scenario. The server owns the arena
// and its deadline, even when another client takes over mid-wave.
const (
	matchVersus = 1
	matchHold   = 2
	matchCrazy  = 3
	matchWar    = 4
)

// The value is the player's side in odd rounds (0 survivor, 1 infected).
// Preserve the same balance for clients joining during an even round.
func (s *server) versusAssignment() byte {
	var balance int
	for _, p := range s.players {
		if p.changing {
			continue
		}
		if p.versusSide == 0 {
			balance++
		} else {
			balance--
		}
	}
	if balance == 0 {
		return byte(rand.Intn(2))
	}
	if balance > 0 {
		return 1
	}
	return 0
}

type matchState struct {
	Active         bool
	Kind           byte
	Phase          byte
	Round          int32
	Loc            int32
	ArenaX         float32
	ArenaY         float32
	ArenaZ         float32
	TimerMs        int32
	ScoreA         int32
	ScoreB         int32
	TotalA, TotalB int32
	UpdatedAt      int64
	LastBcast      int64
	Frozen         bool
}

// Prefer an active player with a loaded world. Keep an existing living
// player over an AFK one or a client still at its account prompt.
func (s *server) preferredHost() uint16 {
	var id uint16
	best := 99
	for _, p := range s.players {
		if p.changing {
			continue
		}
		n := 0
		if p.AFK {
			n += 4
		}
		if !p.Ready {
			n += 2
		}
		if p.Dead {
			n++
		}
		if n < best || n == best && p.ID < id {
			id, best = p.ID, n
		}
	}
	return id
}

func arenaTransit(state []byte) bool {
	x, y, z, ok := blobPos(state)
	return ok && z > 2600 && x > -12 && x < 68 && y > -12 && y < 68
}

func validServerArena(x, y, z float32) bool {
	if x != x || y != y || z != z {
		return false
	}
	if x == 0 && y == 0 {
		return false
	}
	return x > -10000 && x < 10000 && y > -10000 && y < 10000 && z > -20 && z < 350
}

func (m matchState) timedArena() bool {
	return m.Active && (m.Kind == matchVersus || m.Kind == matchCrazy || m.Kind == matchHold)
}

func (m matchState) remaining(now int64) int32 {
	if m.Frozen || now <= m.UpdatedAt || m.TimerMs <= 0 {
		return m.TimerMs
	}
	left := int64(m.TimerMs) - (now - m.UpdatedAt)
	if left <= 0 {
		return 0
	}
	return int32(left)
}

// GTA stops locally on focus loss. Freeze an arena only while everyone
// is away, then publish the same remaining time to the new host too.
func (s *server) arenaClock() {
	m := &s.match
	if !m.timedArena() {
		return
	}
	frozen := true
	for _, p := range s.players {
		if p.Ready && !p.AFK && p.SpecTarget == 0 && (m.Kind != matchHold || !p.Dead) {
			frozen = false
			break
		}
	}
	if frozen != m.Frozen {
		m.TimerMs = m.remaining(s.now)
		m.UpdatedAt, m.Frozen = s.now, frozen
		if !frozen {
			s.broadcastMatch(nil)
		}
	}
}

const matchTickMs = 1000

func (s *server) matchTick() {
	s.arenaClock()
	if s.match.Frozen || !s.match.Active || s.now-s.match.LastBcast < matchTickMs {
		return
	}
	s.match.LastBcast = s.now
	s.streamMatch()
}

// A later sample replaces a missed countdown or score packet. Reserve
// reliable delivery for new arenas, phase changes and host handoffs.
func (s *server) streamMatch() {
	payload := s.matchPayload()
	for _, o := range s.players {
		if o.ID != s.host && o.Ready && !o.changing && !(o.AFK && s.now-o.Heard > 3000) {
			s.sendUnrel(o, msgMatch, payload)
		}
	}
}

func (s *server) rollHoldLoc() {
	if s.auto != 3 {
		return
	}
	n := holdLocCount(s.mapName)
	if n <= 1 {
		s.holdLoc = 0
		return
	}
	prev := int(s.holdLoc)
	next := rand.Intn(n - 1)
	if next >= prev {
		next++
	}
	s.holdLoc = byte(next)
}

func (s *server) resetMatch() {
	s.match = matchState{}
	s.matchEpoch++
	s.rollHoldLoc()
}

func (s *server) matchPayload() []byte {
	w := wbuf{}
	s.matchSerial++
	w.u32(s.matchSerial)
	w.u16(s.host)
	if !s.match.Active {
		w.u8(0)
		if s.auto == 3 {
			w.u8(s.holdLoc)
		} else if s.rotatingArena() {
			w.u8(255) // no Hold base
			w.u32(s.matchEpoch)
		}
		return w.b
	}
	rem := s.match.remaining(s.now)
	w.u8(s.match.Kind)
	w.u8(s.match.Phase)
	w.u32(uint32(s.match.Round))
	w.u32(uint32(s.match.Loc))
	w.f32(s.match.ArenaX)
	w.f32(s.match.ArenaY)
	w.f32(s.match.ArenaZ)
	w.u32(uint32(rem))
	w.u32(uint32(s.match.ScoreA))
	w.u32(uint32(s.match.ScoreB))
	if s.match.Kind == matchVersus {
		w.u32(uint32(s.match.TotalA))
		w.u32(uint32(s.match.TotalB))
	}
	// A reliable host handoff can spend several seconds waiting for the
	// previous packet. New clients age the countdown from this sample.
	if s.match.timedArena() && !s.match.Frozen {
		w.u32(uint32(s.now))
	} else if s.match.Kind == matchVersus || s.match.Kind == matchCrazy {
		w.u32(0)
	}
	// A fresh clock can arrive before the reliable end of the last game.
	// Round 1 alone cannot identify which game these coordinates belong to.
	if s.match.Kind == matchVersus || s.match.Kind == matchCrazy {
		w.u32(s.matchEpoch)
	}
	return w.b
}

func (s *server) sendMatch(p *player) {
	s.sendRel(p, msgMatch, s.matchPayload())
}

func (s *server) broadcastMatch(except *player) {
	payload := s.matchPayload()
	for _, o := range s.players {
		if o != except && !o.changing {
			s.sendRel(o, msgMatch, payload)
		}
	}
}

func (s *server) onMatch(p *player, payload []byte) {
	tagged := s.rotatingArena() && (len(payload) == 5 && payload[0] == 0 ||
		len(payload) == 38 && payload[0] == matchCrazy || len(payload) == 46 && payload[0] == matchVersus)
	if tagged {
		r := rbuf{b: payload[len(payload)-4:]}
		epoch, _ := r.u32()
		if epoch != s.matchEpoch || p.ID != s.host {
			if p.ID == s.host || len(payload) == 5 {
				s.sendMatch(p)
			}
			return
		}
		payload = payload[:len(payload)-4]
	}
	if p.ID != s.host {
		return
	}
	if len(payload) == 1 && payload[0] == 0 {
		if s.match.Active && (s.match.Kind == matchCrazy || s.match.Kind == matchVersus) && (!p.AFK || tagged && !p.Paused) {
			if tagged {
				// Loading the new game intentionally suppresses the position
				// stream. The accepted reset is the last live frame.
				p.LastSync = s.now
			}
			s.resetMatch()
			s.broadcastMatch(nil)
		} else if tagged {
			s.sendMatch(p)
		}
		return
	}
	if p.AFK {
		return
	}
	if len(payload) != 34 && (len(payload) != 42 || payload[0] != matchVersus) {
		return
	}
	r := rbuf{b: payload}
	kind, ok1 := r.u8()
	phase, ok2 := r.u8()
	round, ok3 := r.u32()
	loc, ok4 := r.u32()
	ax, ok5 := r.f32()
	ay, ok6 := r.f32()
	az, ok7 := r.f32()
	timerMs, ok8 := r.u32()
	scoreA, ok9 := r.u32()
	scoreB, ok10 := r.u32()
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6 && ok7 && ok8 && ok9 && ok10) || kind == 0 {
		return
	}
	var totalA, totalB uint32
	if kind == matchVersus {
		if len(payload) != 42 {
			return
		}
		totalA, _ = r.u32()
		totalB, _ = r.u32()
		if totalA > 10000000 || totalB > 10000000 || scoreA > 1000000 || scoreB > 1000000 {
			return
		}
	}
	validMode := (s.auto == 0 && kind == matchWar) || (s.auto == 3 && kind == matchHold) ||
		(s.auto == 4 && kind == matchVersus) || (s.auto == 5 && kind == matchCrazy)
	if !validMode || phase > 2 || kind != matchHold && phase != 0 || timerMs > 3600000 || round > 0x7fffffff || loc > 0x7fffffff ||
		scoreA > 0x7fffffff || scoreB > 0x7fffffff {
		return
	}
	if kind == matchCrazy && (round == 0 || round > 8) || kind == matchVersus && (round == 0 || round > 5) {
		return
	}
	if kind == matchHold && (loc != uint32(s.holdLoc) || round == 0 || round > 5 || phase == 2 && round != 5) {
		return
	}
	// Reject sky/staging arena coordinates (e.g. 28, 28, 2801) on arena modes.
	if kind != matchWar && !validServerArena(ax, ay, az) {
		return
	}
	// Monotonic wave/phase protection: while an arena/wave match is active on the
	// server, never let a respawning or newly-promoted host regress the wave number
	// (or regress hold phase on the same wave) backwards; only resetMatch() on team
	// wipe or /mode switch resets the match.
	if s.match.Active && s.match.Kind == kind && kind != matchWar {
		if int32(round) < s.match.Round {
			s.sendMatch(p)
			return
		}
		if kind == matchHold && int32(round) == s.match.Round && phase < s.match.Phase {
			// During the native end-of-wave sequence all three timers are zero.
			if timerMs == 0 {
				return
			}
			s.sendMatch(p)
			return
		}
	}
	// Never extend a wave or move its center on a respawn, delayed
	// packet or host handoff. A new wave is the only new deadline.
	correctClock := false
	if m := s.match; m.timedArena() && m.Kind == kind && m.Round == int32(round) && m.Phase == phase {
		if (kind == matchCrazy || kind == matchVersus) && (dist2(m.ArenaX, m.ArenaY, ax, ay) > 12*12 || az < m.ArenaZ-8 || az > m.ArenaZ+8) {
			// Two hosts may finish a wave during a link outage. The first
			// accepted location wins. Do not mix scores or clocks either.
			s.sendMatch(p)
			return
		}
		remaining := uint32(m.remaining(s.now))
		// Native Crazy awards time for special kills and downed
		// helicopters. Let those reductions stand for the whole party.
		if kind == matchCrazy && timerMs+250 < remaining {
			remaining = timerMs
		}
		correctClock = timerMs > remaining+400 || remaining > timerMs+400
		timerMs = remaining
		if kind == matchVersus {
			// Don't count a local reset to zero during the score screen.
			scoreA, scoreB = max(scoreA, uint32(m.ScoreA)), max(scoreB, uint32(m.ScoreB))
			totalA, totalB = uint32(m.TotalA), uint32(m.TotalB)
		}
		ax, ay, az = m.ArenaX, m.ArenaY, m.ArenaZ
	}
	transition := !s.match.Active || s.match.Kind != kind ||
		kind != matchWar && (s.match.Phase != phase || s.match.Round != int32(round))
	if transition && kind == matchHold {
		fmt.Printf("hold: base=%d wave=%d phase=%d time=%d ms\n", loc, round, phase, timerMs)
	}
	arenaChanged := s.match.Active && kind != matchWar && dist2(s.match.ArenaX, s.match.ArenaY, ax, ay) > 120*120
	s.match = matchState{
		Active:  true,
		Kind:    kind,
		Phase:   phase,
		Round:   int32(round),
		Loc:     int32(loc),
		ArenaX:  ax,
		ArenaY:  ay,
		ArenaZ:  az,
		TimerMs: int32(timerMs),
		ScoreA:  int32(scoreA),
		ScoreB:  int32(scoreB),
		TotalA:  int32(totalA), TotalB: int32(totalB),
		UpdatedAt: s.now,
		LastBcast: s.now,
	}
	if arenaChanged {
		// Grant server-side spawn/warp shield to all guests moving to the new arena.
		for _, o := range s.players {
			if o != p && o.Ready {
				if s.now+4000 > o.SpawnShieldUntil {
					o.SpawnShieldUntil = s.now + 4000
				}
			}
		}
	}
	if correctClock {
		s.sendMatch(p)
	}
	if transition {
		s.broadcastMatch(p)
	} else {
		s.streamMatch()
	}
}

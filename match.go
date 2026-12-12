package main

import "math/rand"

// Match state shared across all players in round/arena modes (versus, hold,
// crazy). The server's host (lowest connected player ID) is authoritative for
// the arena coordinates, round/wave number, scores and countdown; the server
// records when the timer was sampled so late joiners get the exact remaining
// milliseconds, and promotes the next lowest ID automatically if the host leaves.

const (
	matchVersus = 1
	matchHold   = 2
	matchCrazy  = 3
	matchWar    = 4
)

type matchState struct {
	Active       bool
	Kind         byte
	Phase        byte
	Round        int32
	Loc          int32
	ArenaX       float32
	ArenaY       float32
	ArenaZ       float32
	TimerMs      int32
	ScoreA       int32
	ScoreB       int32
	UpdatedAt    int64
	LastBcast    int64
	PendingX     float32
	PendingY     float32
	PendingZ     float32
	PendingSince int64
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

const matchTickMs = 1000

func (s *server) matchTick() {
	if !s.match.Active || s.now-s.match.LastBcast < matchTickMs {
		return
	}
	s.match.LastBcast = s.now
	payload := s.matchPayload()
	for _, o := range s.players {
		if o.ID != s.host && o.Ready && !(o.AFK && s.now-o.Heard > 3000) {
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
	s.rollHoldLoc()
}

func (s *server) matchPayload() []byte {
	w := wbuf{}
	w.u16(s.host)
	if !s.match.Active {
		w.u8(0)
		if s.auto == 3 {
			w.u8(s.holdLoc)
		}
		return w.b
	}
	rem := int64(s.match.TimerMs)
	if rem > 0 && s.now > s.match.UpdatedAt {
		rem -= s.now - s.match.UpdatedAt
		if rem < 0 {
			rem = 0
		}
	}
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
	return w.b
}

func (s *server) sendMatch(p *player) {
	s.sendRel(p, msgMatch, s.matchPayload())
}

func (s *server) broadcastMatch(except *player) {
	payload := s.matchPayload()
	for _, o := range s.players {
		if o != except {
			s.sendRel(o, msgMatch, payload)
		}
	}
}

func (s *server) onMatch(p *player, payload []byte) {
	if p.ID != s.host {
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
	// Reject sky/staging arena coordinates (e.g. 28, 28, 2801) on arena modes.
	if kind != matchWar && !validServerArena(ax, ay, az) {
		return
	}
	// Monotonic wave/phase protection: while an arena/wave match is active on the
	// server, never let a respawning or newly-promoted host regress the wave number
	// (or regress hold phase on the same wave) backwards; only resetMatch() on team
	// wipe or /mode switch resets the match.
	if s.match.Active && s.match.Kind == kind && kind != matchWar {
		if int32(round) > 0 && int32(round) < s.match.Round {
			s.sendMatch(p)
			return
		}
		if kind == matchHold && int32(round) == s.match.Round && phase < s.match.Phase {
			s.sendMatch(p)
			return
		}
	}
	arenaChanged := s.match.Active && kind != matchWar && dist2(s.match.ArenaX, s.match.ArenaY, ax, ay) > 120*120
	s.match = matchState{
		Active:    true,
		Kind:      kind,
		Phase:     phase,
		Round:     int32(round),
		Loc:       int32(loc),
		ArenaX:    ax,
		ArenaY:    ay,
		ArenaZ:    az,
		TimerMs:   int32(timerMs),
		ScoreA:    int32(scoreA),
		ScoreB:    int32(scoreB),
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
	s.broadcastMatch(p)
}
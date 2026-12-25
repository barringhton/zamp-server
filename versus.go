package main

// PEPL_S checks only the local infected player. Networked attacks use the
// existing HIT message with byte 12 set to 2. A sender cannot choose either
// the class or the damage. Byte 1 is reserved for paused health corrections.
const (
	versusContact  = 2
	versusTank     = 2
	versusHunter   = 3
	versusCharger  = 4
	versusWitch    = 5
	versusInfected = 128
)

type versusStrike struct {
	at     int64
	target uint32
	model  uint16
}

// Short reach on the rendered attacker, plus a small margin on the
// server for the two different views of a moving fight.
func (s *server) versusImpact(p *player, src, dst *entity) (byte, uint16) {
	if s.auto != 4 || !p.sharedSeats || !p.Ready || p.Dead || p.changing || p.Car != 0 ||
		src == nil || src.ID != uint32(p.ID) || src.Kind != kindPed || len(src.State) < pedStateMin ||
		src.State[pedStateFlags]&(versusInfected|pedFlagDead) != versusInfected ||
		dst.Kind != kindPed || dst.Car != 0 || len(dst.State) <= pedStateMin || !p.stream[dst.ID] ||
		dst.State[pedStateFlags]&(versusInfected|pedFlagDead) != 0 || dst.State[len(dst.State)-1] != p.Area ||
		(!dst.isPlayer() && !dst.squadMember()) || dist2(src.X, src.Y, dst.X, dst.Y) > 4*4 ||
		!between(src.Z, dst.Z-2, dst.Z+3) {
		return 0, 0
	}
	last := p.strike
	if last.target != 0 && s.now-last.at < 310 {
		return 0, 0
	}
	var action byte
	var damage uint16
	// ZA 81.9e VariablesSet and Random Survivors Versus. Survivors use
	// their native resistance and impact settings on their own client.
	switch src.Model {
	case 16988:
		action, damage = versusTank, 150
	case 16989:
		// A real survivor can break free. Their Hunter uses the shared
		// pin state, never the NPC-only instant mauling damage.
		if dst.isPlayer() {
			return 0, 0
		}
		action, damage = versusHunter, 500
		if last.model == src.Model && last.target == dst.ID && s.now-last.at < 900 {
			damage = 2800
		}
	case 16991:
		action, damage = versusCharger, 120
	case 16990:
		action, damage = versusWitch, 150
	default:
		return 0, 0
	}
	if !dst.isPlayer() && action != versusHunter {
		damage = 9990
	}
	p.strike = versusStrike{s.now, dst.ID, src.Model}
	return action, damage
}

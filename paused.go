package main

import (
	"encoding/binary"
	"math"
)

// The last owner may still have the only live mission thread, or be sitting
// behind the wheel. While its simulation is stopped, the server resolves
// damage to that vehicle or NPC. Player bodies are never handled here.
type pausedHealth struct {
	hp     float32
	armour byte
}

func entityHealth(kind byte, state []byte) (pausedHealth, bool) {
	switch kind {
	case kindPed:
		hp, ar, ok := pedHealth(state)
		return pausedHealth{float32(hp), ar}, ok
	case kindVeh:
		if len(state) >= vehStateMin {
			v := math.Float32frombits(binary.LittleEndian.Uint32(state[36:]))
			return pausedHealth{v, 0}, v >= 0 && v <= 100000
		}
	}
	return pausedHealth{}, false
}

func (h pausedHealth) put(kind byte, src []byte) []byte {
	state := append([]byte(nil), src...)
	if kind == kindVeh {
		binary.LittleEndian.PutUint32(state[36:], math.Float32bits(h.hp))
	} else {
		binary.LittleEndian.PutUint16(state[pedStateHealth:], uint16(h.hp))
		state[pedStateArmour] = h.armour
		if h.hp == 0 {
			state[pedStateFlags] |= pedFlagDead
		}
	}
	return state
}

// Don't let a delayed SYNC or a repeated NEW undo a kill. Once the live
// owner has acknowledged the reduction, ordinary healing/repairs work again.
func (e *entity) reconcileHealth(state []byte) []byte {
	h := e.pausedHP
	if h == nil {
		return state
	}
	actual, ok := entityHealth(e.Kind, state)
	if !ok {
		return e.State
	}
	if actual.hp <= h.hp+0.01 && actual.armour <= h.armour {
		e.pausedHP = nil
		return state
	}
	h.hp = min(h.hp, actual.hp)
	h.armour = min(h.armour, actual.armour)
	return h.put(e.Kind, state)
}

func (s *server) pausedHit(e *entity, dmg uint16) *pausedHealth {
	if e.isPlayer() {
		return nil
	}
	h, ok := entityHealth(e.Kind, e.State)
	if !ok || h.hp <= 0 {
		return nil
	}
	damage := float32(dmg) / 10
	if e.Kind == kindVeh {
		damage = min(damage, 350)
	} else {
		damage = float32(math.Max(1, math.Round(float64(damage))))
		absorbed := min(damage, float32(h.armour))
		h.armour -= byte(absorbed)
		damage -= absorbed
	}
	h.hp = max(0, h.hp-damage)
	e.pausedHP = nil
	s.world.setState(e, h.put(e.Kind, e.State), max(e.StateAt+1, s.now))
	e.pausedHP = &h
	if e.CarKey != 0 {
		s.rememberWreck(e)
	}
	// No movement heartbeat follows a paused actor's last hit. A reliable
	// terminal sample prevents an immortal copy if a datagram is lost.
	w := wbuf{}
	w.u32(uint32(e.StateAt))
	w.u8(1)
	w.u32(e.ID)
	w.u16(0)
	w.blob(e.State)
	for _, q := range s.players {
		if q.ID != e.Owner && q.stream[e.ID] && !q.AFK {
			s.sendRel(q, msgSync, w.b)
		}
	}
	return &h
}

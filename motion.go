package main

import (
	"encoding/binary"
	"math"
)

// NEW is reliable, but an infected starts running before the sender learns its
// network ID. Remember the original frame for that one binding only. Existing
// clients send no timestamp and continue to use normal ID-based updates.
func (s *server) firstZombieStamp(p *player, key uint32, kind byte, spawn, tail []byte) (int64, uint32) {
	if len(tail) != 4 || kind != kindPed || key == 0 || len(spawn) < 5 || spawn[0] != pedZombie ||
		spawn[4] != 0 || s.world.byKey[ownerKey(p.ID, key)] != 0 {
		return s.now, 0
	}
	stamp := binary.LittleEndian.Uint32(tail)
	age := int64(int32(uint32(s.now) - stamp))
	if stamp == 0 || age < -50 || age > 2000 {
		return s.now, 0
	}
	return s.now - age, stamp
}

// An early SYNC may only update a successfully announced ordinary zombie
// of this player. It cannot create an actor or bypass population limits.
func (s *server) earlyZombie(p *player, b []byte) (uint32, []byte) {
	if len(b) < 8+pedStateMin {
		return 0, nil
	}
	key, stamp := binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])
	age := int32(uint32(s.now) - stamp)
	if key == 0 || stamp == 0 || age < -50 || age > 2000 {
		return 0, nil
	}
	e := s.world.ents[s.world.byKey[ownerKey(p.ID, key)]]
	if e == nil || e.Owner != p.ID || e.Key != key || e.firstStamp != stamp || e.awaitingBody ||
		e.script != nil || e.isPlayer() || e.Kind != kindPed || len(e.Spawn) < 5 ||
		e.Spawn[0] != pedZombie || e.Spawn[4] != 0 {
		return 0, nil
	}
	return e.ID, b[8:]
}

// GTA's instantaneous velocity varies with the phase of a running animation.
// The relay sees updates that may be coalesced or lost on a spectator's link.
// Estimate the stride from accepted positions on the sender's clock, once per
// zombie, and put it in the existing velocity fields of the outgoing copy.
type zombieRun struct {
	vx, vy float32 // metres per second
	ready  bool
}

func runningZombie(b []byte) bool {
	if len(b) < 57 || b[pedStateFlags]&(pedFlagDead|2|8|16|32) != 0 ||
		binary.LittleEndian.Uint32(b[pedStateCar:]) != 0 || binary.LittleEndian.Uint16(b[pedStateHealth:]) == 0 {
		return false
	}
	// Animation slots A/B start at 36/44. Group -2 is a named ZA clip.
	// Exclude a pinned actor, a held frame or a strike layered over a run.
	id := binary.LittleEndian.Uint16(b[38:])
	layer := int16(binary.LittleEndian.Uint16(b[44:]))
	passive := layer == -1 || layer == 0 && binary.LittleEndian.Uint16(b[46:]) == 160
	return len(b) == 57+int(b[52]) && int16(binary.LittleEndian.Uint16(b[36:])) == -2 &&
		id >= 23 && id <= 25 && b[41]&0x80 == 0 && passive
}

func (e *entity) nextRun(b []byte, x, y, z float32, at int64) zombieRun {
	if e.isPlayer() || len(e.Spawn) < 5 || e.Spawn[0] != pedZombie || e.Spawn[4] != 0 {
		return zombieRun{}
	}
	ms := at - e.StateAt
	if ms < 14 || ms > 190 || !runningZombie(b) || !runningZombie(e.State) ||
		b[len(b)-1] != e.State[len(e.State)-1] {
		return zombieRun{}
	}
	dt := float32(ms) / 1000
	vx, vy, vz := (x-e.X)/dt, (y-e.Y)/dt, (z-e.Z)/dt
	v2 := vx*vx + vy*vy
	if v2 < 3*3 || v2 > 13.5*13.5 || vz < -3.5 || vz > 3.5 {
		return zombieRun{}
	}
	p := e.run
	dx, dy := vx-p.vx, vy-p.vy
	if dx*dx+dy*dy > v2*0.25 {
		return zombieRun{vx: vx, vy: vy}
	}
	weight := dt / (dt + 0.075)
	return zombieRun{vx: p.vx + weight*dx, vy: p.vy + weight*dy, ready: true}
}

func (e *entity) writeSyncState(w *wbuf) {
	pos := len(w.b) + 1 // skip the length byte
	w.blob(e.State)
	if !e.run.ready || !runningZombie(e.State) {
		return
	}
	// Velocity on the wire is signed, in 1/10000 units per 20 ms.
	for i, v := range [...]float32{e.run.vx, e.run.vy} {
		raw := int16(math.Round(float64(v) * 200))
		binary.LittleEndian.PutUint16(w.b[pos+23+2*i:], uint16(raw))
	}
}

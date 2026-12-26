package main

import "encoding/binary"

// An entity lives in exactly one game (its owner). Everyone else streams a
// copy. The server keeps the newest state blob and decides who sees what.
type entity struct {
	threat       squadThreat
	run          zombieRun
	firstStamp   uint32 // temporary owner-local reference until the first ordinary SYNC
	ID           uint32
	Owner        uint16
	Key          uint32 // owner-local key
	Kind         byte
	Model        uint16
	Spawn        []byte
	State        []byte
	StateAt      int64 // server time of the newest sample
	SyncSeq      uint16
	HaveSeq      bool
	pausedHP     *pausedHealth
	script       *pausedScript
	awaitingBody bool // ignore the original client's pre-return frames until CLAIM
	X, Y, Z      float32
	Car          uint32 // vehicle netId for kindPed (0 if on foot)
	CarKey       uint64 // assigned by the server when a garage snapshot first references this car
	Trailer      uint32 // attached trailer netId for kindVeh (0 if none)
	// Anchor is non-zero for an entity placed in the world, by a script or
	// a car generator: a trader, a parked car. Every game runs the same
	// scripts on the same shared world, so each places its own one there.
	// The first one announced is the entity; the others are its twins: those
	// games keep their own (their scripts hold its handle) and show it as a
	// copy of this one. When the owner lets go, a twin takes over and nothing
	// disappears.
	Anchor uint32
	Twins  map[uint16]uint32 // player id -> that game's key for its twin
	// Non-nil only until the new zombie owner confirms its local handle.
	adoptionTried map[uint16]bool
	inherited     bool
}

func (e *entity) isPlayer() bool { return e.ID < firstWorldID }

type world struct {
	next  uint32
	ents  map[uint32]*entity
	byKey map[uint64]uint32
}

func newWorld() *world {
	return &world{
		next:  firstWorldID,
		ents:  make(map[uint32]*entity),
		byKey: make(map[uint64]uint32),
	}
}

// How far apart two games place the same thing. Zombie Andreas parks a car
// beside its slot when a copy already stands on it.
const (
	twinRange    = 2.5
	twinRangeCar = 15
)

// The ten guards in a camp keep their slot when they run to an alarm.
// A slot in a different camp, even with the same model, is a different NPC.
func campPlacement(anchor uint32) bool {
	const first = 0x5D7800
	return anchor >= first && anchor < first+16*camps && anchor%16 < 10
}

// PARK_C numbers its slots from 1. Two adjacent slots may roll the same
// model, and a streamed-out local handle may be regenerated before DEL.
func parkingPlacement(anchor uint32) bool {
	return anchor > 0x5F2400 && anchor < 0x5F2400+parks
}

// twinOf finds the placed entity another game announced at this spot that
// owner has no twin of yet, nearest first. If skip is non-nil, entities for
// which skip returns true are ignored.
func (w *world) twinOf(owner uint16, kind byte, model uint16, anchor uint32, x, y, z float32, skip func(*entity) bool) *entity {
	var best *entity
	bestD := float32(twinRange * twinRange)
	if kind == kindVeh {
		bestD = twinRangeCar * twinRangeCar
	} else if kind == kindObject {
		bestD = 0.25 * 0.25
	}
	for _, e := range w.ents {
		if e.Anchor == 0 || e.CarKey != 0 || e.Owner == owner || e.Kind != kind || e.Model != model {
			continue
		}
		if skip != nil && skip(e) {
			continue
		}
		if kind == kindVeh && parkingPlacement(anchor) && parkingPlacement(e.Anchor) {
			if anchor == e.Anchor && dist2(e.X, e.Y, x, y) < twinRangeCar*twinRangeCar && e.Z-z < 5 && z-e.Z < 5 {
				return e
			}
			continue
		}
		if _, ok := e.Twins[owner]; ok {
			continue
		}
		if kind == kindPed && campPlacement(anchor) && campPlacement(e.Anchor) {
			if anchor == e.Anchor && dist2(e.X, e.Y, x, y) < 185*185 && e.Z-z < 40 && z-e.Z < 40 {
				return e
			}
			continue
		}
		if dz := e.Z - z; dz > 3 || dz < -3 || kind == kindObject && (dz > 0.25 || dz < -0.25) {
			continue
		}
		if d := dist2(e.X, e.Y, x, y); d < bestD {
			best, bestD = e, d
		}
	}
	return best
}

func ownerKey(owner uint16, key uint32) uint64 {
	return uint64(owner)<<32 | uint64(key)
}

// register creates or replaces the entity an owner announced under key.
// Key 0 is always the owner's own player ped.
func (w *world) register(owner uint16, key uint32, kind byte, model uint16, spawn, state []byte, now int64) (*entity, bool) {
	k := ownerKey(owner, key)
	if id, ok := w.byKey[k]; ok {
		if e := w.ents[id]; e != nil {
			replaced := e.Kind != kind || e.Model != model || string(e.Spawn) != string(spawn)
			if e.Model != model || e.Kind != kind {
				e.CarKey = 0
				e.pausedHP = nil
			}
			e.Kind, e.Model, e.Spawn = kind, model, spawn
			w.setState(e, state, now)
			e.run = zombieRun{}
			e.firstStamp = 0
			return e, replaced
		}
		delete(w.byKey, k)
	}
	var id uint32
	if key == 0 {
		id = uint32(owner)
	} else {
		for {
			id = w.next
			w.next++
			if w.next == 0 {
				w.next = firstWorldID
			}
			if w.ents[id] == nil {
				break
			}
		}
	}
	e := &entity{ID: id, Owner: owner, Key: key, Kind: kind, Model: model, Spawn: spawn}
	w.setState(e, state, now)
	w.ents[id] = e
	w.byKey[k] = id
	return e, true
}

func (w *world) setState(e *entity, state []byte, now int64) {
	if e.pausedHP != nil {
		state = e.reconcileHealth(state)
	}
	if x, y, z, ok := blobPos(state); ok {
		if e.Kind == kindPed {
			e.run = e.nextRun(state, x, y, z, now)
		}
		e.X, e.Y, e.Z = x, y, z
		e.State = state
		e.StateAt = now
		if e.Kind == kindVeh {
			e.Trailer = vehTrailer(state)
		} else if e.Kind == kindPed {
			if car, _, ok := pedCar(state); ok {
				e.Car = car
			} else {
				e.Car = 0
			}
		}
	}
}

func (w *world) remove(id uint32) *entity {
	e, ok := w.ents[id]
	if !ok {
		return nil
	}
	if w.byKey[ownerKey(e.Owner, e.Key)] == id {
		delete(w.byKey, ownerKey(e.Owner, e.Key))
	}
	e.clearScript()
	delete(w.ents, id)
	return e
}

// heir picks the twin that takes an entity over, nearest to it first, and
// removes it from the twins. ok reports whether there was one.
func (w *world) heir(e *entity, alive func(uint16) (x, y float32, ok bool)) (uint16, uint32, bool) {
	best, bestKey, bestD, found := uint16(0), uint32(0), float32(0), false
	for id, key := range e.Twins {
		x, y, ok := alive(id)
		if !ok {
			delete(e.Twins, id)
			continue
		}
		d := dist2(x, y, e.X, e.Y)
		if !found || d < bestD {
			best, bestKey, bestD, found = id, key, d, true
		}
	}
	if found {
		delete(e.Twins, best)
	}
	return best, bestKey, found
}

func (w *world) owned(owner uint16) []uint32 {
	var out []uint32
	for id, e := range w.ents {
		if e.Owner == owner {
			out = append(out, id)
		}
	}
	return out
}

func (w *world) transfer(e *entity, owner uint16, key uint32) {
	e.run = zombieRun{}
	e.firstStamp = 0
	e.adoptionTried = nil
	e.awaitingBody = false
	if w.byKey[ownerKey(e.Owner, e.Key)] == e.ID {
		delete(w.byKey, ownerKey(e.Owner, e.Key))
	}
	// The game that had it keeps its own body of an anchored entity.
	if e.Anchor != 0 && e.Owner != owner {
		if e.Twins == nil {
			e.Twins = make(map[uint16]uint32)
		}
		e.Twins[e.Owner] = e.Key
	}
	delete(e.Twins, owner)
	e.Owner, e.Key = owner, key
	e.HaveSeq = false
	w.byKey[ownerKey(owner, key)] = e.ID
}

func (w *world) rekey(e *entity, key uint32) {
	if e.Key == key {
		return
	}
	if w.byKey[ownerKey(e.Owner, e.Key)] == e.ID {
		delete(w.byKey, ownerKey(e.Owner, e.Key))
	}
	e.Key = key
	w.byKey[ownerKey(e.Owner, key)] = e.ID
}

func pedCar(state []byte) (uint32, byte, bool) {
	if len(state) < pedStateMin {
		return 0, 0, false
	}
	return binary.LittleEndian.Uint32(state[pedStateCar:]), state[pedStateSeat], true
}

func pedHealth(state []byte) (uint16, byte, bool) {
	if len(state) < pedStateMin {
		return 0, 0, false
	}
	hp := binary.LittleEndian.Uint16(state[pedStateHealth:])
	if state[pedStateFlags]&pedFlagDead != 0 {
		hp = 0
	}
	return hp, state[pedStateArmour], true
}

const (
	vehStateFlags  = 42
	vehStateMin    = 48
	vehFlagDmg     = 32
	vehFlagTurret  = 64
	vehFlagTrailer = 128
)

// vehTrailer extracts the optional attached trailer netId from a vehicle state blob.
func vehTrailer(state []byte) uint32 {
	if len(state) < vehStateMin {
		return 0
	}
	flags := state[vehStateFlags]
	if flags&vehFlagTrailer == 0 {
		return 0
	}
	off := vehStateMin
	if flags&vehFlagDmg != 0 {
		off += 14
	}
	if flags&vehFlagTurret != 0 {
		off += 4
	}
	if len(state) < off+4 {
		return 0
	}
	return binary.LittleEndian.Uint32(state[off:])
}

func dist2(ax, ay, bx, by float32) float32 {
	dx, dy := ax-bx, ay-by
	return dx*dx + dy*dy
}

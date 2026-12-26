package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

// World facts every game shares.
//
// Zombie Andreas builds its world inside each game from random numbers: which
// skin a camp trader has and what he sells, which parking slot holds which
// car. It does that again after every death. The server keeps one copy of
// those SCM globals. A game that has just (re)generated its world takes the
// server's values; afterwards it reports what changes in play (a trader got
// killed, a parked car was taken) and receives what the others change.
//
// Only the definition of the world is listed here. What a game keeps for
// itself (entity handles, "already spawned near me", the player's own
// progress) is never shared: another game's handle names nothing, or the
// wrong thing, in this one.

// Stable wire and save identifier for the 81.9e world layout. Expanding
// the launcher's appended session from 8 to 10 KiB moves mission code
// but no world globals. Both editions use this identifier in state.lua.
const scmSize = 7968232 + 8192

type respawnRule struct {
	When  int32 // value meaning "gone"
	After time.Duration
	Set   int32 // value that brings it back
}

type varGroup struct {
	Name    string
	Base    uint32 // SCM global offset of element 0
	Count   uint16 // int32 elements
	Respawn *respawnRule
}

// Arrays are $Base[0..Count-1], 4 bytes apart. The arrays are declared 20,
// 110 and 15 long and lie 21, 111 and 16 cells apart (0x54, 0x1BC, 0x40),
// but only 15 trader, 110 parking and 15 camp slots are world data: the
// cells after them are the game's own variables (camp audio stream handles
// in $4740 and $5076, flags, a screen timer in $27904). Sharing one of those
// hands another game's handle to this one: CLEO stops the game on it.
const (
	traders = 15
	parks   = 110
	camps   = 15
)

func worldGroups(cfg config) []varGroup {
	traderBack := time.Duration(cfg.TraderRespawnMin) * time.Minute
	campBack := time.Duration(cfg.CampRespawnMin) * time.Minute
	g := []varGroup{
		// Camp traders: position, heading, the area he serves, skin, five stock
		// lists, a roll made with them, his weapon.
		{Name: "trader.x", Base: 0x0F98, Count: traders},
		{Name: "trader.y", Base: 0x0FEC, Count: traders},
		{Name: "trader.z", Base: 0x1040, Count: traders},
		{Name: "trader.heading", Base: 0x1094, Count: traders},
		{Name: "trader.areaX", Base: 0x10E8, Count: traders},
		{Name: "trader.areaY", Base: 0x113C, Count: traders},
		{Name: "trader.model", Base: 0x11E4, Count: traders},
		{Name: "trader.stock1", Base: 0x1238, Count: traders},
		{Name: "trader.stock2", Base: 0x128C, Count: traders},
		{Name: "trader.stock3", Base: 0x12E0, Count: traders},
		{Name: "trader.stock4", Base: 0x1334, Count: traders},
		{Name: "trader.stock5", Base: 0x1388, Count: traders},
		{Name: "trader.roll", Base: 0x13DC, Count: traders},
		{Name: "trader.weapon", Base: 0x1430, Count: traders},
		// 1 once the trader is killed; the camp puts him back.
		{Name: "trader.dead", Base: 0x1484, Count: traders,
			Respawn: &respawnRule{When: 1, After: traderBack, Set: 0}},
		// Parking: slot position, heading, car model (0: no car, or taken),
		// an option flag, colour ranges and colours. 0x6D04 is a countdown each
		// game runs itself and 0x776C doubles as a ped handle array elsewhere.
		{Name: "park.x", Base: 0x629C, Count: parks},
		{Name: "park.y", Base: 0x6458, Count: parks},
		{Name: "park.z", Base: 0x6614, Count: parks},
		{Name: "park.model", Base: 0x698C, Count: parks},
		{Name: "park.heading", Base: 0x6B48, Count: parks},
		{Name: "park.opt", Base: 0x6EC0, Count: parks},
		{Name: "park.colLo", Base: 0x707C, Count: parks},
		{Name: "park.colHi", Base: 0x7238, Count: parks},
		{Name: "park.col1", Base: 0x73F4, Count: parks},
		{Name: "park.col2", Base: 0x75B0, Count: parks},
		// Camps (safehouses): 1 once wiped out ("GAME299"); while it is set
		// the camp spawns nobody and cannot be raided.
		{Name: "camp.dead", Base: 0x57F8, Count: camps,
			Respawn: &respawnRule{When: 1, After: campBack, Set: 0}},
		// Zombie nests (NEST thread): 20 status flags (0/1, never handles).
		{Name: "nest.state", Base: 0xB918, Count: 20},
		// Bandit, army and special bases (ZON_ARM): 1 once cleared/destroyed.
		{Name: "base.bandit", Base: 0xD4DC, Count: 4,
			Respawn: &respawnRule{When: 1, After: campBack, Set: 0}},
		{Name: "base.army", Base: 0xD4F0, Count: 12,
			Respawn: &respawnRule{When: 1, After: campBack, Set: 0}},
		{Name: "base.special", Base: 0x0568, Count: 1,
			Respawn: &respawnRule{When: 1, After: campBack, Set: 0}},
		// Camp/zone capture flags (LOOP3) and faction defeat flags (GME1159/GME1160).
		{Name: "camp.capture", Base: 0xB9F0, Count: camps,
			Respawn: &respawnRule{When: 1, After: campBack, Set: 0}},
		{Name: "faction.state", Base: 0x1AF8, Count: 2,
			Respawn: &respawnRule{When: 2, After: campBack, Set: 0}},
		{Name: "faction.defeated", Base: 0xD4C8, Count: 2,
			Respawn: &respawnRule{When: 1, After: campBack, Set: 0}},
	}
	// Who lives in each camp, rolled per run: a model for each of its ten
	// NPC slots, a weapon for each, and each resident's status (0 alive, 1 dead, 2 gone).
	// Positions, head counts and ped types are fixed in the map; the aggro and
	// raid flags are how this camp feels about the local player, and handles and
	// blips are per game.
	for i, base := range []uint32{0x54E0, 0x5520, 0x5560, 0x55A0, 0x55E0, 0x5620, 0x5660, 0x56A0, 0x56E0, 0x5CB8} {
		g = append(g, varGroup{Name: fmt.Sprintf("camp.model%d", i+1), Base: base, Count: camps})
	}
	for i := 0; i < 10; i++ {
		g = append(g, varGroup{Name: fmt.Sprintf("camp.weapon%d", i+1), Base: 0x59F8 + uint32(i)*0x40, Count: camps})
	}
	for i := 0; i < 10; i++ {
		g = append(g, varGroup{
			Name:    fmt.Sprintf("camp.alive%d", i+1),
			Base:    0x9898 + uint32(i)*0x40,
			Count:   camps,
			Respawn: &respawnRule{When: 1, After: campBack, Set: 0},
		})
	}
	for i := range g {
		if g[i].Respawn != nil && g[i].Respawn.After <= 0 {
			g[i].Respawn = nil
		}
	}
	return g
}

type worldState struct {
	sharedCars         map[uint64]savedVehicle
	escapeMS, escapeAt int64
	escapeRound        uint32
	groups             []varGroup
	vals               map[uint32]int32
	since              map[uint32]int64 // unix ms of the last change
	path               string
	dirty              bool
}

type stateEntry struct {
	Off uint32
	Val int32
}

func newWorldState(groups []varGroup, path string) *worldState {
	ws := &worldState{groups: groups, vals: map[uint32]int32{}, since: map[uint32]int64{}, path: path}
	ws.load()
	return ws
}

func (ws *worldState) shared(off uint32) (*varGroup, bool) {
	for i := range ws.groups {
		g := &ws.groups[i]
		if off >= g.Base && off < g.Base+uint32(g.Count)*4 && (off-g.Base)%4 == 0 {
			return g, true
		}
	}
	return nil, false
}

// set returns whether the value changed.
func (ws *worldState) set(off uint32, v int32, wall int64) bool {
	if old, ok := ws.vals[off]; ok && old == v {
		return false
	}
	ws.vals[off] = v
	ws.since[off] = wall
	ws.dirty = true
	return true
}

// due returns the respawns whose time has come, already applied.
func (ws *worldState) due(wall int64) []stateEntry {
	var out []stateEntry
	for _, g := range ws.groups {
		if g.Respawn == nil {
			continue
		}
		for i := uint32(0); i < uint32(g.Count); i++ {
			off := g.Base + i*4
			v, ok := ws.vals[off]
			if !ok || v != g.Respawn.When || wall-ws.since[off] < g.Respawn.After.Milliseconds() {
				continue
			}
			ws.set(off, g.Respawn.Set, wall)
			out = append(out, stateEntry{off, g.Respawn.Set})
		}
	}
	return out
}

func (ws *worldState) entries() []stateEntry {
	out := make([]stateEntry, 0, len(ws.vals))
	for off, v := range ws.vals {
		out = append(out, stateEntry{off, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Off < out[j].Off })
	return out
}

type stateFile struct {
	SharedCars  map[uint64]savedVehicle `json:"sharedCars,omitempty"`
	EscapeMS    int64                   `json:"escapeMS,omitempty"`
	EscapeRound uint32                  `json:"escapeRound,omitempty"`
	SCM         int                     `json:"scm"`
	Vals        map[string]int32        `json:"vals"`
	Since       map[string]int64        `json:"since"`
}

func (ws *worldState) load() {
	b, err := os.ReadFile(ws.path)
	if err != nil {
		return
	}
	var f stateFile
	// Session.txt is appended after the old program. Every world group
	// uses the same globals, so existing v1.0.3 worlds migrate in place.
	if err := json.Unmarshal(b, &f); err != nil || (f.SCM != scmSize && f.SCM != 7968232) {
		fmt.Println("мир: файл не читается или несовместим", ws.path, f.SCM, err)
		return
	}
	for key, car := range f.SharedCars {
		wreck := car.Health == 0 && properModel(car.Model) && car.Place.valid()
		if key == 0 || !wreck && !car.valid() {
			delete(f.SharedCars, key)
		}
	}
	ws.sharedCars = f.SharedCars
	if f.EscapeMS >= 0 && f.EscapeMS < escapeNewMS {
		ws.escapeMS, ws.escapeRound = f.EscapeMS, f.EscapeRound
	}
	for k, v := range f.Vals {
		off, err := strconv.ParseUint(k, 10, 32)
		if err != nil {
			continue
		}
		if _, ok := ws.shared(uint32(off)); ok {
			ws.vals[uint32(off)] = v
			ws.since[uint32(off)] = f.Since[k]
		}
	}
	fmt.Printf("мир: %d значений из %s\n", len(ws.vals), ws.path)
}

func (ws *worldState) save() {
	if !ws.dirty || ws.path == "" {
		return
	}
	f := stateFile{SharedCars: ws.sharedCars, SCM: scmSize, EscapeMS: ws.escapeMS, EscapeRound: ws.escapeRound, Vals: map[string]int32{}, Since: map[string]int64{}}
	for off, v := range ws.vals {
		k := strconv.FormatUint(uint64(off), 10)
		f.Vals[k] = v
		f.Since[k] = ws.since[off]
	}
	b, err := json.MarshalIndent(f, "", " ")
	if err != nil {
		return
	}
	tmp := ws.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		fmt.Println("мир: не сохранён:", err)
		return
	}
	if err := os.Rename(tmp, ws.path); err != nil {
		fmt.Println("мир: не сохранён:", err)
		return
	}
	ws.dirty = false
}

func (ws *worldState) reset() {
	ws.escapeAt, ws.escapeMS = 0, 0
	ws.sharedCars = nil
	ws.escapeRound++
	ws.vals = map[uint32]int32{}
	ws.since = map[uint32]int64{}
	ws.dirty = true
}

func worldPath(dir, mode, mapName string) string {
	return filepath.Join(dir, fmt.Sprintf("world-%s-%s.json", mode, mapName))
}

func wallMs() int64 { return time.Now().UnixMilli() }

// --- wire ---------------------------------------------------------------------

// STATEDEF: u32 scm size, u8 groups, then per group str name, u32 base,
// u16 count.
func (s *server) stateDefPayload() []byte {
	w := wbuf{}
	w.u32(scmSize)
	w.u8(byte(len(s.state.groups)))
	for _, g := range s.state.groups {
		w.str(g.Name, maxName)
		w.u32(g.Base)
		w.u16(g.Count)
	}
	// A new client can request a barrier after its last seed chunk.
	// Older games stop parsing after the list of groups.
	w.u8(stateSeedAck)
	return w.b
}

// STATE: u8 flags, u16 n, n x (u32 offset, i32 value).
// Server to game: stateSnapStart / stateSnapEnd frame a full copy;
// stateReset asks for a new seed. Game to server: stateSeed offers values
// for whatever the world does not have yet.
const (
	stateSnapStart = 1
	stateSnapEnd   = 2
	stateReset     = 4
	stateSeed      = 1
	stateSeedAck   = 8
)

func (s *server) sendState(p *player, flags byte, es []stateEntry) {
	const per = (maxDatagram - hdrLen - 2 - 3) / 8
	if len(es) == 0 {
		if flags != 0 {
			w := wbuf{}
			w.u8(flags)
			w.u16(0)
			s.sendRel(p, msgState, w.b)
		}
		return
	}
	for i := 0; i < len(es); i += per {
		j := i + per
		if j > len(es) {
			j = len(es)
		}
		f := byte(0)
		if i == 0 {
			f |= flags & (stateSnapStart | stateReset)
		}
		if j == len(es) {
			f |= flags & stateSnapEnd
		}
		w := wbuf{}
		w.u8(f)
		w.u16(uint16(j - i))
		for _, e := range es[i:j] {
			w.u32(e.Off)
			w.u32(uint32(e.Val))
		}
		s.sendRel(p, msgState, w.b)
	}
}

func (s *server) sendWorld(p *player) {
	s.sendRel(p, msgStateDef, s.stateDefPayload())
	s.sendState(p, stateSnapStart|stateSnapEnd, s.state.entries())
}

func (s *server) onState(p *player, payload []byte) {
	r := rbuf{b: payload}
	flags, ok1 := r.u8()
	n, ok2 := r.u16()
	if !ok1 || !ok2 || len(r.b) != 8*int(n) {
		return
	}
	seed := flags&stateSeed != 0
	wall := wallMs()
	var out []stateEntry
	var reconcile []stateEntry
	for i := 0; i < int(n); i++ {
		off, ok1 := r.u32()
		v, ok2 := r.u32()
		if !ok1 || !ok2 {
			break
		}
		group, shared := s.state.shared(off)
		if !shared {
			continue
		}
		// PARK_C randomizes coordinates on startup. A later arrival must
		// not move the parking spot of a running world. Its occupant can
		// still be taken, destroyed or replaced by a mission.
		fixed := group.Name == "park.x" || group.Name == "park.y" || group.Name == "park.z" || group.Name == "park.heading"
		if old, have := s.state.vals[off]; have && (seed || fixed) {
			if old != int32(v) {
				reconcile = append(reconcile, stateEntry{off, old})
			}
			continue
		}
		if s.state.set(off, int32(v), wall) {
			out = append(out, stateEntry{off, int32(v)})
		}
	}
	if len(reconcile) > 0 {
		s.sendState(p, 0, reconcile)
	}
	// The reliable channel delivers every correction before this marker.
	// Two first-time visitors may both have rolled a world during loading.
	if seed && flags&stateSeedAck != 0 {
		s.sendState(p, stateSeedAck, nil)
	}
	if len(out) == 0 {
		return
	}
	for _, o := range s.players {
		if o != p {
			s.sendState(o, 0, out)
		}
	}
}

func (s *server) stateTick() {
	if due := s.state.due(wallMs()); len(due) > 0 {
		for _, g := range s.state.groups {
			n := 0
			for _, e := range due {
				if e.Off >= g.Base && e.Off < g.Base+uint32(g.Count)*4 {
					n++
				}
			}
			if n > 0 {
				fmt.Printf("мир: %s вернулось %d\n", g.Name, n)
			}
		}
		for _, p := range s.players {
			s.sendState(p, 0, due)
		}
	}
	if s.tickN%uint32(s.cfg.TickRate*10) == 0 {
		s.state.save()
		s.inv.save()
	}
}

// switchWorld saves the current world and loads the one of mode/map.
func (s *server) switchWorld() {
	if s.state != nil {
		s.state.save()
	}
	s.state = newWorldState(worldGroups(s.cfg), worldPath(s.dataDir, s.mode, s.mapName))
}

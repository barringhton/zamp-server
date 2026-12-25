package main

// Survival / Escape carry their native garage and recruited SURVVER slots
// between sessions. No GTA handles, pointers or client-local player ids go
// into the save. Car numbers refer to slots in this snapshot (one-based).
import (
	"bytes"
	"encoding/binary"
	"math/rand"
)

const (
	msgParty      = 39
	partyChunk    = 1080
	maxPartyParts = 3
	personalCars  = 5
)

type savedPlace struct {
	X, Y, Z, Heading float32
}

type savedSeat struct {
	Car, Seat byte // 0 = on foot, otherwise Seat 0 is the driver
}

type companion struct {
	Model uint16
	// Fixed length strings from the original GXT editor (in game encoding).
	Name             [16]byte
	Special          [8]byte
	Place            savedPlace
	HP, Armour       float32
	At               savedSeat
	Stay, Bleeding   byte
	Satiety          uint16
	Hunger, TeamTime uint32
	Items            [7]uint16
	CanFuel          float32
	Weapon, Melee    byte
	Reserve          uint32
	Active           byte
	Guns             [13]loadoutSlot
}

type trunkGun struct {
	ID   byte
	Ammo uint32
}

type savedVehicle struct {
	Model                         uint16
	Place                         savedPlace
	Right, Forward                [3]float32
	Health, Fuel                  float32
	Colors                        [4]byte
	Extras                        [2]byte
	Lock, Running, Flags, FuelSet byte
	Engine                        byte
	Wheels                        [4]byte
	Doors, Open                   [6]byte
	Lights, Panels                uint32
	Storage, Hydraulics           byte
	EnginePower, CanFuel          float32
	Items                         [7]uint16
	Guns                          [4]trunkGun
	Upgrades                      [15]uint16
	Plate                         [8]byte
	Paintjob                      byte   // 0=body color, 1..4=paintjob index+1
	NetID                         uint32 `json:"-"`
}

type partyHeader struct {
	Player   savedSeat
	Heading  float32
	GasCan   byte
	CanFuel  float32
	Special  [8]byte
	Members  byte
	Vehicles uint16
}

type partySave struct {
	partyHeader
	Crew [5]companion
	// Slots 1..5 are personal. Extra slots cover an unsaved ride and any
	// other vehicle a member is occupying, with shared occupants deduplicated.
	Cars [personalCars + 1 + 5]savedVehicle
}

func between(x, lo, hi float32) bool { return x >= lo && x <= hi }
func (p savedPlace) valid() bool {
	return between(p.X, -20000, 20000) && between(p.Y, -20000, 20000) && between(p.Z, -500, 3000) && between(p.Heading, -361, 361)
}
func properModel(m uint16) bool {
	return m >= 400 && m <= 611 || m == 1699 || m >= 15240 && m <= 15599 || m >= 18024 && m <= 18043 || m >= 19110 && m <= 19129
}
func (v *savedVehicle) valid() bool {
	if v.Paintjob > 4 || !properModel(v.Model) || !v.Place.valid() || !between(v.Health, 1, 100000) || !between(v.Fuel, 0, 10000) || !between(v.EnginePower, -100000, 100000) || !between(v.CanFuel, 0, 10000) || v.Lock > 10 || v.Running&^0x51 != 0 || v.FuelSet > 1 || v.Storage > 2 || v.Hydraulics > 1 {
		return false
	}
	var a, b, dot float32
	for i, x := range v.Right {
		y := v.Forward[i]
		a += x * x
		b += y * y
		dot += x * y
	}
	if !between(a, 0.94, 1.06) || !between(b, 0.94, 1.06) || !between(dot, -0.06, 0.06) {
		return false
	}
	for _, c := range v.Plate {
		if c != 0 && c != ' ' && c != '_' && c != '-' && !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	for _, d := range v.Doors {
		if d > 4 {
			return false
		}
	}
	for _, d := range v.Wheels {
		if d > 3 {
			return false
		}
	}
	for _, n := range v.Items {
		if n > 9999 {
			return false
		}
	}
	for _, g := range v.Guns {
		if g.Ammo > 99999 {
			return false
		}
	}
	for _, m := range v.Upgrades {
		if m != 0 && (m < 1000 || m > 1193) {
			return false
		}
	}
	return true
}

func validSpecial(s [8]byte) bool {
	for _, c := range s {
		if !(c == 0 || c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}
func (m *companion) valid() bool {
	if !between(m.CanFuel, 0, 25) || m.Model >= 32768 || m.Model >= 400 && m.Model <= 611 || !validSpecial(m.Special) || !m.Place.valid() || !between(m.HP, 0.001, 100000) || !between(m.Armour, 0, 10000) || m.Stay > 1 || m.Bleeding > 1 || m.Satiety > 10000 || m.Hunger > 2147483647 || m.TeamTime > 2147483647 || m.Active >= 13 || m.Reserve > 99999 {
		return false
	}
	for _, c := range m.Name {
		if c != 0 && c < 32 || c == '~' {
			return false
		}
	}
	for _, n := range m.Items {
		if n > 9999 {
			return false
		}
	}
	for _, g := range m.Guns {
		if g.Ammo > 99999 || uint32(g.Clip) > g.Ammo {
			return false
		}
	}
	return true
}
func (v *partySave) valid() bool {
	if v.Members >= 1<<len(v.Crew) || v.Vehicles >= 1<<len(v.Cars) || !validSpecial(v.Special) || !between(v.Heading, -361, 361) || v.GasCan > 1 || !between(v.CanFuel, 0, 10000) {
		return false
	}
	var seats [11]uint16
	take := func(s savedSeat) bool {
		if s.Car == 0 {
			return s.Seat == 0
		}
		n := s.Car - 1
		if int(n) >= len(seats) || s.Seat > 8 || v.Vehicles&(1<<n) == 0 || seats[n]&(1<<s.Seat) != 0 {
			return false
		}
		seats[n] |= 1 << s.Seat
		return true
	}
	if !take(v.Player) {
		return false
	}
	for i := range v.Crew {
		if v.Members&(1<<i) != 0 && (!v.Crew[i].valid() || !take(v.Crew[i].At)) {
			return false
		}
	}
	for i := range v.Cars {
		if v.Vehicles&(1<<i) != 0 && (!v.Cars[i].valid() || i >= personalCars && seats[i] == 0) {
			return false
		}
	}
	return true
}

// Fixed-width records, with a mask to omit empty slots. The largest
// possible transfer is less than three ordinary MTU-safe packets.
func (v *partySave) bytes() []byte {
	var b bytes.Buffer
	write := func(x any) { _ = binary.Write(&b, binary.LittleEndian, x) }
	write(v.partyHeader)
	for i := range v.Crew {
		if v.Members&(1<<i) != 0 {
			write(v.Crew[i])
		}
	}
	for i := range v.Cars {
		if v.Vehicles&(1<<i) != 0 {
			write(v.Cars[i])
		}
	}
	return b.Bytes()
}
func (v *partySave) read(data []byte) bool {
	b := bytes.NewReader(data)
	read := func(x any) bool { return binary.Read(b, binary.LittleEndian, x) == nil }
	if !read(&v.partyHeader) {
		return false
	}
	for i := range v.Crew {
		if v.Members&(1<<i) != 0 && !read(&v.Crew[i]) {
			return false
		}
	}
	for i := range v.Cars {
		if v.Vehicles&(1<<i) != 0 && !read(&v.Cars[i]) {
			return false
		}
	}
	return b.Len() == 0 && v.valid()
}

type partyTransfer struct {
	seq         uint32
	count, mask byte
	chunks      [maxPartyParts][]byte
}

func (s *server) sendParty(p *player) {
	if !p.profile.HasParty || !p.profile.Party.valid() {
		return
	}
	data := p.profile.Party.bytes()
	count := byte((len(data) + partyChunk - 1) / partyChunk)
	for i := byte(0); i < count; i++ {
		w := wbuf{}
		w.u32(p.profileVersion)
		w.u32(0)
		w.u8(i)
		w.u8(count)
		start := int(i) * partyChunk
		w.b = append(w.b, data[start:min(start+partyChunk, len(data))]...)
		s.sendRel(p, msgParty, w.b)
	}
}

func (s *server) onParty(p *player, data []byte) {
	if s.accounts == nil || !hasGarage(p.playMode) || !p.profileReady || p.extracted || p.Dead || (!p.Ready && !(p.changing && p.wasReady)) || p.HP == 0 || p.SpecTarget != 0 || p.Area != 0 || len(data) <= 10 || len(data) > partyChunk+10 {
		return
	}
	r := rbuf{b: data}
	version, _ := r.u32()
	seq, _ := r.u32()
	index, _ := r.u8()
	count, _ := r.u8()
	final := count&0x80 != 0
	count &= 0x7f
	t := &p.transfer
	if version != p.profileVersion || seq == 0 || seq <= p.partySeq || seq < t.seq || count > maxPartyParts || index >= count || (index+1 < count && len(r.b) != partyChunk) {
		return
	}
	if !final && s.now-p.partyAt < 750 && p.partySeq != 0 {
		return
	}
	if seq != t.seq {
		*t = partyTransfer{seq: seq, count: count}
	}
	if t.count != count || t.mask&(1<<index) != 0 {
		return
	}
	t.chunks[index] = bytes.Clone(r.b)
	t.mask |= 1 << index
	if t.mask != (1<<count)-1 {
		return
	}
	var next partySave
	ok := next.read(bytes.Join(t.chunks[:count], nil))
	*t = partyTransfer{}
	if !ok {
		return
	}
	p.partySeq, p.partyAt = seq, s.now
	// The can belongs to the revisioned backpack. Crew and vehicle
	// snapshots may have been taken before the last item transfer.
	if p.InvKnown {
		next.GasCan, next.CanFuel = p.profile.Party.GasCan, p.profile.Party.CanFuel
	}
	s.linkRides(p, &next)
	if p.profile.HasParty && next == p.profile.Party {
		return
	}
	p.profile.Party = next
	p.profile.HasParty = true
	if car := next.Player.Car; car != 0 {
		v := next.Cars[car-1].Place
		if dist2(p.X, p.Y, v.X, v.Y) < 100*100 {
			p.profile.X, p.profile.Y, p.profile.Z, p.profile.Saved = v.X, v.Y, v.Z, true
		}
	}
	p.queueProfile()
}

// CarKeys never come from the client. A snapshot can identify a current
// network entity, but only through an owned vehicle, a shared twin or the
// player's observed seat. Network ids are scoped to this server process.
func (s *server) linkRides(p *player, next *partySave) {
	var keys [11]uint64
	for i, v := range next.Cars {
		if next.Vehicles&(1<<i) == 0 {
			continue
		}
		old := p.profile.Party.Cars[i]
		oldKey := p.profile.CarKeys[i]
		if old.Model != v.Model || old.Plate != v.Plate {
			oldKey = 0
		}
		e := s.world.ents[v.NetID]
		if !p.changing && e != nil && e.Kind == kindVeh && e.Model == v.Model && dist2(e.X, e.Y, v.Place.X, v.Place.Y) < 100*100 {
			_, twin := e.Twins[p.ID]
			if e.Owner == p.ID || twin || (oldKey != 0 && e.CarKey == oldKey && p.stream[e.ID]) || (e.ID == p.Car && dist2(p.X, p.Y, e.X, e.Y) < 50*50) {
				if e.CarKey == 0 {
					if oldKey != 0 && s.activeRide(oldKey) == nil {
						e.CarKey = oldKey
					} else {
						e.CarKey = rand.Uint64() | 1
					}
				}
				keys[i] = e.CarKey
				s.rememberRide(p, e, v)
				continue
			}
		}
		// When C_SAVE parks the vehicle beyond streaming distance there
		// is no live entity. Preserve its identity with the parked record.
		keys[i] = oldKey
		next.Cars[i].NetID = 0
	}
	p.profile.CarKeys = keys
}

func (s *server) activeRide(key uint64) *entity {
	if key != 0 {
		for _, e := range s.world.ents {
			if e.Kind == kindVeh && e.CarKey == key {
				return e
			}
		}
	}
	return nil
}

// A shared ride can move after a passenger logs off. Remember only cars
// that actually acquired another player. Private trunks live in profiles.
func (s *server) rememberRide(p *player, e *entity, sample savedVehicle) {
	if s.state == nil || e.CarKey == 0 {
		return
	}
	old, tracked := s.state.sharedCars[e.CarKey]
	if tracked && old.Health == 0 {
		return
	}
	if !tracked && !s.hasGaragePeer(e, p) && s.occupantExcept(e.ID, p.ID) == nil && !(p.Car == e.ID && p.ID != e.Owner) {
		return
	}
	if e.Owner != p.ID {
		if tracked {
			return
		}
		if driver, ok := s.driverSnapshot(e); ok {
			sample = driver
		}
	}
	sample.NetID = 0
	sample.Items, sample.Guns = [7]uint16{}, [4]trunkGun{}
	sample.Storage, sample.CanFuel = 0, 0
	if tracked && old == sample {
		return
	}
	if s.state.sharedCars == nil {
		s.state.sharedCars = make(map[uint64]savedVehicle)
	}
	s.state.sharedCars[e.CarKey] = sample
	s.state.dirty = true
}

// The five C_SAVE slots are personal. The other slots are temporary
// references to vehicles occupied by this player or a follower.
func (p *player) hasGarageCar(e *entity) bool {
	if !p.sharedSeats || e.Kind != kindVeh || e.CarKey == 0 || !p.profile.HasParty {
		return false
	}
	for i, key := range p.profile.CarKeys[:personalCars] {
		if key == e.CarKey && p.profile.Party.Vehicles&(1<<i) != 0 && p.profile.Party.Cars[i].Model == e.Model {
			return true
		}
	}
	return false
}

func (s *server) hasGaragePeer(e *entity, p *player) bool {
	for _, q := range s.players {
		if q != p && q.hasGarageCar(e) {
			return true
		}
	}
	return false
}

// A borrowed vehicle should return to a live garage when its last
// occupant quits. Unrelated bystanders get no control of a saved car.
func (s *server) returnLoan(e *entity, from *player) bool {
	if e.Kind != kindVeh || e.CarKey == 0 {
		return false
	}
	if h, ok := entityHealth(e.Kind, e.State); !ok || h.hp <= 0 {
		return false
	}
	var heir *player
	for _, q := range s.players {
		if q == from || !q.Ready || q.Dead || q.changing || !q.stream[e.ID] || !q.hasGarageCar(e) {
			continue
		}
		if heir == nil || (heir.AFK && !q.AFK) || (heir.AFK == q.AFK && q.ID < heir.ID) {
			heir = q
		}
	}
	if heir == nil {
		return false
	}
	key := uint32(0x7F000000) | e.ID
	if k, ok := e.Twins[heir.ID]; ok {
		key = k
	}
	s.handOffTo(e, heir, key)
	return true
}

// Retain the last position of a destroyed shared car. Another profile
// can still reference its old seat after a long absence or server restart.
func (s *server) rememberWreck(e *entity) {
	if s.state == nil || e.CarKey == 0 || e.Kind != kindVeh || len(e.State) < vehStateMin ||
		binary.LittleEndian.Uint32(e.State[36:]) != 0 {
		return
	}
	car, seen := s.state.sharedCars[e.CarKey]
	if !seen || car.Health == 0 || car.Model != e.Model {
		return
	}
	pos := savedPlace{X: e.X, Y: e.Y, Z: e.Z}
	if !pos.valid() {
		pos = car.Place
	}
	s.state.sharedCars[e.CarKey] = savedVehicle{Model: e.Model, Place: pos}
	s.state.dirty = true
}

func (s *server) driverSnapshot(e *entity) (savedVehicle, bool) {
	if owner := s.byID[e.Owner]; owner != nil && !owner.changing {
		for n, key := range owner.profile.CarKeys {
			if key != e.CarKey {
				continue
			}
			car := owner.profile.Party.Cars[n]
			if car.Model == e.Model && car.valid() {
				return car, true
			}
		}
	}
	return savedVehicle{}, false
}

// Prefer live occupants to saved seats. A player or follower returning to
// an occupied seat is put beside the car without moving anyone already in it.
func (s *server) currentRides(p *player) {
	v := &p.profile.Party
	var moved *savedVehicle
	for i, key := range p.profile.CarKeys {
		if key == 0 || v.Vehicles&(1<<i) == 0 {
			continue
		}
		car := &v.Cars[i]
		old := car.Place
		var taken [9]bool
		var latest savedVehicle
		var ok bool
		if s.state != nil {
			latest, ok = s.state.sharedCars[key]
		}
		wreck := ok && latest.Model == car.Model && latest.Health == 0
		e := s.activeRide(key)
		if wreck {
			for k := range taken {
				taken[k] = true
			}
		} else if e != nil && e.Model == car.Model && (savedPlace{X: e.X, Y: e.Y, Z: e.Z}).valid() {
			if driver, found := s.driverSnapshot(e); found {
				latest, ok = driver, true
			}
			if !ok || latest.Model != e.Model {
				latest = *car
			}
			latest.NetID = e.ID
			latest.Place.X, latest.Place.Y, latest.Place.Z = e.X, e.Y, e.Z
			for _, o := range s.players {
				if o == p || o.changing || !o.Ready || o.Dead {
					continue
				}
				if o.Car == e.ID && o.Seat < 9 {
					taken[o.Seat] = true
				}
				if !o.profile.HasParty {
					continue
				}
				for j, m := range o.profile.Party.Crew {
					if o.profile.Party.Members&(1<<j) != 0 && m.At.Car > 0 && int(m.At.Car) <= len(o.profile.CarKeys) &&
						o.profile.CarKeys[m.At.Car-1] == key && m.At.Seat < 9 {
						taken[m.At.Seat] = true
					}
				}
			}
		} else if !ok || latest.Model != car.Model {
			continue
		}
		latest.Items, latest.Guns, latest.Storage, latest.CanFuel = car.Items, car.Guns, car.Storage, car.CanFuel
		*car = latest
		place := func(at *savedSeat, target *savedPlace, offset float32) {
			if int(at.Car) != i+1 {
				return
			}
			*target = car.Place
			if taken[at.Seat] {
				*at = savedSeat{}
				target.X += 3
				target.Y += offset
				target.Z += 0.5
			}
		}
		if int(v.Player.Car) == i+1 {
			if dist2(old.X, old.Y, car.Place.X, car.Place.Y) > 25 || !between(car.Place.Z-old.Z, -5, 5) {
				moved = car
			}
			var pos savedPlace
			place(&v.Player, &pos, 0)
			p.profile.X, p.profile.Y, p.profile.Z = pos.X, pos.Y, pos.Z
		}
		inUse := int(v.Player.Car) == i+1
		for n := range v.Crew {
			if v.Members&(1<<n) == 0 {
				continue
			}
			m := &v.Crew[n]
			place(&m.At, &m.Place, float32(n+1))
			inUse = inUse || int(m.At.Car) == i+1
		}
		if wreck || !inUse && i >= personalCars {
			if moved == car {
				moved = &latest
			}
			v.Vehicles &^= 1 << i
			p.profile.CarKeys[i] = 0
			v.Cars[i] = savedVehicle{}
		}
	}
	if moved == nil {
		return
	}
	// A following NPC left kilometers behind immediately hits SURVVER's
	// abandonment timer. Regroup distant followers at the car only if the
	// player rejoined a ride that moved. Parked and waiting NPCs stay put.
	for i := range v.Crew {
		m := &v.Crew[i]
		if v.Members&(1<<i) == 0 || m.At.Car != 0 || m.Stay != 0 {
			continue
		}
		t := &m.Place
		if dist2(t.X, t.Y, moved.Place.X, moved.Place.Y) < 60*60 && between(t.Z-moved.Place.Z, -10, 10) {
			continue
		}
		side := float32(3)
		if i%2 == 0 {
			side = -side
		}
		ahead := float32(i/2)*1.5 - 1.5
		t.X = moved.Place.X + side*moved.Right[0] + ahead*moved.Forward[0]
		t.Y = moved.Place.Y + side*moved.Right[1] + ahead*moved.Forward[1]
		t.Z = moved.Place.Z + 1
	}
}

func (p *player) savedEntity(e *entity) bool {
	if e.squadMember() {
		return p.profile.HasParty && p.profile.Party.Members != 0
	}
	if e.Kind == kindVeh && e.CarKey != 0 {
		for _, key := range p.profile.CarKeys {
			if key == e.CarKey {
				return true
			}
		}
	}
	return false
}

// Keep personal trunk items and the exact seats. The shared vehicle may
// have travelled while this passenger's client was in the pause menu.
func (s *server) savePassenger(p *player, e *entity) {
	v := &p.profile.Party
	n := int(v.Player.Car) - 1
	if !p.profileReady || !p.profile.HasParty || p.changing || p.Area != 0 || n < 0 || n >= len(v.Cars) ||
		e.CarKey == 0 || p.profile.CarKeys[n] != e.CarKey || v.Player.Seat != p.Seat || v.Cars[n].Model != e.Model {
		return
	}
	old := v.Cars[n]
	next := old
	if driver, ok := s.driverSnapshot(e); ok {
		next = driver
		next.Items, next.Guns, next.Storage, next.CanFuel = old.Items, old.Guns, old.Storage, old.CanFuel
	}
	next.NetID = e.ID
	next.Place.X, next.Place.Y, next.Place.Z = e.X, e.Y, e.Z
	if next == old || !next.valid() {
		return
	}
	v.Cars[n] = next
	p.profile.X, p.profile.Y, p.profile.Z, p.profile.Saved = e.X, e.Y, e.Z, true
	for i := range v.Crew {
		if v.Members&(1<<i) != 0 && v.Crew[i].At.Car == v.Player.Car {
			v.Crew[i].Place = next.Place
		}
	}
	p.queueProfile()
}

package main

import (
	"encoding/binary"
	"errors"
	"math"
)

// Wire format, little-endian. Every datagram starts with a 12-byte header.
//
//	0  u16 magic   0x415A ('Z','A')
//	2  u8  version
//	3  u8  type    bit 0x80: reliable, payload starts with u16 ordered sequence
//	4  u16 seq     transport sequence, one per datagram
//	6  u16 ack     newest transport seq received from the peer
//	8  u32 ackBits bit i set when (ack-i) was received
const (
	magic       = 0x415A
	version     = 2
	hdrLen      = 12
	relFlag     = 0x80
	maxDatagram = 1200
	maxNick     = 24
	maxChat     = 144
	maxName     = 48
)

const (
	msgAck     = 0
	msgHello   = 1
	msgWelcome = 2
	msgBye     = 3
	msgSync    = 4
	msgChat    = 5
	msgJoin    = 6
	msgLeave   = 7
	msgNew     = 8
	msgDel     = 9
	msgBind    = 10
	msgPing    = 11
	msgPong    = 12
	msgOwner   = 13
	msgSpawn   = 14
	msgClaim   = 15
	msgQuery   = 16
	msgInfo    = 17
	msgTime    = 18
	msgTake    = 19
	msgHit     = 20
	msgEvent   = 21
	msgRcon    = 22
	msgRconOut = 23
	// Keep 24 and 25 unused. Older clients used these for development.
	msgKick     = 26
	msgMode     = 27
	msgState    = 28
	msgStateDef = 29
	msgTwin     = 30
	msgGroup    = 31
	msgStatus   = 32
	msgCamp     = 33
	msgInv      = 34
	msgGive     = 35
	msgMatch    = 36
	msgAfk      = 37
)

const (
	kindPed    = 1
	kindVeh    = 2
	kindPickup = 3
	kindObject = 4
)

// Common ped prefix. The optional ZA run estimator in motion.go also
// checks the length and animation slots of the extended layout.
//
//	0  f32x3 position
//	12 u32   vehicle netId (0 on foot)
//	16 u8    seat (0 driver, 1.. passenger)
//	17 u16   health
//	19 u8    armour
//	20 u8    flags (1 dead)
const (
	pedStateCar    = 12
	pedStateSeat   = 16
	pedStateHealth = 17
	pedStateArmour = 19
	pedStateFlags  = 20
	pedStateMin    = 21
	pedFlagDead    = 1
)

// Players own entity ids 1..firstWorldID-1, equal to the player id.
const firstWorldID = 1024

type header struct {
	Type    byte
	Seq     uint16
	Ack     uint16
	AckBits uint32
}

func encode(h header, payload []byte) []byte {
	b := make([]byte, hdrLen+len(payload))
	binary.LittleEndian.PutUint16(b[0:2], magic)
	b[2] = version
	b[3] = h.Type
	binary.LittleEndian.PutUint16(b[4:6], h.Seq)
	binary.LittleEndian.PutUint16(b[6:8], h.Ack)
	binary.LittleEndian.PutUint32(b[8:12], h.AckBits)
	copy(b[hdrLen:], payload)
	return b
}

var errShort = errors.New("short")
var errMagic = errors.New("magic")

// decode accepts any version so the v1 launcher query still gets an answer.
func decode(b []byte) (header, []byte, byte, error) {
	if len(b) < hdrLen {
		return header{}, nil, 0, errShort
	}
	if binary.LittleEndian.Uint16(b[0:2]) != magic {
		return header{}, nil, 0, errMagic
	}
	h := header{
		Type:    b[3],
		Seq:     binary.LittleEndian.Uint16(b[4:6]),
		Ack:     binary.LittleEndian.Uint16(b[6:8]),
		AckBits: binary.LittleEndian.Uint32(b[8:12]),
	}
	return h, b[hdrLen:], b[2], nil
}

type wbuf struct{ b []byte }

func (w *wbuf) u8(v byte)    { w.b = append(w.b, v) }
func (w *wbuf) u16(v uint16) { w.b = binary.LittleEndian.AppendUint16(w.b, v) }
func (w *wbuf) u32(v uint32) { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *wbuf) f32(v float32) {
	w.u32(math.Float32bits(v))
}
func (w *wbuf) str(s string, max int) {
	if len(s) > max {
		s = s[:max]
	}
	w.u8(byte(len(s)))
	w.b = append(w.b, s...)
}
func (w *wbuf) str16(s string) {
	if len(s) > 60000 {
		s = s[:60000]
	}
	w.u16(uint16(len(s)))
	w.b = append(w.b, s...)
}
func (w *wbuf) blob(b []byte) {
	if len(b) > 255 {
		b = b[:255]
	}
	w.u8(byte(len(b)))
	w.b = append(w.b, b...)
}

type rbuf struct{ b []byte }

func (r *rbuf) need(n int) bool { return len(r.b) >= n }
func (r *rbuf) u8() (byte, bool) {
	if !r.need(1) {
		return 0, false
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v, true
}
func (r *rbuf) u16() (uint16, bool) {
	if !r.need(2) {
		return 0, false
	}
	v := binary.LittleEndian.Uint16(r.b)
	r.b = r.b[2:]
	return v, true
}
func (r *rbuf) u32() (uint32, bool) {
	if !r.need(4) {
		return 0, false
	}
	v := binary.LittleEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v, true
}
func (r *rbuf) f32() (float32, bool) {
	v, ok := r.u32()
	if !ok {
		return 0, false
	}
	f := math.Float32frombits(v)
	if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
		return 0, false
	}
	return f, true
}
func (r *rbuf) str(max int) (string, bool) {
	n, ok := r.u8()
	if !ok || int(n) > max || !r.need(int(n)) {
		return "", false
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s, true
}
func (r *rbuf) str16() (string, bool) {
	n, ok := r.u16()
	if !ok || !r.need(int(n)) {
		return "", false
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s, true
}
func (r *rbuf) blob() ([]byte, bool) {
	n, ok := r.u8()
	if !ok || !r.need(int(n)) {
		return nil, false
	}
	b := append([]byte(nil), r.b[:n]...)
	r.b = r.b[n:]
	return b, true
}

func blobPos(b []byte) (x, y, z float32, ok bool) {
	if len(b) < 12 {
		return 0, 0, 0, false
	}
	x = math.Float32frombits(binary.LittleEndian.Uint32(b[0:]))
	y = math.Float32frombits(binary.LittleEndian.Uint32(b[4:]))
	z = math.Float32frombits(binary.LittleEndian.Uint32(b[8:]))
	for _, v := range []float32{x, y, z} {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) || v < -30000 || v > 30000 {
			return 0, 0, 0, false
		}
	}
	return x, y, z, true
}

func setBlobPos(b []byte, x, y, z float32) {
	if len(b) < 12 {
		return
	}
	binary.LittleEndian.PutUint32(b[0:], math.Float32bits(x))
	binary.LittleEndian.PutUint32(b[4:], math.Float32bits(y))
	binary.LittleEndian.PutUint32(b[8:], math.Float32bits(z))
}

func cleanText(s string, max int) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r < 32 || r == 127 {
			continue
		}
		out = append(out, r)
		if len(out) >= max {
			break
		}
	}
	return string(out)
}

func cleanNick(s string) string {
	n := cleanText(s, maxNick)
	if n == "" {
		return "Survivor"
	}
	return n
}

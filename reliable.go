package main

import (
	"encoding/binary"
	"sort"
)

// Session layer over UDP. Every datagram carries a transport seq and acks.
// Reliable messages also carry an ordered sequence. An independent hit
// on an existing zombie may be consumed early, exactly once.
// A lost reliable message is resent under a fresh transport seq, so the
// 32-bit ack window never falls behind it.

type relOut struct {
	typ     byte
	body    []byte // ordered seq + payload
	sentAt  int64
	firstAt int64
}

type delivered struct {
	typ     byte
	payload []byte
}

type session struct {
	localSeq   uint16
	remoteSeq  uint16
	recvBits   uint32
	haveRemote bool

	outR    uint16
	pending map[uint16]*relOut
	sentR   map[uint16]uint16 // transport seq -> ordered seq

	inR  uint16
	held map[uint16]delivered

	needAck  bool
	lateAck  bool
	lateSeq  uint16
	heard    int // datagrams received since we last sent one
	lastSend int64
}

// ackEvery is how many datagrams may arrive before we ack: an ack covers
// the last 32, and a longer burst would leave the oldest unacked for good.
const ackEvery = 16

const resendAfter = 120
const resendMax = 600
const resendBudget = 64
const relStallMs = 20000
const maxHeld = 2048

// resendInterval returns an RTT-aware retransmit interval in milliseconds:
// fast on LAN (120ms floor) while avoiding premature resends on 150-300ms links.
func resendInterval(pingMs int) int64 {
	ms := pingMs*2 + 40
	if ms < resendAfter {
		return resendAfter
	}
	if ms > resendMax {
		return resendMax
	}
	return int64(ms)
}

func newSession() *session {
	return &session{
		pending: make(map[uint16]*relOut),
		sentR:   make(map[uint16]uint16),
		held:    make(map[uint16]delivered),
	}
}

func seqDelta(a, b uint16) int { return int(int16(a - b)) }

func (s *session) observe(seq uint16) bool {
	if !s.haveRemote {
		s.haveRemote = true
		s.remoteSeq = seq
		s.recvBits = 1
		return true
	}
	d := seqDelta(seq, s.remoteSeq)
	if d > 0 {
		if d >= 32 {
			s.recvBits = 1
		} else {
			s.recvBits = s.recvBits<<uint(d) | 1
		}
		s.remoteSeq = seq
		return true
	}
	if d == 0 || d <= -32 {
		return false
	}
	mask := uint32(1) << uint(-d)
	if s.recvBits&mask != 0 {
		return false
	}
	s.recvBits |= mask
	return true
}

func (s *session) applyAck(ack uint16, bits uint32) {
	for i := 0; i < 32; i++ {
		if bits&(1<<uint(i)) == 0 {
			continue
		}
		seq := ack - uint16(i)
		if r, ok := s.sentR[seq]; ok {
			delete(s.pending, r)
			delete(s.sentR, seq)
		}
	}
}

func (s *session) frame(typ byte, body []byte, now int64) []byte {
	h := header{Type: typ, Seq: s.localSeq, Ack: s.remoteSeq, AckBits: s.recvBits}
	s.localSeq++
	s.lastSend = now
	if s.lateAck {
		// This receipt covers one outlier. Keep the current window and
		// any outstanding ordinary ACK intact for the next datagram.
		h.Ack, h.AckBits = s.lateSeq, 1
		s.lateAck = false
		return encode(h, body)
	}
	s.needAck = false
	s.heard = 0
	return encode(h, body)
}

func (s *session) unreliable(typ byte, payload []byte, now int64) []byte {
	delete(s.sentR, s.localSeq)
	return s.frame(typ, payload, now)
}

func (s *session) reliable(typ byte, payload []byte, now int64) []byte {
	body := make([]byte, 2+len(payload))
	binary.LittleEndian.PutUint16(body, s.outR)
	copy(body[2:], payload)
	r := s.outR
	s.outR++
	s.pending[r] = &relOut{typ: typ, body: body, sentAt: now, firstAt: now}
	s.sentR[s.localSeq] = r
	return s.frame(typ|relFlag, body, now)
}

// resend returns datagrams for reliable messages that were not acked in time,
// oldest/lowest-sequence first so head-of-line gaps unblock promptly.
func (s *session) resend(now, after int64) [][]byte {
	if after < resendAfter {
		after = resendAfter
	}
	var due []uint16
	for r, m := range s.pending {
		// One early retry for a hit. It keeps its ordered ID, so a late
		// original cannot deal the same damage again.
		if now-m.sentAt >= after || m.typ == msgHit && m.firstAt == m.sentAt && now-m.sentAt >= resendAfter {
			due = append(due, r)
		}
	}
	if len(due) > 1 {
		sort.Slice(due, func(i, j int) bool {
			a, b := s.pending[due[i]], s.pending[due[j]]
			if a.firstAt != b.firstAt {
				return a.firstAt < b.firstAt
			}
			return seqDelta(due[i], due[j]) < 0
		})
	}
	var out [][]byte
	for _, r := range due {
		m := s.pending[r]
		m.sentAt = now
		s.sentR[s.localSeq] = r
		out = append(out, s.frame(m.typ|relFlag, m.body, now))
		if len(out) >= resendBudget {
			break
		}
	}
	if len(s.sentR) > 2048 {
		for seq, r := range s.sentR {
			if _, ok := s.pending[r]; !ok || seqDelta(s.localSeq, seq) > 4096 {
				delete(s.sentR, seq)
			}
		}
	}
	return out
}

// A reliable message can still be valid after a burst of 32 newer
// datagrams. The normal ACK mask cannot represent it, even on a retry
// that takes the same slow path. Trigger an immediate separate receipt.
func (s *session) acceptReliable(seq uint16) {
	if s.haveRemote && seqDelta(seq, s.remoteSeq) <= -32 {
		s.lateSeq, s.lateAck = seq, true
		return
	}
	s.observe(seq)
	s.needAck = true
}

// receive handles one datagram and returns the messages ready for the game,
// reliable ones in send order.
func (s *session) receive(h header, payload []byte) []delivered {
	return s.receiveReady(h, payload, nil)
}

func (s *session) receiveReady(h header, payload []byte, readyHit func([]byte) bool) []delivered {
	s.applyAck(h.Ack, h.AckBits)
	s.heard++
	if h.Type&relFlag == 0 {
		fresh := s.observe(h.Seq)
		if !fresh || h.Type == msgAck {
			return nil
		}
		return []delivered{{h.Type, payload}}
	}
	if len(payload) < 2 {
		s.observe(h.Seq)
		s.needAck = true
		return nil
	}
	r := binary.LittleEndian.Uint16(payload)
	typ := h.Type &^ relFlag
	d := seqDelta(r, s.inR)
	if d > 0 {
		if _, ok := s.held[r]; !ok {
			if len(s.held) >= maxHeld {
				// Leave h.Seq un-observed so the sender does not drop this
				// message and will resend it once the gap drains.
				return nil
			}
			if typ == msgHit && readyHit != nil && readyHit(payload[2:]) {
				// Leave a receipt in this slot until the ordered cursor passes
				// it. Neither a duplicate nor filling the gap can replay it.
				s.held[r] = delivered{}
				s.acceptReliable(h.Seq)
				return []delivered{{typ, payload[2:]}}
			}
			s.held[r] = delivered{typ, append([]byte(nil), payload[2:]...)}
		}
		s.acceptReliable(h.Seq)
		return nil
	}
	s.acceptReliable(h.Seq)
	if d < 0 {
		return nil
	}
	out := []delivered{{typ, payload[2:]}}
	s.inR++
	for {
		m, ok := s.held[s.inR]
		if !ok {
			break
		}
		delete(s.held, s.inR)
		if m.typ != msgAck {
			out = append(out, m)
		}
		s.inR++
	}
	return out
}

// backlog returns how many reliable messages wait for an ack, the age of the
// oldest, and how many of each message type.
func (s *session) backlog(now int64) (n int, oldest int64, types map[byte]int) {
	types = map[byte]int{}
	for _, m := range s.pending {
		types[m.typ]++
		if now-m.firstAt > oldest {
			oldest = now - m.firstAt
		}
	}
	return len(s.pending), oldest, types
}

// stalled reports a reliable message that has been waiting far too long: the
// peer stopped taking them and the session cannot recover.
func (s *session) stalled(now int64, limit int64) bool {
	for _, m := range s.pending {
		if now-m.firstAt > limit {
			return true
		}
	}
	return false
}

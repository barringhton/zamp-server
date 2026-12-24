package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The six stackable items retain the native INV_SYS order without the
// canister. The seventh wire index carries the whole can, including fuel.
const (
	invItems     = 6
	invMax       = 9999
	invRadioIdx  = 3
	invMaxWeight = 49.9 // ZA Backpack Weight.txt base normal limit (BACKPACK_MAX_149)
	giveRange    = 3.5
	giveMax      = 99
)

// Exact item weights from 81.9e VariablesSet.txt (Food, Medkit, Bandages, Radio, Lockpick, Tools).
var invWeights = [invItems]float64{0.75, 2.0, 0.5, 0.25, 0.15, 2.05}
var invCaps = [invItems]uint16{99, 99, 99, 1, 99, 99}

type invItemDef struct {
	Idx     int
	NameRu  string
	NameEn  string
	Aliases []string
}

var invDefs = [invItems]invItemDef{
	{0, "Еда", "Food", []string{"food", "eat", "еда", "банка", "консервы"}},
	{1, "Аптечка", "Medkit", []string{"medkit", "med", "heal", "аптечка", "аптека"}},
	{2, "Бинты", "Bandages", []string{"bandages", "bandage", "bint", "бинты", "бинт"}},
	{3, "Рация", "Radio", []string{"radio", "рация"}},
	{4, "Отмычка", "Lockpick", []string{"lockpick", "jimmy", "отмычка", "отмычки"}},
	{5, "Инструменты", "Tools", []string{"tools", "tool", "repair", "инструменты", "ремкомплект"}},
}

func invWeight(inv inventory) float64 {
	var w float64
	for i := 0; i < invItems; i++ {
		w += float64(inv[i]) * invWeights[i]
	}
	return w
}

// PERK_WEIGHT in Backpack Weight.txt adds 10, 15 or 25 kg. The
// machine-gunner and grenadier kits get another 10 kg. Temporary
// invulnerability or cheats never remove the multiplayer limit.
func (p *player) packLimit() float64 {
	var rank int
	for _, flag := range p.profile.Skills.Perks[6:9] {
		if flag != 1 {
			break
		}
		rank++
	}
	limit := invMaxWeight + [...]float64{0, 10, 15, 25}[rank]
	if p.invKit == 5 || p.invKit == 7 {
		limit += 10
	}
	return limit
}

func (p *player) invCanFit(item int, want int) int {
	if item < 0 || item >= invItems || want <= 0 {
		return 0
	}
	capLeft := int(invCaps[item]) - int(p.Inv[item])
	if capLeft <= 0 {
		return 0
	}
	remW := p.packLimit() - p.carriedWeight()
	if remW < invWeights[item]-0.001 {
		return 0
	}
	wFit := int((remW + 0.001) / invWeights[item])
	fit := want
	if fit > capLeft {
		fit = capLeft
	}
	if fit > wFit {
		fit = wFit
	}
	if fit < 0 {
		return 0
	}
	return fit
}

func lookupInvItem(arg string) (int, bool) {
	q := strings.ToLower(strings.TrimSpace(arg))
	if q == "" {
		return 0, false
	}
	switch q {
	case "1":
		return 0, true
	case "2":
		return 1, true
	case "3":
		return 2, true
	case "4":
		return 3, true
	case "5":
		return 4, true
	case "6":
		return 5, true
	}
	for _, d := range invDefs {
		for _, a := range d.Aliases {
			if a == q {
				return d.Idx, true
			}
		}
	}
	for _, d := range invDefs {
		for _, a := range d.Aliases {
			if strings.Contains(a, q) {
				return d.Idx, true
			}
		}
	}
	return 0, false
}

const (
	giveGot      = 0
	giveDone     = 1
	giveReturned = 2
)

type inventory [invItems]uint16

type invStore struct {
	path   string
	byNick map[string]inventory
	dirty  bool
}

func invKey(nick string) string { return strings.ToLower(nick) }

func newInvStore(dir string) *invStore {
	st := &invStore{byNick: map[string]inventory{}}
	if dir == "" {
		return st
	}
	st.path = filepath.Join(dir, "inventory.json")
	b, err := os.ReadFile(st.path)
	if err != nil {
		return st
	}
	if err := json.Unmarshal(b, &st.byNick); err != nil {
		fmt.Println("инвентарь: не читается", st.path, err)
		st.byNick = map[string]inventory{}
	}
	return st
}

func (st *invStore) put(nick string, inv inventory) {
	k := invKey(nick)
	if old, ok := st.byNick[k]; ok && old == inv {
		return
	}
	st.byNick[k] = inv
	st.dirty = true
}

func (st *invStore) save() {
	if !st.dirty || st.path == "" {
		return
	}
	b, err := json.MarshalIndent(st.byNick, "", " ")
	if err != nil {
		return
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		fmt.Println("инвентарь: не сохранён:", err)
		return
	}
	if err := os.Rename(tmp, st.path); err != nil {
		fmt.Println("инвентарь: не сохранён:", err)
		return
	}
	st.dirty = false
}

func invPayload(inv inventory) []byte {
	w := wbuf{}
	for _, n := range inv {
		w.u16(n)
	}
	return w.b
}

// INV reports include the current starting kit and live weight computed
// by BKCP_WE (weapons and their ammunition also count). A transfer changes
// both revisions. A report, PARTY fragment or BYE already in flight cannot
// undo a completed transfer before either player receives the reply.
const finalPackBytes = invItems*2 + 4 + 1 + 4
const canIndex = invItems

func readPack(r *rbuf) (inventory, uint32, byte, float32, bool) {
	var inv inventory
	for i := range inv {
		n, ok := r.u16()
		if !ok || n > invMax {
			return inv, 0, 0, 0, false
		}
		inv[i] = n
	}
	version, ok := r.u32()
	can, a := r.u8()
	fuel, b := r.f32()
	return inv, version, can, fuel, ok && a && b && can <= 1 && between(fuel, 0, 25) && (can == 1 || fuel == 0)
}

func (p *player) packReply() []byte {
	w := wbuf{b: invPayload(p.Inv)}
	w.u32(p.invRevision)
	w.u8(p.profile.Party.GasCan)
	w.f32(p.profile.Party.CanFuel)
	return w.b
}

func (s *server) onInv(p *player, payload []byte) {
	if s.accounts != nil && (!p.profileReady || p.extracted || p.Dead || p.SpecTarget != 0 || (len(payload) != finalPackBytes+4 && len(payload) != finalPackBytes+5)) {
		return
	}
	r := rbuf{b: payload}
	inv, version, can, fuel, ok := readPack(&r)
	weight, hasWeight := r.f32()
	var kit byte
	if len(r.b) == 1 {
		kit, _ = r.u8()
		if kit > 10 {
			return
		}
	}
	if len(payload) == invItems*2 && s.accounts == nil {
		version, ok, hasWeight = p.invRevision, true, true
		weight = float32(invWeight(inv))
	}
	if !ok || !hasWeight || version != p.invRevision || !between(weight, 0, 10000) {
		return
	}
	first := !p.InvKnown
	p.InvKnown = true
	// A player can legitimately consume the last item right after joining.
	if first || (s.accounts == nil && inv == (inventory{}) && (p.Dead || s.now-p.JoinedAt < 5000)) {
		if kept, found := s.keptPack(p); found && (kept != inv || first && (can != p.profile.Party.GasCan || fuel != p.profile.Party.CanFuel)) {
			p.Inv = kept
			s.sendRel(p, msgInv, p.packReply())
			return
		}
	}
	p.Inv = inv
	p.invWeight, p.invKit = weight, kit
	if s.accounts != nil && (hasRescue(s.auto)) && (can != p.profile.Party.GasCan || fuel != p.profile.Party.CanFuel) {
		p.profile.Party.GasCan, p.profile.Party.CanFuel = can, fuel
		p.profile.HasParty = true
		p.queueProfile()
	}
	s.savePack(p)
}

func (s *server) replyGive(p *player, kind byte, other uint16, item byte, n uint16, fuel float32) {
	s.replyTransfer(p, kind, other, item, n, fuel, 0)
}

// Denials carry a short reason for the native panel, which covers chat.
const (
	noRecipient byte = iota + 1
	notGrouped
	notOnFoot
	tooFar
	packNotReady
	noCan
	hasCan
	notEnough
	hasRadio
	noRoom
)

func (s *server) replyTransfer(p *player, kind byte, other uint16, item byte, n uint16, fuel float32, reason byte) {
	if kind != giveReturned {
		p.invRevision++
	}
	w := wbuf{}
	w.u8(kind)
	w.u16(other)
	w.u8(item)
	w.u16(n)
	w.u32(p.invRevision)
	w.f32(fuel)
	if kind == giveReturned {
		w.u8(reason)
	}
	s.sendRel(p, msgGive, w.b)
}

func (p *player) carriedWeight() float64 {
	return max(float64(p.invWeight), invWeight(p.Inv)+float64(p.profile.Party.CanFuel)*0.35)
}

// There is only one operation. The sender is the authenticated session
// itself. The target id identifies the recipient and can never be debited.
func (s *server) onGive(p *player, payload []byte) {
	r := rbuf{b: payload}
	to, ok1 := r.u16()
	item, ok2 := r.u8()
	n, ok3 := r.u16()
	revision, ok4 := r.u32()
	if !ok4 && len(payload) == 5 && s.accounts == nil {
		revision, ok4 = p.invRevision, true
	}
	if !ok1 || !ok2 || !ok3 || !ok4 || len(r.b) != 0 || item > canIndex || n == 0 || n > giveMax || item == canIndex && n != 1 {
		return
	}
	t := s.byID[to]
	fuel := float32(0)
	var added float64
	if item == canIndex {
		fuel = p.profile.Party.CanFuel
		added = float64(fuel) * 0.35
	} else {
		added = invWeights[item] * float64(n)
	}
	var why byte
	switch {
	case t == nil || !p.Ready || !t.Ready || t == p || t.SpecTarget != 0 || p.SpecTarget != 0:
		why = noRecipient
	case p.Group == 0 || t.Group != p.Group:
		why = notGrouped
	case p.Dead || t.Dead || p.Car != 0 || t.Car != 0:
		why = notOnFoot
	case p.Area != t.Area || dist2(p.X, p.Y, t.X, t.Y)+(p.Z-t.Z)*(p.Z-t.Z) > giveRange*giveRange:
		why = tooFar
	case p.extracted || t.extracted || !p.InvKnown || !t.InvKnown || revision != p.invRevision || s.accounts != nil && (!p.profileReady || !t.profileReady):
		why = packNotReady
	case item == canIndex && (s.accounts == nil || p.profile.Party.GasCan != 1 || !between(fuel, 0, 25)):
		why = noCan
	case item == canIndex && t.profile.Party.GasCan != 0:
		why = hasCan
	case item < invItems && p.Inv[item] < n:
		why = notEnough
	case item == invRadioIdx && int(t.Inv[item])+int(n) > 1:
		why = hasRadio
	case t.carriedWeight()+added > t.packLimit()+0.001 || item < invItems && t.invCanFit(int(item), int(n)) < int(n):
		why = noRoom
	}
	if why != 0 {
		s.replyTransfer(p, giveReturned, to, item, n, 0, why)
		return
	}
	p.invWeight = float32(max(0, p.carriedWeight()-added))
	t.invWeight = float32(t.carriedWeight() + added)
	if item == canIndex {
		p.profile.Party.GasCan, p.profile.Party.CanFuel = 0, 0
		t.profile.Party.GasCan, t.profile.Party.CanFuel = 1, fuel
		t.profile.HasParty = true
		p.queueProfile()
		t.queueProfile()
	} else {
		p.Inv[item] -= n
		t.Inv[item] += n
		s.savePack(p)
		s.savePack(t)
		if s.accounts == nil {
			s.inv.save()
		}
	}
	s.replyGive(p, giveDone, t.ID, item, n, 0)
	s.replyGive(t, giveGot, p.ID, item, n, fuel)
}

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The player's own inventory in Zombie Andreas (INV_SYS): food, medkits,
// bandages, radios, lockpicks and tools, counts in main-script globals.
// Every game reports its counts (INV) when they change; the server keeps them
// by nick in inventory.json and hands them back to a game that joins again.
// Items go only to a member of the giver's group standing next to them
// (GIVE); nobody can take. The giver's game takes the items off first, and
// the server passes them on or sends them back.

const (
	invItems     = 6
	invMax       = 9999
	invRadioIdx  = 3
	invMaxWeight = 49.9 // ZA Backpack Weight.txt base normal limit (BACKPACK_MAX_149)
	giveRange    = 5
	giveMax      = 99
)

// Exact item weights from 81.9e VariablesSet.txt (Food, Medkit, Bandages, Radio, Lockpick, Tools).
var invWeights = [invItems]float64{0.75, 2.0, 0.5, 0.25, 0.15, 2.05}
var invCaps = [invItems]uint16{66, 24, 99, 1, 99, 24}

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

func invCanFit(inv inventory, item int, want int) int {
	if item < 0 || item >= invItems || want <= 0 {
		return 0
	}
	capLeft := int(invCaps[item]) - int(inv[item])
	if capLeft <= 0 {
		return 0
	}
	remW := invMaxWeight - invWeight(inv)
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

// onInv: invItems x u16. The first report of a connection is answered with
// the kept inventory, if there is one; the game takes it over.
func (s *server) onInv(p *player, payload []byte) {
	r := rbuf{b: payload}
	var inv inventory
	for i := range inv {
		n, ok := r.u16()
		if !ok {
			return
		}
		if n > invMax {
			n = invMax
		}
		inv[i] = n
	}
	if !p.InvKnown {
		p.InvKnown = true
		if kept, ok := s.inv.byNick[invKey(p.Nick)]; ok && kept != inv {
			p.Inv = kept
			s.sendRel(p, msgInv, invPayload(kept))
			return
		}
	}
	// Never let a freshly-joined or dead client wipe a saved non-empty inventory to all zeros.
	if inv == (inventory{}) && (p.Dead || s.now-p.JoinedAt < 5000) {
		if kept, ok := s.inv.byNick[invKey(p.Nick)]; ok && kept != (inventory{}) {
			p.Inv = kept
			s.sendRel(p, msgInv, invPayload(kept))
			return
		}
	}
	p.Inv = inv
	s.inv.put(p.Nick, inv)
}

func giveReply(kind byte, other uint16, item byte, n uint16) []byte {
	w := wbuf{}
	w.u8(kind)
	w.u16(other)
	w.u8(item)
	w.u16(n)
	return w.b
}

// onGive: u16 to, u8 item, u16 n, already taken off the giver. Both get
// u8 kind, u16 the other player, u8 item, u16 n.
func (s *server) onGive(p *player, payload []byte) {
	r := rbuf{b: payload}
	to, ok1 := r.u16()
	item, ok2 := r.u8()
	n, ok3 := r.u16()
	if !ok1 || !ok2 || !ok3 || int(item) >= invItems || n == 0 || n > giveMax {
		return
	}
	t := s.byID[to]
	why := ""
	switch {
	case t == nil || !t.Ready || t == p:
		why = "игрока нет рядом"
	case p.Group == 0 || t.Group != p.Group:
		why = "передавать можно только своей группе"
	case p.Dead || t.Dead:
		why = "мёртвым не передать"
	case dist2(p.X, p.Y, t.X, t.Y) > giveRange*giveRange:
		why = "подойди ближе"
	case !p.InvKnown || !t.InvKnown:
		why = "инвентарь ещё не загружен"
	case p.Inv[item] < n:
		why = "у тебя столько нет"
	case int(item) == invRadioIdx && int(t.Inv[item])+int(n) > 1:
		why = "у " + t.Nick + " уже есть рация (макс. 1)"
	case invCanFit(t.Inv, int(item), int(n)) < int(n):
		why = "у " + t.Nick + " не хватает места по весу"
	}
	if why != "" {
		s.sendRel(p, msgGive, giveReply(giveReturned, to, item, n))
		s.sys(p, "Не передано: "+why)
		return
	}
	p.Inv[item] -= n
	t.Inv[item] += n
	s.inv.put(p.Nick, p.Inv)
	s.inv.put(t.Nick, t.Inv)
	s.inv.save()
	s.sendRel(p, msgGive, giveReply(giveDone, t.ID, item, n))
	s.sendRel(t, msgGive, giveReply(giveGot, p.ID, item, n))
}
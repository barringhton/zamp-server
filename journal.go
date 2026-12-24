package main

// Personal progress in ZA 81.9e. Camp relations and quest checkpoints
// belong to one survivor, independently of the camps in the shared world.
// Never store a thread, mission handle or an arbitrary client INI entry.
const journalBytes = 1 + 15*2 + 15 + 2*2 + 14 + 3 + 19 + 58 + 16*4

type survivorJournal struct {
	Present                   bool
	Respect                   [15]int16
	Attacked                  [15]byte
	Good, Bad                 int16
	Main                      [14]int8
	AllDone, Outcast, Hostile byte
	Checkpoint                [19]byte
	Quests                    [58]byte
	Totals                    [16]uint32
}

func (j *survivorJournal) write(w *wbuf) {
	if j.Present {
		w.u8(1)
	} else {
		w.u8(0)
	}
	for _, v := range j.Respect {
		w.u16(uint16(v))
	}
	for _, v := range j.Attacked {
		w.u8(v)
	}
	w.u16(uint16(j.Good))
	w.u16(uint16(j.Bad))
	for _, v := range j.Main {
		w.u8(byte(v + 1))
	}
	w.u8(j.AllDone)
	w.u8(j.Outcast)
	w.u8(j.Hostile)
	for _, v := range j.Checkpoint {
		w.u8(v)
	}
	for _, v := range j.Quests {
		w.u8(v)
	}
	for _, v := range j.Totals {
		w.u32(v)
	}
}

func (j *survivorJournal) read(r *rbuf) bool {
	if !r.need(journalBytes) {
		return false
	}
	present, _ := r.u8()
	if present != 1 {
		return false
	}
	j.Present = true
	for i := range j.Respect {
		v, _ := r.u16()
		j.Respect[i] = int16(v)
	}
	for i := range j.Attacked {
		j.Attacked[i], _ = r.u8()
		if j.Attacked[i] > 1 {
			return false
		}
	}
	good, _ := r.u16()
	bad, _ := r.u16()
	j.Good, j.Bad = int16(good), int16(bad)
	for i := range j.Main {
		v, _ := r.u8()
		if v > 9 {
			return false
		}
		j.Main[i] = int8(v) - 1
	}
	j.AllDone, _ = r.u8()
	j.Outcast, _ = r.u8()
	j.Hostile, _ = r.u8()
	if j.AllDone > 1 || j.Outcast > 1 || j.Hostile > 1 {
		return false
	}
	for i := range j.Checkpoint {
		j.Checkpoint[i], _ = r.u8()
	}
	for i := range j.Quests {
		j.Quests[i], _ = r.u8()
		if j.Quests[i] > 3 {
			return false
		}
	}
	for i := range j.Totals {
		j.Totals[i], _ = r.u32()
		if j.Totals[i] > 2147483647 {
			return false
		}
	}
	return true
}

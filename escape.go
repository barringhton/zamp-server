package main

import "fmt"

// Escape shares the original hour before bombardment, five minutes of
// missiles and the final 30-second fade. Survival never enters this clock.
// The current round is stored with its world. An empty world is paused.
const (
	escapeAlarmMS = 60 * 60 * 1000
	escapeEndMS   = escapeAlarmMS + 5*60*1000
	escapeNewMS   = escapeEndMS + 30*1000
)

func (s *server) tickEscape() {
	if !timedScenario(s.auto) || s.state == nil {
		return
	}
	w := s.state
	playing := false
	for _, p := range s.players {
		// During the final fade a freshly connected player is held before
		// spawn. Let the server finish the round even if every player died.
		if p.mode == s.mode && (w.escapeMS >= escapeEndMS-10000 || p.Ready &&
			(w.escapeAt != 0 || s.accounts == nil || p.profileReady)) {
			playing = true
			break
		}
	}
	if !playing {
		w.escapeAt = 0
		return
	}
	if w.escapeAt == 0 {
		w.escapeAt = s.now
		return
	}
	old := w.escapeMS
	w.escapeMS += max(int64(0), s.now-w.escapeAt)
	w.escapeAt = s.now
	if old/1000 != w.escapeMS/1000 {
		w.dirty = true
	}
	switch {
	case w.escapeMS >= escapeNewMS:
		w.escapeMS = 0
		w.escapeRound++
		w.dirty = true
		s.sysAllL("Начался новый раунд «Побега».", "A new Escape round has started.")
		s.broadcastTime()
	case old < escapeEndMS && w.escapeMS >= escapeEndMS:
		s.cancelEvac()
		s.broadcastTime()
	case old < escapeAlarmMS && w.escapeMS >= escapeAlarmMS:
		s.sysAllL("Начался обстрел. Осталось пять минут.", "The bombardment has started. Five minutes left.")
		s.broadcastTime()
	}
}

func (s *server) escapePayload(out *wbuf) {
	if !timedScenario(s.auto) || s.state == nil {
		return
	}
	out.u32(uint32(s.now))
	out.u32(uint32(s.state.escapeMS))
	out.u32(s.state.escapeRound)
}

// The native script removes the beacons at the start of bombardment.
// A call already underway keeps its own approach and boarding deadline.
func (s *server) beaconsClosed() bool {
	return timedScenario(s.auto) && s.state != nil && s.state.escapeMS >= escapeAlarmMS
}

func (s *server) escapeStatus(p *player) {
	if !timedScenario(s.auto) || s.state == nil {
		return
	}
	if s.state.escapeMS >= escapeEndMS {
		s.sysL(p, "Штат уничтожен. Скоро начнётся новый раунд.", "The state was destroyed. The next round starts soon.")
		return
	}
	remaining := escapeAlarmMS - s.state.escapeMS
	ru, en := "До обстрела", "Bombardment in"
	if remaining <= 0 {
		remaining = escapeEndMS - s.state.escapeMS
		ru, en = "До уничтожения штата", "Destruction in"
	}
	sec := max(int64(0), (remaining+999)/1000)
	t := fmt.Sprintf(" %02d:%02d", sec/60, sec%60)
	s.sysL(p, ru+t, en+t)
}

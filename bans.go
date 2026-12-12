package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

type banEntry struct {
	IP        string `json:"ip"`
	Nick      string `json:"nick"`
	Reason    string `json:"reason"`
	UntilUnix int64  `json:"untilUnix"`
}

func (s *server) banPath() string {
	if s.dataDir == "" {
		return ""
	}
	return filepath.Join(s.dataDir, "bans.json")
}

func (s *server) loadBans() {
	s.bans = make(map[string]banEntry)
	p := s.banPath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var list []banEntry
	if json.Unmarshal(raw, &list) != nil {
		return
	}
	now := time.Now().Unix()
	for _, b := range list {
		if b.IP != "" && b.UntilUnix > now {
			s.bans[b.IP] = b
		}
	}
}

func (s *server) saveBans() {
	p := s.banPath()
	if p == "" {
		return
	}
	now := time.Now().Unix()
	list := make([]banEntry, 0, len(s.bans))
	for ip, b := range s.bans {
		if b.UntilUnix <= now {
			delete(s.bans, ip)
			continue
		}
		list = append(list, b)
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(p, raw, 0644)
}

func (s *server) checkBan(ip string) (banEntry, int64, bool) {
	if s.bans == nil {
		return banEntry{}, 0, false
	}
	b, ok := s.bans[ip]
	if !ok {
		return banEntry{}, 0, false
	}
	rem := b.UntilUnix - time.Now().Unix()
	if rem <= 0 {
		delete(s.bans, ip)
		s.saveBans()
		return banEntry{}, 0, false
	}
	mins := (rem + 59) / 60
	return b, mins, true
}

func (s *server) addBan(ip, nick, reason string, minutes int) banEntry {
	if s.bans == nil {
		s.bans = make(map[string]banEntry)
	}
	b := banEntry{
		IP:        ip,
		Nick:      nick,
		Reason:    reason,
		UntilUnix: time.Now().Unix() + int64(minutes)*60,
	}
	s.bans[ip] = b
	s.saveBans()
	return b
}

func (s *server) removeBan(ip string) bool {
	if s.bans == nil {
		return false
	}
	if _, ok := s.bans[ip]; !ok {
		return false
	}
	delete(s.bans, ip)
	s.saveBans()
	return true
}
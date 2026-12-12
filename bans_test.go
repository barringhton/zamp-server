package main

import (
	"net"
	"testing"
)

func TestAdminBanAndRconCommands(t *testing.T) {
	dir := t.TempDir()
	cfg := loadConfig("server.json")
	cfg.Rcon = "secret"
	s := newServer(cfg, dir)
	s.now = 10000

	admin := &player{
		ID: 1, Nick: "Admin", Lang: "en", Key: "10.0.0.1:1001",
		Addr: &net.UDPAddr{IP: net.ParseIP("10.0.0.1"), Port: 1001},
		S: newSession(), Ready: true, HP: 100, X: 10, Y: 20, Z: 5,
		stream: make(map[uint32]bool), dirty: make(map[uint32]bool), lastSent: make(map[uint32]int64),
	}
	victim := &player{
		ID: 2, Nick: "Troll", Lang: "ru", Key: "10.0.0.2:1002",
		Addr: &net.UDPAddr{IP: net.ParseIP("10.0.0.2"), Port: 1002},
		S: newSession(), Ready: true, HP: 100, X: 50, Y: 60, Z: 5,
		stream: make(map[uint32]bool), dirty: make(map[uint32]bool), lastSent: make(map[uint32]int64),
	}
	s.players[admin.Key], s.byID[admin.ID] = admin, admin
	s.players[victim.Key], s.byID[victim.ID] = victim, victim

	// Non-RCON admin cannot toggle god or ban.
	s.command(admin, "/god")
	if admin.God {
		t.Fatal("non-RCON player should not enable /god")
	}

	// Authenticate via /rcon login.
	s.command(admin, "/rcon login secret")
	if !admin.Rcon {
		t.Fatal("expected RCON auth to succeed")
	}

	// Toggle /god on and off.
	s.command(admin, "/god")
	if !admin.God {
		t.Fatal("expected /god to turn ON")
	}
	s.command(admin, "/god")
	if admin.God {
		t.Fatal("expected /god to turn OFF")
	}

	// Hidden /spec hides admin from victim's stream and tracks target.
	s.command(admin, "/spec Troll")
	if admin.SpecTarget != victim.ID {
		t.Fatalf("expected SpecTarget=%d, got %d", victim.ID, admin.SpecTarget)
	}
	eAdmin := &entity{ID: uint32(admin.ID), Owner: admin.ID, Kind: kindPed}
	if s.wants(victim, eAdmin, false) {
		t.Fatal("spectating admin must be hidden from other players")
	}
	s.command(admin, "/spec off")
	if admin.SpecTarget != 0 {
		t.Fatal("expected /spec off to exit spectate mode")
	}

	// /ban by IP drops victim and persists to bans.json.
	s.command(admin, "/ban Troll 15 spam")
	if s.byID[victim.ID] != nil {
		t.Fatal("banned player should be disconnected")
	}
	if _, mins, ok := s.checkBan("10.0.0.2"); !ok || mins < 14 {
		t.Fatalf("expected active 15m IP ban, got ok=%v mins=%d", ok, mins)
	}

	// Reload server from same dir and verify ban persists.
	s2 := newServer(cfg, dir)
	if b, _, ok := s2.checkBan("10.0.0.2"); !ok || b.Reason != "spam" {
		t.Fatalf("ban did not persist across restart: ok=%v reason=%q", ok, b.Reason)
	}

	// /unban removes IP ban.
	s2.command(admin, "/unban 10.0.0.2")
	if _, _, ok := s2.checkBan("10.0.0.2"); ok {
		t.Fatal("expected IP to be unbanned")
	}

	// Weapon lookup supports numeric IDs, English names, and Russian aliases.
	for _, tc := range []struct {
		arg string
		id  int
	}{
		{"31", 31},
		{"m4", 31},
		{"калаш", 30},
		{"awp", 229},
		{"дигл", 24},
		{"minigun", 38},
		{"saiga", 100},
	} {
		if id, _, _, ok := lookupWeapon(tc.arg); !ok || id != tc.id {
			t.Fatalf("lookupWeapon(%q) = (%d, %v), want %d", tc.arg, id, ok, tc.id)
		}
	}

	// /giveitem enforces radio max 1 and backpack weight cap (49.9 kg).
	s2.players[admin.Key], s2.byID[admin.ID] = admin, admin
	s2.command(admin, "/giveitem рация 5")
	if admin.Inv[invRadioIdx] != 1 {
		t.Fatalf("expected radio clamped to 1, got %d", admin.Inv[invRadioIdx])
	}
	s2.command(admin, "/giveitem radio 1")
	if admin.Inv[invRadioIdx] != 1 {
		t.Fatalf("expected second radio rejected, got %d", admin.Inv[invRadioIdx])
	}
	// Medkit weighs 2.0 kg; with 1 radio (0.25 kg), max medkits fitting in 49.9 kg is 24 (48.25 kg).
	s2.command(admin, "/giveitem medkit 50")
	if admin.Inv[1] != 24 || invWeight(admin.Inv) > invMaxWeight+0.01 {
		t.Fatalf("expected medkit weight-clamped to 24, got %d (weight=%.2f)", admin.Inv[1], invWeight(admin.Inv))
	}

	// /gethere & /tp work as expected for RCON.
	guest := &player{
		ID: 3, Nick: "Guest", Lang: "ru", Key: "10.0.0.3:1003",
		Addr: &net.UDPAddr{IP: net.ParseIP("10.0.0.3"), Port: 1003},
		S: newSession(), Ready: true, HP: 100, X: 200, Y: 300, Z: 15, Area: 0,
		stream: make(map[uint32]bool), dirty: make(map[uint32]bool), lastSent: make(map[uint32]int64),
	}
	s2.players[guest.Key], s2.byID[guest.ID] = guest, guest
	s2.command(admin, "/gethere Guest")
	if guest.X < admin.X || guest.Y != admin.Y {
		t.Fatalf("expected Guest teleported to Admin, got (%.1f,%.1f) vs Admin (%.1f,%.1f)", guest.X, guest.Y, admin.X, admin.Y)
	}
	guest.X, guest.Y, guest.Z = 400, 500, 20
	s2.command(admin, "/tp Guest")
	if admin.X < guest.X || admin.Y != guest.Y {
		t.Fatalf("expected Admin teleported to Guest, got (%.1f,%.1f)", admin.X, admin.Y)
	}
}
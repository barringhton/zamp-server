package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const protoVersion = 4
const serverVersion = "v1.1.5"

type modeDef struct {
	Map string `json:"map"`
	ID  int    `json:"id"`
}

// Older server.json files used the single-player setting name.
func (m *modeDef) UnmarshalJSON(b []byte) error {
	var wire struct {
		Map    string `json:"map"`
		ID     *int   `json:"id"`
		Legacy int    `json:"autoselect"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	m.Map, m.ID = wire.Map, wire.Legacy
	if wire.ID != nil {
		m.ID = *wire.ID
	}
	return nil
}

type config struct {
	RescueSeconds int     `json:"rescueSeconds"`
	Cert          string  `json:"authCert"`
	Key           string  `json:"authKey"`
	Hostname      string  `json:"hostname"`
	Bind          string  `json:"bind"`
	MaxPlayers    int     `json:"maxPlayers"`
	TickRate      int     `json:"tickRate"`
	Stream        float32 `json:"streamDistance"`
	Rcon          string  `json:"rconPassword"`
	Gamemode      string  `json:"gamemode"`
	Map           string  `json:"map"`
	// Start time; -1 picks a random one.
	Hour   int `json:"hour"`
	Minute int `json:"minute"`
	// In-game date shown in the HUD; 0 starts from today's real date.
	Day   int `json:"day"`
	Month int `json:"month"`
	// Weather id at start; -1 picks a random one.
	Weather  int                `json:"weather"`
	MinuteMs int                `json:"msPerGameMinute"`
	Modes    map[string]modeDef `json:"modes"`
	// A killed camp trader is back after this long (0: never).
	TraderRespawnMin int `json:"traderRespawnMinutes"`
	CampRespawnMin   int `json:"campRespawnMinutes"`
}

func loadConfig(path string) config {
	cfg := config{
		Hostname: "Zombie Andreas", Bind: "127.0.0.1:7777", MaxPlayers: 32, TickRate: 30,
		Stream: 250, Rcon: "", Gamemode: "survival", Map: "sa",
		Hour: -1, Minute: -1, Weather: -1, MinuteMs: 1000, TraderRespawnMin: 30, CampRespawnMin: 60,
	}
	b, err := os.ReadFile(path)
	if err != nil {
		fmt.Println("config:", err, "(defaults)")
	} else if err := json.Unmarshal(b, &cfg); err != nil {
		fmt.Println("config parse:", err)
	}
	if cfg.RescueSeconds < 1 {
		cfg.RescueSeconds = 480
	}
	cfg.RescueSeconds = clampInt(cfg.RescueSeconds, 60, 480)
	cfg.TickRate = clampInt(cfg.TickRate, 10, 60)
	cfg.MaxPlayers = clampInt(cfg.MaxPlayers, 2, 64)
	cfg.MinuteMs = clampInt(cfg.MinuteMs, 100, 600000)
	if cfg.Stream < 80 {
		cfg.Stream = 250
	}
	if cfg.Hostname == "" {
		cfg.Hostname = "Zombie Andreas"
	}
	return cfg
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type player struct {
	mode              string
	profile           progress
	transfer          partyTransfer
	partySeq          uint32
	partyAt           int64
	writes            *profileWrites
	resetUntil        int64
	profilePath       string
	profileAt         int64
	profileVersion    uint32
	playMode          int  // native mode of the profile loaded for this connection
	versusSide        byte // starting side, flipped on even rounds
	changing          bool // still on the previous map until the launcher closes the client
	wasReady          bool
	statsAt           int64
	profileReady      bool
	extracted         bool   // boarding confirmed, cutscene still running
	rescueCall        uint32 // client has the shared ending for this call
	rescueWaiting     bool   // used the action key on the pier
	rescueAttachUntil int64  // reservation pending the passenger's native seat
	ID                uint16
	Nick              string
	Lang              string
	Addr              *net.UDPAddr
	Key               string
	S                 *session
	Heard             int64
	Color             uint32
	Rcon              bool
	RconFails         int
	RconFailAt        int64
	God               bool
	SpecTarget        uint16
	SpecRetX          float32
	SpecRetY          float32
	SpecRetZ          float32
	SpecRetA          byte
	SpecSaved         bool
	Ready             bool
	X, Y              float32
	Z                 float32
	HP                uint16
	Armour            byte
	Car               uint32
	Seat              byte
	sharedSeats       bool
	zoneLeader        uint16
	zoneKnown         bool
	zoneFlags         byte
	lent              map[uint32]*entity
	seats             seatControl
	strike            versusStrike
	Area              byte
	Dead              bool
	AFK               bool
	AFKSince          int64
	Paused            bool
	pauseSeq          uint16
	havePauseSeq      bool
	pingSeq           uint16
	havePingSeq       bool
	pauseHint         int64
	Idle              bool
	LastSync          int64
	Ping              int
	// The player's line in Zombie Andreas's squad list, as its own game
	// computes it (STATUS): percent and colour tier 0..3, plus their NPC squad.
	HudPct  uint16
	HudTier byte
	Squad   []squadEntry
	// group (group.go): 0 for none; the last invitation and its time
	groupSeq  uint32
	Group     uint32
	InvitedBy uint16
	InviteAt  int64
	meetAfter int64
	// inventory (inventory.go), known once the game has reported it
	Inv         inventory
	InvKnown    bool
	invRevision uint32
	invWeight   float32
	invKit      byte
	// own-ped syncs dropped: entity unknown or owned by someone else, or
	// older than the state already held
	LostSyncs, LateSyncs int

	stream       map[uint32]bool
	dirty        map[uint32]bool
	lastSent     map[uint32]int64
	needRefresh  bool
	resumeSync   bool  // refresh already-streamed entities when focus returns
	rebuildWorld bool  // the previous GTA actor pool was discarded on death
	tpUntil      int64 // ignore pre-/tp positions until the client reaches the destination

	// server-authoritative timing & per-receiver event rate limits
	JoinedAt         int64
	SpawnShieldUntil int64
	rxPlayerShot     rateBucket
	rxNpcShot        rateBucket
	rxPickup         rateBucket
	rxExpl           rateBucket
	gateRate         rateBucket
	gateSeen         map[gateKey]bool
	fenceRate        rateBucket
	fenceSeen        map[gateKey]bool
	fxRate, fireRate rateBucket
	fireStamp        int64
	flying           map[uint16]flight
	rxSound3D        rateBucket
	rxBoss, rxNear   rateBucket
	canAdopt         bool
	specialSlots     byte
	humanAI          bool
	squadThreats     map[uint16]squadThreat
}

type server struct {
	accounts       *authService
	cfg            config
	conn           *net.UDPConn
	players        map[string]*player
	byID           map[uint16]*player
	world          *world
	gates          map[gateKey]*gateState
	fences         map[gateKey]*brokenFence
	nextFenceCheck int64
	bikeBags       map[uint32]uint32 // accessory kept with a ridden loan after its creator leaves
	mode           string
	mapName        string
	auto           int
	holdLoc        byte
	holdNext       *byte
	host           uint16
	tickN          uint32
	hour           byte
	minute         byte
	day            byte // 1..31
	month          byte // 1..12
	wday           byte // 1..7, CClock::CurrentDay
	weather        uint16
	clockAt        int64
	quit           chan struct{}
	now            int64
	start          time.Time
	mu             sync.Mutex
	state          *worldState
	dataDir        string
	// groups (group.go)
	nextGroup    uint32
	groupAt      int64
	savedGroup   map[string]savedGroupEntry
	inv          *invStore
	match        matchState
	matchSerial  uint32
	matchEpoch   uint32
	netem        *netem
	evacActive   bool
	evacBoarding bool
	evacAwaiting bool
	evacNext     int64
	evacFrom     uint16
	evacSite     byte
	evacSeq      uint32
	evacCall     uint32
	evacPickup   extractionPoint
	evacModel    uint16
	evacVehicle  uint32
	evacFlare    extractionPoint
	evacTimeLeft int64 // boarding time preserved while another pilot takes over
	evacX        float32
	evacY        float32
	evacZ        float32
	evacUntil    int64
	auth         authState
	bans         map[string]banEntry
}

// dataDir holds the saved worlds, one file per mode and map.
func newServer(cfg config, dataDir string) *server {
	s := &server{
		cfg:     cfg,
		dataDir: dataDir,
		players: make(map[string]*player),
		byID:    make(map[uint16]*player),
		world:   newWorld(),
		mapName: cfg.Map,
		hour:    byte(clampInt(cfg.Hour, 0, 23)),
		minute:  byte(clampInt(cfg.Minute, 0, 59)),
		quit:    make(chan struct{}),
		start:   time.Now(),
		inv:     newInvStore(dataDir),
		netem:   loadNetem(),
		auth:    newAuthState(0),
	}
	today := time.Now()
	s.day, s.month = byte(today.Day()), byte(today.Month())
	s.wday = byte(today.Weekday()) + 1
	if cfg.Month >= 1 && cfg.Month <= 12 {
		s.month = byte(cfg.Month)
	}
	if cfg.Day >= 1 && cfg.Day <= int(daysIn(s.month)) {
		s.day = byte(cfg.Day)
	}
	if cfg.Hour < 0 {
		s.hour = byte(8 + rand.Intn(12))
	}
	if cfg.Minute < 0 {
		s.minute = byte(rand.Intn(60))
	}
	s.applyMode(cfg.Gamemode, false)
	s.setWeather(cfg.Weather)
	if s.state == nil {
		s.switchWorld()
	}
	s.loadBans()
	return s
}

// Server time is milliseconds since start. Clients sync their clocks to it.
func (s *server) clock() int64 { return time.Since(s.start).Milliseconds() }

func holdLocCount(mapName string) int {
	switch mapName {
	case "vc", "iii":
		return 4
	case "lcs", "vcs":
		return 2
	default:
		return 12
	}
}

func (s *server) applyMode(name string, announce bool) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	def, ok := s.cfg.Modes[name]
	if !ok {
		if s.mode != "" {
			return false
		}
		name = "survival"
		def = modeDef{Map: "sa", ID: 1}
	}
	prevMode, prevMap := s.mode, s.mapName
	s.gates = nil
	s.fences = nil
	s.bikeBags = nil
	for _, p := range s.players {
		p.gateSeen, p.flying, p.fireStamp = nil, nil, 0
		p.fenceSeen = nil
	}
	s.mode = name
	s.mapName = def.Map
	if s.mapName == "" {
		s.mapName = "sa"
	}
	s.auto = def.ID
	if s.auto == 3 {
		s.holdLoc = byte(rand.Intn(holdLocCount(s.mapName)))
	} else {
		s.holdLoc = 0
	}
	if s.state != nil && (prevMode != s.mode || prevMap != s.mapName) {
		s.switchWorld()
	}
	if prevMap != "" && prevMap != s.mapName {
		if s.cfg.Weather < 0 {
			s.setWeather(-1)
		}
		if (s.mapName == "iii" || s.mapName == "lcs") && (s.hour < 6 || s.hour >= 21) {
			s.hour = 10
		}
	}
	s.evacActive = false
	s.resetMatch()
	if s.auto == 3 && name == prevMode && s.holdNext != nil {
		s.holdLoc = *s.holdNext
	}
	s.holdNext = nil
	if announce {
		// Isolate old streams during the relaunch. A paused client can
		// return minutes later and still hold the previous map in memory.
		s.host = 0
		s.world = newWorld()
		clear(s.auth.takenPickups)
		for _, p := range s.players {
			if !p.changing {
				p.changing, p.wasReady, p.Ready = true, p.Ready, false
			}
			p.Car = 0
		}
		payload := s.modePayload()
		for _, p := range s.players {
			s.sendRel(p, msgMode, payload)
		}
	}
	return true
}

// MODE: the game has to run this mode and map; a client started for another
// one restarts itself through the launcher.
func (s *server) modePayload() []byte {
	w := wbuf{}
	w.str(s.mode, maxName)
	w.str(s.mapName, maxName)
	w.u8(byte(s.auto))
	return w.b
}

func (s *server) listen() error {
	addr, err := net.ResolveUDPAddr("udp4", s.cfg.Bind)
	if err != nil {
		return err
	}
	c, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return err
	}
	_ = c.SetReadBuffer(4 << 20)
	_ = c.SetWriteBuffer(4 << 20)
	s.conn = c
	return nil
}

func (s *server) send(addr *net.UDPAddr, b []byte) {
	if s.conn != nil && addr != nil && len(b) > 0 {
		if s.netem != nil {
			s.netem.send(s.conn, addr, b)
		} else {
			_, _ = s.conn.WriteToUDP(b, addr)
		}
	}
}

func (s *server) sendRel(p *player, typ byte, payload []byte) {
	s.send(p.Addr, p.S.reliable(typ, payload, s.now))
}

func (s *server) sendUnrel(p *player, typ byte, payload []byte) {
	s.send(p.Addr, p.S.unreliable(typ, payload, s.now))
}

func (s *server) sendLoose(addr *net.UDPAddr, typ byte, payload []byte) {
	s.send(addr, encode(header{Type: typ}, payload))
}

func (s *server) readLoop() {
	buf := make([]byte, 2048)
	for {
		_ = s.conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, addr, err := s.conn.ReadFromUDP(buf)
		select {
		case <-s.quit:
			return
		default:
		}
		if err != nil {
			// On Windows a datagram longer than buf is an error (WSAEMSGSIZE)
			// rather than a truncated read; the socket still works.
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		s.handle(addr, append([]byte(nil), buf[:n]...))
	}
}

func (s *server) handle(addr *net.UDPAddr, raw []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.clock()
	h, payload, ver, err := decode(raw)
	if err != nil {
		return
	}
	switch h.Type {
	case msgQuery:
		s.replyInfo(addr)
		return
	case msgRcon:
		s.onRcon(addr, payload)
		return
	}
	if ver != version {
		return
	}
	p := s.players[addr.String()]
	if p == nil {
		if h.Type == msgHello {
			s.onHello(addr, h, payload)
		}
		return
	}
	wasSilent := p.AFK && s.now-p.Heard > 3000
	p.Heard = s.now
	if wasSilent {
		p.needRefresh, p.resumeSync = true, true
		for _, m := range p.S.pending {
			m.firstAt = s.now
			m.sentAt = 0
		}
	}
	for _, m := range p.S.receiveReady(h, payload, func(hit []byte) bool { return s.readyZombieHit(p, hit) }) {
		if s.players[p.Key] != p {
			return
		}
		s.dispatch(p, h.Seq, m.typ, m.payload)
	}
	if p.S.lateAck || p.S.heard >= ackEvery {
		s.send(p.Addr, p.S.unreliable(msgAck, nil, s.now))
	}
}

func (s *server) dispatch(p *player, seq uint16, typ byte, payload []byte) {
	if p.changing && typ != msgBye && typ != msgPing && typ != msgParty {
		return
	}
	switch typ {
	case msgSeat:
		s.onSeat(p, payload)
	case msgMeet:
		s.onMeet(p, payload)
	case msgParty:
		s.onParty(p, payload)
	case msgProfile:
		s.onProfile(p, payload, false)
	case msgBye:
		if len(payload) > 0 {
			s.onProfile(p, payload, true)
		}
		s.drop(p, "вышел")
	case msgPing:
		r := rbuf{b: payload}
		t, _ := r.u32()
		ping, _ := r.u16()
		if flags, ok := r.u8(); ok && (!p.havePingSeq || seqDelta(seq, p.pingSeq) > 0) {
			p.pingSeq, p.havePingSeq = seq, true
			p.Ping = min(int(ping), 5000)
			p.Idle = flags&2 != 0
			if !p.havePauseSeq || seqDelta(seq, p.pauseSeq) > 0 {
				p.Paused = flags&1 != 0
				p.pauseSeq, p.havePauseSeq = seq, true
				if p.Ready && p.Paused {
					s.setAFK(p, true)
				}
			}
			p.canAdopt = flags&4 != 0
			p.specialSlots = (flags >> 3) & 15
			// Previous lab clients sent 0..7 free slots and auto-recruited.
			capability, _ := r.u8()
			p.humanAI = capability == 0x80
			if hint, ok := r.u8(); ok && hint == 1 && p.Ready && !p.Paused && !p.AFK && p.pauseSeq == seq {
				// Fullscreen GTA sometimes suspends Present altogether on Alt-Tab.
				// Defer migration briefly in case this client runs in the background.
				p.pauseHint = s.now + 300
			}
		}
		w := wbuf{}
		w.u32(t)
		w.u32(uint32(s.now))
		s.sendUnrel(p, msgPong, w.b)
	case msgSync:
		s.onSync(p, seq, payload)
	case msgNew:
		s.onNew(p, payload)
	case msgDel:
		s.onDel(p, payload)
	case msgChat:
		s.onChat(p, payload)
	case msgClaim:
		s.onClaim(p, payload)
	case msgAir:
		s.onAir(p, payload)
	case msgTake:
		s.onTake(p, payload)
	case msgHit:
		s.onHit(p, payload)
	case msgEvent:
		if len(payload) > 0 && payload[0] == evDeath {
			// A late position from the previous life must not resurrect the
			// host during the restart, even if the final pose was lost.
			if e := s.world.ents[uint32(p.ID)]; e != nil && (!e.HaveSeq || seqDelta(seq, e.SyncSeq) > 0) {
				e.SyncSeq, e.HaveSeq = seq, true
			}
		}
		s.onEvent(p, payload)
	case msgStatus:
		if len(payload) >= 3 {
			r := rbuf{b: payload}
			pct, _ := r.u16()
			tier, _ := r.u8()
			p.HudPct = pct
			p.HudTier = tier
			if n, ok := r.u8(); ok {
				if n > 8 {
					n = 8
				}
				sq := make([]squadEntry, 0, n)
				for i := 0; i < int(n); i++ {
					skey, ok1 := r.str(8)
					spct, ok2 := r.u16()
					stier, ok3 := r.u8()
					if !ok1 || !ok2 || !ok3 {
						break
					}
					if len(skey) > 8 {
						skey = skey[:8]
					}
					if len(skey) > 0 {
						sq = append(sq, squadEntry{Key: skey, Pct: spct, Tier: stier})
					}
				}
				p.Squad = sq
			}
		}
	case msgCamp:
		s.onCamp(p, payload)
	case msgInv:
		s.onInv(p, payload)
	case msgGive:
		s.onGive(p, payload)
	case msgMatch:
		s.onMatch(p, payload)
	case msgState:
		s.onState(p, payload)
	}
}

func (s *server) modeParam() byte {
	if s.auto == 0 || s.auto == 1 {
		return 0xFF
	}
	if s.auto == 3 {
		return s.holdLoc
	}
	return 0
}

func (s *server) replyInfo(addr *net.UDPAddr) {
	w := wbuf{}
	w.str(s.cfg.Hostname, maxName)
	w.str(s.mode, maxName)
	w.str(s.mapName, maxName)
	w.u16(uint16(len(s.players)))
	w.u16(uint16(s.cfg.MaxPlayers))
	w.u8(byte(s.auto))
	w.u8(s.modeParam())
	w.u16(protoVersion)
	s.sendLoose(addr, msgInfo, w.b)
}

func (s *server) kickAddr(addr *net.UDPAddr, reason string) {
	w := wbuf{}
	w.str16(reason)
	s.sendLoose(addr, msgKick, w.b)
}

func (s *server) onHello(addr *net.UDPAddr, h header, payload []byte) {
	r := rbuf{b: payload}
	nick, ok := r.str(maxName)
	if !ok {
		return
	}
	ver, _ := r.u16()
	lang := "ru"
	if l, okL := r.str(8); okL {
		if nl := normLang(l); nl != "" {
			lang = nl
		}
	}
	if ver != protoVersion {
		if lang == "en" {
			s.kickAddr(addr, fmt.Sprintf("Client version %d, server %d. Please update the client.", ver, protoVersion))
		} else {
			s.kickAddr(addr, fmt.Sprintf("Версия клиента %d, сервер %d. Обновите клиент через лаунчер.", ver, protoVersion))
		}
		return
	}
	if b, mins, banned := s.checkBan(addr.IP.String()); banned {
		if lang == "en" {
			msg := fmt.Sprintf("You are banned for %d min", mins)
			if b.Reason != "" {
				msg += " (" + b.Reason + ")"
			}
			s.kickAddr(addr, msg)
		} else {
			msg := fmt.Sprintf("Вы забанены еще на %d мин", mins)
			if b.Reason != "" {
				msg += " (" + b.Reason + ")"
			}
			s.kickAddr(addr, msg)
		}
		return
	}
	// A client that lost its session (game restart, network change) comes
	// back from a new port. Replace its silent old session instead of
	// keeping a ghost next to it.
	clean := cleanNick(nick)
	if s.accounts != nil {
		ticket, ok := r.str(64)
		if !ok || !validLogin.MatchString(nick) || !s.accounts.consume(addr.IP.String(), nick, ticket) {
			if lang == "en" {
				s.kickAddr(addr, "Please sign in again")
			} else {
				s.kickAddr(addr, "Войдите в аккаунт повторно")
			}
			return
		}
		for _, o := range s.players {
			if strings.EqualFold(o.Nick, nick) {
				s.drop(o, "повторный вход")
			}
		}
	}
	for _, o := range s.players {
		if o.Addr != nil && o.Addr.IP.Equal(addr.IP) && o.Addr.Port != addr.Port && strings.EqualFold(o.Nick, clean) && s.now-o.Heard > 1000 {
			s.drop(o, "reconnected")
			break
		}
	}
	if len(s.players) >= s.cfg.MaxPlayers {
		if lang == "en" {
			s.kickAddr(addr, "Server is full")
		} else {
			s.kickAddr(addr, "Сервер полон")
		}
		return
	}
	n := 0
	for _, o := range s.players {
		if o.Addr.IP.Equal(addr.IP) {
			n++
		}
	}
	if n >= 8 {
		if lang == "en" {
			s.kickAddr(addr, "Too many connections from this IP")
		} else {
			s.kickAddr(addr, "Слишком много подключений с одного адреса")
		}
		return
	}
	id := s.freeID()
	if id == 0 {
		return
	}
	nick = s.uniqueNick(clean)
	p := &player{
		mode: s.mode, ID: id, Nick: nick, Lang: lang, Addr: addr, Key: addr.String(), S: newSession(),
		Heard: s.now, JoinedAt: s.now, SpawnShieldUntil: s.now + 4000,
		Color: nickColor(nick), HP: 100,
		stream: make(map[uint32]bool), dirty: make(map[uint32]bool), lastSent: make(map[uint32]int64),
	}
	p.sharedSeats = len(r.b) == 1 && r.b[0] == 1
	p.playMode = s.auto
	if s.auto == 4 {
		p.versusSide = s.versusAssignment()
	}
	if s.accounts != nil && !s.loadProfile(p) {
		s.kickAddr(addr, tr(p, "Не удалось загрузить профиль", "Could not load your profile"))
		return
	}
	p.S.observe(h.Seq)
	s.players[p.Key] = p
	s.byID[id] = p
	if s.host == 0 || (s.byID[s.host] != nil && s.byID[s.host].AFK) {
		s.host = id
		s.broadcastMatch(p)
	}
	fmt.Printf("+ %s (%s) id=%d\n", nick, addr, id)
	s.sendRel(p, msgWelcome, s.welcomePayload(p))
	if p.sharedSeats {
		s.sendRel(p, msgSeat, []byte{seatsAvailable})
		s.preparePopulation(p)
		s.sendTakenPickups(p)
	}
	// The profile can release the native spawn gate immediately. Send
	// the current arena first, even if the world snapshot takes many packets.
	s.sendMatch(p)
	if s.accounts != nil {
		s.sendProfile(p)
	}
	s.sendWorld(p)
	s.restoreGroup(p)
	if s.evacActive {
		s.sendEvac(p)
	}
	online := 0
	for _, o := range s.players {
		if o.changing {
			continue
		}
		online++
		if o != p {
			s.sendRel(o, msgJoin, joinPayload(p))
			s.sendRel(p, msgJoin, joinPayload(o))
			if o.AFKSince > 0 {
				s.sendRel(p, msgAfk, afkPayload(o.ID, true, o.AFKSince, o.AFK))
			}
		}
	}
	s.sysL(p,
		fmt.Sprintf("Режим: %s (%s) | Чат: F6 | Команды: /help", s.mode, s.mapName),
		fmt.Sprintf("Mode: %s (%s) | Chat: F6 | Commands: /help", s.mode, s.mapName),
	)
	s.sysAllL(
		fmt.Sprintf("%s зашёл. Игроков: %d", nick, online),
		fmt.Sprintf("%s joined. Players: %d", nick, online),
	)
}

func (s *server) freeID() uint16 {
	for id := uint16(1); id < uint16(s.cfg.MaxPlayers)+1 && id < firstWorldID; id++ {
		if s.byID[id] == nil && s.world.ents[uint32(id)] == nil {
			return id
		}
	}
	return 0
}

func (s *server) uniqueNick(nick string) string {
	taken := func(n string) bool {
		for _, p := range s.players {
			if strings.EqualFold(p.Nick, n) {
				return true
			}
		}
		return false
	}
	if !taken(nick) {
		return nick
	}
	for i := 2; i < 100; i++ {
		alt := fmt.Sprintf("%s%d", nick, i)
		if !taken(alt) {
			return alt
		}
	}
	return fmt.Sprintf("Survivor%d", s.now%1000)
}

func nickColor(nick string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(nick); i++ {
		h ^= uint32(nick[i])
		h *= 16777619
	}
	r := 110 + (h & 0x7F)
	g := 110 + ((h >> 8) & 0x7F)
	b := 110 + ((h >> 16) & 0x7F)
	return 0xFF000000 | (r << 16) | (g << 8) | b
}

func (s *server) welcomePayload(p *player) []byte {
	w := wbuf{}
	w.u16(p.ID)
	w.str(s.mode, maxName)
	w.str(s.mapName, maxName)
	w.str(s.cfg.Hostname, maxName)
	w.u8(byte(s.auto))
	w.u8(s.hour)
	w.u8(s.minute)
	w.u16(s.weather)
	w.u32(uint32(s.now))
	w.u16(uint16(s.cfg.Stream))
	w.u32(p.Color)
	w.str(p.Nick, maxName)
	w.u8(s.day)
	w.u8(s.month)
	w.u8(s.wday)
	w.u16(uint16(s.cfg.RescueSeconds))
	if s.auto == 4 {
		w.u8(p.versusSide)
	}
	s.escapePayload(&w)
	return w.b
}

func joinPayload(p *player) []byte {
	w := wbuf{}
	w.u16(p.ID)
	w.str(p.Nick, maxName)
	w.u32(p.Color)
	return w.b
}

func afkPayload(id uint16, afk bool, since int64, paused bool) []byte {
	w := wbuf{}
	w.u16(id)
	if afk {
		w.u8(1)
		w.u32(uint32(since))
	} else {
		w.u8(0)
		w.u32(0)
	}
	if paused {
		w.u8(1)
	} else {
		w.u8(0)
	}
	return w.b
}

func (s *server) setAFK(p *player, afk bool) {
	// Standing still (or reading the chat) is visible on the name tag.
	// Only a stopped simulation can halt the clock or migrate its NPCs.
	away := afk || p.Idle
	changed := away != (p.AFKSince > 0) || p.AFK != afk
	if changed {
		p.AFKSince = 0
		if away {
			p.AFKSince = max(int64(1), s.now)
		}
		payload := afkPayload(p.ID, away, p.AFKSince, afk)
		for _, o := range s.players {
			s.sendRel(o, msgAfk, payload)
		}
	}
	if p.AFK == afk {
		return
	}
	p.AFK = afk
	if !afk {
		p.needRefresh, p.resumeSync = true, true
		s.resumeScripts(p)
		if h := s.byID[s.host]; h != nil && h.AFK && p.Ready && !p.Dead {
			s.host = p.ID
			s.broadcastMatch(nil)
		}
		return
	}
	p.seats.enter = 0
	p.zoneLeader = 0
	load := s.pedLoad()
	for _, id := range s.world.owned(p.ID) {
		if e := s.world.ents[id]; e != nil {
			s.migratePaused(p, e, load)
		}
	}
	if s.host == p.ID {
		if next := s.preferredHost(); next != 0 && next != s.host {
			s.host = next
			s.broadcastMatch(nil)
		}
	}
}

func normLang(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ru", "rus", "russian", "рус", "русский":
		return "ru"
	case "en", "eng", "english", "англ", "английский":
		return "en"
	}
	return ""
}

func tr(p *player, ru, en string) string {
	if p != nil && p.Lang == "en" {
		return en
	}
	return ru
}

func (s *server) sys(p *player, text string) {
	s.sendRel(p, msgChat, chatPayload(0xFFFF, 1, text))
}

func (s *server) sysL(p *player, ru, en string) {
	s.sys(p, tr(p, ru, en))
}

func (s *server) sysAll(text string) {
	fmt.Println("*", text)
	payload := chatPayload(0xFFFF, 1, text)
	for _, p := range s.players {
		s.sendRel(p, msgChat, payload)
	}
}

func (s *server) sysAllL(ru, en string) {
	fmt.Println("*", ru)
	pRu := chatPayload(0xFFFF, 1, ru)
	pEn := chatPayload(0xFFFF, 1, en)
	for _, p := range s.players {
		if p.Lang == "en" {
			s.sendRel(p, msgChat, pEn)
		} else {
			s.sendRel(p, msgChat, pRu)
		}
	}
}

func chatPayload(from uint16, kind byte, text string) []byte {
	w := wbuf{}
	w.u16(from)
	w.u8(kind)
	w.str16(cleanText(text, 400))
	return w.b
}

func (s *server) onChat(p *player, payload []byte) {
	r := rbuf{b: payload}
	text, ok := r.str16()
	if !ok {
		return
	}
	text = strings.TrimSpace(cleanText(text, maxChat))
	if text == "" {
		return
	}
	if text[0] == '/' {
		s.command(p, text)
		return
	}
	fmt.Printf("[%s] %s\n", p.Nick, text)
	line := chatPayload(p.ID, 0, text)
	for _, o := range s.players {
		s.sendRel(o, msgChat, line)
	}
}

// --- entities ---------------------------------------------------------------

// An object can arrive before its parent, or a full wave may briefly
// lack room for a new ped. A zero id releases only this pending NEW.
func (s *server) bindLater(p *player, key uint32) {
	if !p.sharedSeats {
		return
	}
	w := wbuf{}
	w.u32(key)
	w.u32(0)
	s.sendRel(p, msgBind, w.b)
}

func (s *server) onNew(p *player, payload []byte) {
	r := rbuf{b: payload}
	key, ok1 := r.u32()
	kind, ok2 := r.u8()
	model, ok3 := r.u16()
	spawn, ok4 := r.blob()
	state, ok5 := r.blob()
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || kind < kindPed || kind > kindObject {
		return
	}
	if _, _, _, ok := blobPos(state); !ok {
		return
	}
	if key == 0 && s.arenaLife(p) && arenaTransit(state) {
		// Keep the previous binding and its skin until placement is done.
		s.bindLater(p, key)
		return
	}
	if key == 0 && kind != kindPed {
		return
	}
	anchor, _ := r.u32()
	if s.auto == 5 && (kind == kindVeh && model == 425 || kind == kindPed && len(spawn) > 0 && spawn[0] == 27) {
		// A_HUNT pilots and aircraft belong to their arena script, never
		// to a permanent map placement that another game can inherit.
		anchor = 0
	}
	if kind == kindObject {
		if !s.validObject(p, model, state) {
			s.bindLater(p, key)
			return
		}
		if objectParent(state) != 0 {
			anchor = 0
		}
	}
	if kind == kindPickup {
		anchor = 0
		x, y, z, _ := blobPos(state)
		if _, ok := s.auth.takenPickups[pickupAt(model, x, y, z)]; ok {
			// The client has not received a binding for this NEW yet.
			s.tellTaken(p, 0, key, 0)
			return
		}
	}
	if key == 0 {
		state = s.acceptSeat(p, state)
		anchor = 0
	}
	if key != 0 && kind == kindPed {
		// Infected and personal NPCs are never shared placements. An
		// overlapping spawn with a matching skin must not merge two teams.
		if len(spawn) >= 1 && (spawn[0] == pedZombie || spawn[0] == pedSquad && len(spawn) >= 6 && spawn[5] != 0) {
			anchor = 0
		}
		// In-flight re-announces may arrive after a pause or the return of
		// the script. They must not register the same GTA body a second time.
		if len(p.lent) != 0 && p.lent[key] != nil {
			return
		}
		if bound := s.world.ents[s.world.byKey[ownerKey(p.ID, key)]]; bound != nil && (bound.awaitingBody || bound.script != nil) {
			w := wbuf{}
			w.u32(key)
			w.u32(bound.ID)
			s.sendRel(p, msgBind, w.b)
			return
		}
	}
	var a *entity
	var carKey uint64
	if kind == kindVeh && p.profile.HasParty {
		slot, ok := r.u8()
		if ok && slot > 0 && int(slot) <= len(p.profile.CarKeys) && p.profile.Party.Cars[slot-1].Model == model &&
			p.profile.Party.Vehicles&(1<<(slot-1)) != 0 {
			carKey = p.profile.CarKeys[slot-1]
			if other := s.activeRide(carKey); other != nil && other.Model == model && other.Owner != p.ID {
				a = other
			}
			// A restored car must never merge with an unrelated generator slot.
			anchor = 0
		}
	}
	if anchor != 0 && s.world.byKey[ownerKey(p.ID, key)] == 0 {
		x, y, z, _ := blobPos(state)
		a = s.world.twinOf(p.ID, kind, model, anchor, x, y, z, func(e *entity) bool {
			return e.Kind == kindVeh && s.vehHasPlayer(e.ID) || e.Kind == kindObject && !samePlacement(e.State, state)
		})
	}
	if a != nil {
		if a.Twins == nil {
			a.Twins = make(map[uint16]uint32)
		}
		a.Twins[p.ID] = key
		w := wbuf{}
		w.u32(key)
		w.u32(a.ID)
		s.sendRel(p, msgTwin, w.b)
		if !p.stream[a.ID] {
			p.stream[a.ID] = true
			s.sendRel(p, msgNew, newPayload(a, s.now))
		}
		return
	}
	if key != 0 && anchor == 0 && s.world.byKey[ownerKey(p.ID, key)] == 0 && !s.allowWaveSpawn(p, kind, spawn) {
		s.bindLater(p, key)
		return
	}
	reclaim := kind == kindObject && s.reclaimBags(p, key, model, state)
	at, first := s.firstZombieStamp(p, key, kind, spawn, r.b)
	e, replaced := s.world.register(p.ID, key, kind, model, spawn, state, at)
	e.firstStamp = first
	replaced = replaced || reclaim
	if carKey != 0 {
		e.CarKey = carKey
	}
	if replaced || key == 0 {
		e.HaveSeq = false
	}
	e.Anchor = anchor
	w := wbuf{}
	w.u32(key)
	w.u32(e.ID)
	s.sendRel(p, msgBind, w.b)
	if key == 0 {
		joining := !p.Ready
		s.notePlayer(p, state)
		p.Ready = true
		if joining && !p.resumeSync {
			s.refreshGates(p)
		}
		p.LastSync = s.now
		p.needRefresh = true
		if (joining || !p.zoneKnown) && p.sharedSeats {
			s.updatePopulation()
		}
	}
	for _, o := range s.players {
		if o == p {
			continue
		}
		if o.AFK && s.now-o.Heard > 3000 {
			continue
		}
		if o.stream[e.ID] {
			if replaced {
				delete(o.dirty, e.ID)
				s.sendRel(o, msgNew, newPayload(e, s.now))
			}
		} else if s.wants(o, e, false) {
			// A burst from the native generators can fill the stream between
			// refreshes. Rank the batch before sending NEW instead of showing
			// it for a frame and then immediately sending DEL.
			if !e.isPlayer() && len(o.stream) >= streamCap(e.Kind) {
				o.needRefresh = true
				continue
			}
			o.stream[e.ID] = true
			s.sendRel(o, msgNew, newPayload(e, s.now))
		}
	}
}

func newPayload(e *entity, now int64) []byte {
	w := wbuf{}
	w.u32(e.ID)
	w.u16(e.Owner)
	w.u8(e.Kind)
	w.u16(e.Model)
	w.blob(e.Spawn)
	w.blob(e.State)
	w.u32(uint32(e.StateAt))
	return w.b
}

func (s *server) notePlayer(p *player, state []byte) {
	if x, y, z, ok := blobPos(state); ok {
		p.X, p.Y, p.Z = x, y, z
	}
	if car, seat, ok := pedCar(state); ok {
		p.Car, p.Seat = car, seat
	}
	if hp, ar, ok := pedHealth(state); ok {
		p.HP, p.Armour = hp, ar
	}
	if len(state) >= pedStateMin {
		wasDead := p.Dead
		p.Dead = state[pedStateFlags]&pedFlagDead != 0
		if wasDead && !p.Dead {
			// The old owner can have ignored NEW for an actor it still
			// controlled when it died. SYNC alone cannot recreate it.
			p.rebuildWorld, p.resumeSync, p.needRefresh = true, true, true
			if s.now+4000 > p.SpawnShieldUntil {
				p.SpawnShieldUntil = s.now + 4000
			}
			if s.match.Active {
				s.sendMatch(p)
			}
		}
	}
	if len(state) > pedStateMin {
		p.Area = state[len(state)-1]
	}
}

func (s *server) onSync(p *player, seq uint16, payload []byte) {
	// SYNC is unordered. A late position from before Esc must neither
	// grant a second life to a frozen entity nor cancel the pause.
	if p.Paused && p.havePauseSeq && seqDelta(seq, p.pauseSeq) <= 0 {
		return
	}
	r := rbuf{b: payload}
	t, ok := r.u32()
	if !ok {
		return
	}
	at := s.now + int64(int32(t-uint32(s.now)))
	if at > s.now+50 {
		at = s.now + 50
	} else if at < s.now-2000 {
		at = s.now
	}
	n, ok := r.u8()
	if !ok {
		return
	}
	teleported := false
	for i := 0; i < int(n); i++ {
		id, ok1 := r.u32()
		state, ok2 := r.blob()
		if !ok1 || !ok2 {
			break
		}
		early := id == 0
		if early {
			id, state = s.earlyZombie(p, state)
			if id == 0 {
				continue
			}
		}
		e := s.world.ents[id]
		if e == nil || e.Owner != p.ID {
			if id == uint32(p.ID) {
				p.LostSyncs++
			}
			continue
		}
		if e.awaitingBody || e.Kind == kindPed && len(state) < pedStateMin || e.Kind == kindVeh && len(state) < vehStateMin {
			continue
		}
		if e.HaveSeq && seqDelta(seq, e.SyncSeq) <= 0 {
			if id == uint32(p.ID) {
				p.LateSyncs++
			}
			continue
		}
		sampleAt := at
		if sampleAt < e.StateAt {
			if !e.HaveSeq || seqDelta(seq, e.SyncSeq) <= 0 {
				if id == uint32(p.ID) {
					p.LateSyncs++
				}
				continue
			}
			// Newer transport packet whose timestamp shifted slightly back during
			// client clock calibration: keep timestamps monotonic instead of dropping.
			sampleAt = e.StateAt + 1
		}
		x, y, z, validPos := blobPos(state)
		if !validPos {
			continue
		}
		if id == uint32(p.ID) && s.arenaLife(p) && arenaTransit(state) {
			continue
		}
		if id == uint32(p.ID) && p.tpUntil != 0 {
			// A reliable SPAWN can still be in flight while SYNC reports the
			// old street. Do not tear down the new stream and recreate its
			// entire crowd twice. Keep processing other actors in this packet.
			dz := z - p.Z
			if s.now < p.tpUntil && !p.Dead && state[pedStateFlags]&pedFlagDead == 0 &&
				dist2(x, y, p.X, p.Y)+dz*dz > 32*32 {
				continue
			}
			p.tpUntil = 0
		}
		if e.Kind == kindObject && !s.validObject(p, e.Model, state) {
			continue
		}
		if id == uint32(p.ID) {
			state = s.acceptSeat(p, state)
		}
		var road []byte
		if e.Kind == kindVeh && n == 1 && len(r.b) > 0 {
			road = driverRoad(p, e, sampleAt, state, r.b)
		}
		e.SyncSeq, e.HaveSeq = seq, true
		if !early {
			e.firstStamp = 0
		}
		s.world.setState(e, state, sampleAt)
		if road != nil {
			s.shareRoad(e, road)
		}
		if e.CarKey != 0 {
			s.rememberWreck(e)
		}
		if id == uint32(p.ID) {
			p.LastSync = s.now
			if !p.havePauseSeq || seqDelta(seq, p.pauseSeq) > 0 {
				p.Paused = false
				p.pauseHint = 0
				p.pauseSeq, p.havePauseSeq = seq, true
				if p.AFK {
					s.setAFK(p, false)
				}
			}
			ox, oy, oz := p.X, p.Y, p.Z
			s.notePlayer(p, state)
			if p.Ready {
				dx, dy, dz := p.X-ox, p.Y-oy, p.Z-oz
				if dx*dx+dy*dy+dz*dz > 50*50 {
					teleported = true
				}
			}
		}
		for _, o := range s.players {
			if o.stream[id] {
				o.dirty[id] = true
			}
		}
	}
	if teleported {
		p.needRefresh = false
		s.refreshStreams(p)
	}
}

func (s *server) onDel(p *player, payload []byte) {
	var load map[uint16]int
	r := rbuf{b: payload}
	n, ok := r.u8()
	if !ok {
		return
	}
	var gone []uint32
	for i := 0; i < int(n); i++ {
		id, ok := r.u32()
		if !ok {
			break
		}
		e := s.world.ents[id]
		if e == nil || e.isPlayer() {
			continue
		}
		if e.Owner != p.ID {
			if e.script != nil && e.script.home == p {
				if e.squadMember() {
					s.retireGuard(e)
				} else {
					e.clearScript()
				}
			}
			// a game that showed its own entity as this one's twin let go of it
			delete(e.Twins, p.ID)
			continue
		}
		if e.Kind == kindVeh {
			if heir := s.occupantExcept(id, p.ID); heir != nil {
				key := uint32(0x7F000000) | id
				if k, ok := e.Twins[heir.ID]; ok {
					key = k
				}
				s.handOffTo(e, heir, key)
				continue
			}
		}
		if s.returnScript(e) {
			continue
		}
		// DEL before CLAIM means the selected peer never had a usable copy.
		// After CLAIM a DEL is a genuine despawn and must not resurrect it.
		if e.adoptionTried != nil {
			if load == nil {
				load = s.pedLoad()
			}
			if s.adoptZombie(e, load) {
				continue
			}
		}
		if s.returnLoan(e, p) || len(e.Twins) > 0 && s.handOff(e) {
			continue
		}
		s.world.remove(id)
		gone = append(gone, id)
	}
	s.unstream(gone)
}

func ownerPacket(w wbuf, e *entity) []byte {
	if e.Kind == kindVeh && len(e.State) >= vehStateMin {
		w.u8(2)
		w.blob(e.State)
	}
	return w.b
}

func (s *server) handOffTo(e *entity, heir *player, key uint32) {
	s.transferOwner(e, heir, key, false)
}

func (s *server) transferOwner(e *entity, heir *player, key uint32, resume bool) {
	old := e.Owner
	s.world.transfer(e, heir.ID, key)
	e.inherited = resume
	oldP := s.byID[old]
	if oldP != nil && oldP != heir && oldP.AFK {
		oldP.stream[e.ID] = true
	} else {
		delete(e.Twins, old)
	}
	delete(heir.stream, e.ID)
	delete(heir.dirty, e.ID)
	delete(heir.lastSent, e.ID)
	w := wbuf{}
	w.u32(e.ID)
	w.u16(heir.ID)
	if resume {
		w.u8(1)
		w.u8(e.Spawn[4])
		w.u8(e.Spawn[0])
		if e.Spawn[0] == pedSquad {
			if e.threat.until > s.now {
				w.u16(e.threat.id)
				w.u16(uint16(e.threat.until - s.now))
			} else if heir.sharedSeats {
				w.u16(0)
				w.u16(0)
			}
		}
		// Transfer the current health even if the last movement packet was lost.
		if heir.sharedSeats {
			hp, ar, _ := pedHealth(e.State)
			w.u16(hp)
			w.u8(ar)
		}
	}
	// A paused passenger may have missed every movement packet since
	// the driver joined. Deliver the final car state with ownership.
	s.sendRel(heir, msgOwner, ownerPacket(w, e))
	for _, o := range s.players {
		if o != heir && o.stream[e.ID] {
			s.sendRel(o, msgOwner, w.b)
		}
	}
}

// handOff gives an entity its owner let go of to another player so it stays
// smoothly in the world without vanishing or respawning. Twins (camp/parked
// slots) are preferred; otherwise any live vehicle or NPC already streamed to
// a nearby player is handed off to the closest one.
func (s *server) handOff(e *entity) bool {
	if e.isPlayer() {
		return false
	}
	if e.Kind == kindPed {
		// Never promote a render-only special or human after its AI
		// handoff failed. A real twin already has its own script.
		if len(e.Twins) == 0 && len(e.Spawn) >= 5 && (e.Spawn[4] != 0 || (len(e.Spawn) >= 6 && e.Spawn[5] != 0)) {
			return false
		}
		if hp, _, ok := pedHealth(e.State); ok && hp == 0 {
			return false
		}
		// A ZOMBSYS ped without a twin needs AI adoption, never raw handoff.
		if len(e.Twins) == 0 && len(e.Spawn) >= 5 && e.Spawn[0] == pedZombie {
			return false
		}
		// In wave modes (hold/crazy/versus), drop unanchored transient wave mobs cleanly
		// instead of handing them off (avoids orphaned ped_bkp threads & AI pile-ups).
		if e.Anchor == 0 && isWaveMode(s.mode) {
			return false
		}
	}
	if e.Kind == kindVeh && e.Anchor == 0 && isWaveMode(s.mode) && !s.vehHasPlayer(e.ID) {
		// Drop AI-piloted wave vehicles (e.g. A_HUNT Hunter helicopters) when their
		// owner leaves/dies instead of handing them off without an AI script thread
		// (which leaves helicopters hanging frozen in mid-air).
		return false
	}
	old := e.Owner
	var heir *player
	var key uint32
	if len(e.Twins) > 0 {
		id, k, ok := s.world.heir(e, func(pid uint16) (float32, float32, bool) {
			q := s.byID[pid]
			if q == nil || pid == old || q.AFK || q.Paused || q.Dead || q.SpecTarget != 0 {
				return 0, 0, false
			}
			return q.X, q.Y, true
		})
		if ok {
			heir, key = s.byID[id], k
		}
	}
	if heir == nil && (e.Kind == kindVeh || e.Kind == kindPed) {
		maxR := s.cfg.Stream + 50
		bestScore := maxR*maxR + 1e6
		for _, q := range s.players {
			if q.ID == old || q.AFK || q.Paused || q.Dead || q.SpecTarget != 0 || !q.stream[e.ID] {
				continue
			}
			d := dist2(q.X, q.Y, e.X, e.Y)
			if d > maxR*maxR {
				continue
			}
			// Prefer closer & lower-ping active owners.
			score := d + float32(q.Ping)*25
			if score < bestScore {
				bestScore, heir = score, q
			}
		}
		if heir != nil {
			key = uint32(0x7F000000) | e.ID
		}
	}
	if heir == nil {
		return false
	}
	s.handOffTo(e, heir, key)
	return true
}

// unstream tells everyone who still had these entities to drop them.
func (s *server) unstream(ids []uint32) {
	if len(ids) == 0 {
		return
	}
	if len(s.bikeBags) != 0 {
		for _, id := range ids {
			if child, ok := s.bikeBags[id]; ok {
				delete(s.bikeBags, id)
				if e := s.world.ents[child]; e != nil && e.Owner == 0 {
					s.world.remove(child)
					ids = append(ids, child)
				}
			}
		}
	}
	for _, o := range s.players {
		var mine []uint32
		for _, id := range ids {
			delete(o.lastSent, id)
			if o.stream[id] {
				delete(o.stream, id)
				delete(o.dirty, id)
				mine = append(mine, id)
			}
		}
		s.sendDel(o, mine)
	}
}

func (s *server) sendDel(p *player, ids []uint32) {
	for len(ids) > 0 {
		n := len(ids)
		if n > 200 {
			n = 200
		}
		w := wbuf{}
		w.u8(byte(n))
		for _, id := range ids[:n] {
			w.u32(id)
		}
		s.sendRel(p, msgDel, w.b)
		ids = ids[n:]
	}
}

func (s *server) vehHasPlayer(id uint32) bool {
	for _, q := range s.players {
		if q.Car == id {
			return true
		}
	}
	return false
}

func (s *server) vehNeedsMargin(p *player, e *entity) bool {
	if e.Kind != kindVeh {
		return false
	}
	if s.vehHasPlayer(e.ID) || e.Trailer != 0 {
		return true
	}
	for _, other := range s.world.ents {
		if other.Kind == kindVeh && other.Trailer == e.ID && (s.vehHasPlayer(other.ID) || other.Owner == p.ID || p.stream[other.ID]) {
			return true
		}
	}
	return false
}

func (s *server) pedNeedsMargin(p *player, e *entity) bool {
	if e.Kind != kindPed || e.Car == 0 {
		return false
	}
	v := s.world.ents[e.Car]
	if v == nil {
		return false
	}
	return v.Owner == p.ID || p.stream[v.ID] || s.vehNeedsMargin(p, v)
}

func (s *server) wants(p *player, e *entity, have bool) bool {
	if e.Owner == p.ID || !p.Ready {
		return false
	}
	// The garage needs a live handle to the same body while another
	// player drives it, even outside the ordinary stream radius.
	if p.Car == e.ID || p.hasGarageCar(e) || (e.script != nil && e.script.home == p) || have && e.hasTwin(p) {
		return true
	}
	if e.isPlayer() {
		if owner := s.byID[uint16(e.ID)]; owner != nil && owner.SpecTarget != 0 {
			return false
		}
		return true
	}
	r := s.cfg.Stream
	if have {
		r += 40
	}
	// Trailer lookup scans the world. Only the 50m fringe needs it.
	x, y := e.X, e.Y
	if e.Kind == kindObject {
		if to := objectParent(e.State); to != 0 {
			parent := s.world.ents[to]
			if parent == nil {
				return false
			}
			x, y = parent.X, parent.Y
		}
	}
	if e.Kind == kindPed && e.Car != 0 {
		if ride := s.world.ents[e.Car]; ride != nil && ride.Kind == kindVeh {
			x, y = ride.X, ride.Y
		}
	}
	d := dist2(p.X, p.Y, x, y)
	return d <= r*r || (d <= (r+50)*(r+50) && (s.vehNeedsMargin(p, e) || s.pedNeedsMargin(p, e)))
}

// Per-client stream caps sized to fit safely inside stock GTA SA pools
// (140 peds, 110 vehicles) even with 32 players sharing one arena.
// Remote players and player-occupied vehicles are NEVER capped.
const (
	maxStreamPeds = 65
	maxStreamVehs = 35
	maxStreamObj  = 60
)

func streamCap(kind byte) int {
	switch kind {
	case kindPed:
		return maxStreamPeds
	case kindVeh:
		return maxStreamVehs
	default:
		return maxStreamObj
	}
}

// A twin is already a native handle in this game. Evicting it cannot
// free a pool slot: the client gives it back to its script and announces
// it again. Keep the binding until that handle or its owner lets go.
func (e *entity) hasTwin(p *player) bool {
	_, ok := e.Twins[p.ID]
	return ok
}

func (s *server) refreshStreams(p *player) {
	vehOcc := make(map[uint32]bool, len(s.players))
	for _, q := range s.players {
		if q.Car != 0 {
			vehOcc[q.Car] = true
		}
	}
	want := make(map[uint32]bool, len(p.stream)+16)
	var pedCands, vehCands, objCands []*entity
	for id, e := range s.world.ents {
		have := p.stream[id]
		if !s.wants(p, e, have) {
			continue
		}
		if e.isPlayer() || have && e.hasTwin(p) || p.hasGarageCar(e) || (e.script != nil && e.script.home == p) || (e.Kind == kindVeh && vehOcc[id]) || (e.Kind == kindPed && e.Car != 0 && vehOcc[e.Car]) {
			want[id] = true
			continue
		}
		switch e.Kind {
		case kindPed:
			pedCands = append(pedCands, e)
		case kindVeh:
			vehCands = append(vehCands, e)
		default:
			objCands = append(objCands, e)
		}
	}
	// At a full pool, keep the current body until a replacement is
	// clearly closer. Equal distances must not depend on map iteration.
	rank := func(e *entity) float64 {
		d := math.Sqrt(float64(dist2(p.X, p.Y, e.X, e.Y)))
		if p.stream[e.ID] {
			d -= 12
		}
		return d
	}
	nearer := func(a, b *entity) bool {
		da, db := rank(a), rank(b)
		return da < db || da == db && a.ID < b.ID
	}
	// Prioritize special infected & player squadmates, then nearest entities.
	pedPrio := func(e *entity) int {
		if len(e.Spawn) >= 5 && e.Spawn[4] > 0 {
			return 0 // special infected (Tank/Hunter/Charger/Witch)
		}
		if e.squadMember() {
			return 1 // player squadmates
		}
		return 2
	}
	if len(pedCands) > maxStreamPeds {
		sort.Slice(pedCands, func(i, j int) bool {
			pi, pj := pedPrio(pedCands[i]), pedPrio(pedCands[j])
			if pi != pj {
				return pi < pj
			}
			return nearer(pedCands[i], pedCands[j])
		})
		pedCands = pedCands[:maxStreamPeds]
	}
	for _, e := range pedCands {
		want[e.ID] = true
	}
	if len(vehCands) > maxStreamVehs {
		sort.Slice(vehCands, func(i, j int) bool {
			return nearer(vehCands[i], vehCands[j])
		})
		vehCands = vehCands[:maxStreamVehs]
	}
	for _, e := range vehCands {
		want[e.ID] = true
	}
	if len(objCands) > maxStreamObj {
		sort.Slice(objCands, func(i, j int) bool {
			a, b := objCands[i], objCands[j]
			carriedA := a.Kind == kindObject && objectParent(a.State) != 0
			carriedB := b.Kind == kindObject && objectParent(b.State) != 0
			if carriedA != carriedB {
				return carriedA
			}
			return nearer(a, b)
		})
		objCands = objCands[:maxStreamObj]
	}
	for _, e := range objCands {
		want[e.ID] = true
	}

	var out []uint32
	for id := range p.stream {
		e := s.world.ents[id]
		if e == nil || !want[id] {
			delete(p.stream, id)
			delete(p.dirty, id)
			delete(p.lastSent, id)
			if e != nil {
				out = append(out, id)
			}
		}
	}
	s.sendDel(p, out)
	if p.resumeSync {
		// During a long pause the socket can lose the final movement of
		// another player who has since gone idle. Refresh existing copies
		// too, even when neither player has crossed a stream boundary.
		rebuild := p.rebuildWorld
		p.resumeSync, p.rebuildWorld = false, false
		s.refreshGates(p)
		s.sendGroup(p)
		for id := range p.stream {
			if e := s.world.ents[id]; e != nil && len(e.State) != 0 {
				if rebuild || e.isPlayer() || vehOcc[id] {
					s.sendResume(p, e)
					delete(p.dirty, id)
				} else {
					// The paused client discards transient snapshots even if it
					// still ACKs control messages. lastSent is not a receipt.
					p.dirty[id] = true
				}
			}
		}
	}
	// Pass 1: stream vehicles first so clients spawn them before their occupants/attachments.
	for id := range want {
		if p.stream[id] {
			continue
		}
		e := s.world.ents[id]
		if e == nil || e.Kind != kindVeh {
			continue
		}
		p.stream[id] = true
		s.sendRel(p, msgNew, newPayload(e, s.now))
	}
	// Pass 2: stream everything else (players, peds, objects, pickups).
	for id := range want {
		if p.stream[id] {
			continue
		}
		e := s.world.ents[id]
		if e == nil || e.Kind == kindVeh {
			continue
		}
		p.stream[id] = true
		s.sendRel(p, msgNew, newPayload(e, s.now))
	}
}

const syncStaleMs = 150

func (s *server) flushSync(p *player) {
	if len(p.dirty) == 0 {
		return
	}
	if p.lastSent == nil {
		p.lastSent = make(map[uint32]int64)
	}
	ids := make([]uint32, 0, len(p.dirty))
	for id := range p.dirty {
		ids = append(ids, id)
	}
	staleInfo := func(id uint32) (bool, int64) {
		at, ok := p.lastSent[id]
		if !ok {
			return true, -1
		}
		return s.now-at > syncStaleMs, at
	}
	// Precompute player-occupied vehicles once in O(P) instead of inside sort.Slice.
	vehOcc := make(map[uint32]bool, len(s.players))
	for _, q := range s.players {
		if q.Car != 0 {
			vehOcc[q.Car] = true
		}
	}
	// Players and player-occupied vehicles first, then stale (>150ms) entities
	// oldest-first to prevent starvation in dense hordes, then nearest entities.
	sort.Slice(ids, func(i, j int) bool {
		a, b := s.world.ents[ids[i]], s.world.ents[ids[j]]
		if a == nil || b == nil {
			return a != nil
		}
		if a.isPlayer() != b.isPlayer() {
			return a.isPlayer()
		}
		av := (a.Kind == kindVeh && vehOcc[a.ID]) || (a.Kind == kindPed && a.Car != 0 && vehOcc[a.Car])
		bv := (b.Kind == kindVeh && vehOcc[b.ID]) || (b.Kind == kindPed && b.Car != 0 && vehOcc[b.Car])
		if av != bv {
			return av
		}
		aStale, aAt := staleInfo(a.ID)
		bStale, bAt := staleInfo(b.ID)
		if aStale != bStale {
			return aStale
		}
		if aStale && aAt != bAt {
			return aAt < bAt
		}
		return dist2(p.X, p.Y, a.X, a.Y) < dist2(p.X, p.Y, b.X, b.Y)
	})
	packets := 0
	w := wbuf{}
	count := 0
	start := func() {
		w = wbuf{}
		w.u32(uint32(s.now))
		w.u8(0)
		count = 0
	}
	finish := func() {
		if count > 0 {
			w.b[4] = byte(count)
			s.sendUnrel(p, msgSync, w.b)
			packets++
		}
	}
	start()
	for _, id := range ids {
		e := s.world.ents[id]
		delete(p.dirty, id)
		if e == nil || len(e.State) == 0 {
			continue
		}
		if len(w.b)+7+len(e.State) > maxDatagram-hdrLen || count == 255 {
			finish()
			if packets >= 8 {
				p.dirty[id] = true
				break
			}
			start()
		}
		age := s.now - e.StateAt
		if age < 0 {
			age = 0
		}
		if age > 65535 {
			age = 65535
		}
		w.u32(id)
		w.u16(uint16(age))
		e.writeSyncState(&w)
		p.lastSent[id] = s.now
		count++
	}
	finish()
}

func (s *server) onClaim(p *player, payload []byte) {
	r := rbuf{b: payload}
	id, ok1 := r.u32()
	key, ok2 := r.u32()
	if !ok1 || !ok2 || key == 0 {
		return
	}
	e := s.world.ents[id]
	if e == nil {
		return
	}
	if other := s.world.byKey[ownerKey(p.ID, key)]; other != 0 && other != e.ID {
		return
	}
	if e.Owner == p.ID {
		if e.awaitingBody && e.Key != key {
			return
		}
		e.awaitingBody = false
		s.world.rekey(e, key)
		e.adoptionTried = nil
		return
	}
	if e.Kind != kindVeh {
		return
	}
	reply := func(owner uint16) {
		w := wbuf{}
		w.u32(id)
		w.u16(owner)
		s.sendRel(p, msgOwner, w.b)
	}
	busy := s.seatOccupant(id, 0, p) != nil || s.reserved(id, p) || (p.seats.blocked == id && s.now < p.seats.blockedUntil)
	if busy || p.Dead || p.AFK || p.Paused || p.SpecTarget != 0 || dist2(p.X, p.Y, e.X, e.Y) > 40*40 ||
		(p.sharedSeats && (p.Car != id || p.Seat != 0) && !s.nearCar(p, e, 7)) {
		reply(e.Owner)
		return
	}
	s.giveVehicle(e, p, key)
}

func (s *server) giveVehicle(e *entity, p *player, key uint32) {
	old := s.byID[e.Owner]
	s.world.transfer(e, p.ID, key)
	delete(p.stream, e.ID)
	delete(p.dirty, e.ID)
	delete(p.lastSent, e.ID)
	w := wbuf{}
	w.u32(e.ID)
	w.u16(p.ID)
	s.sendRel(p, msgOwner, ownerPacket(w, e))
	if old != nil && old != p {
		old.stream[e.ID] = true
		s.sendRel(old, msgOwner, w.b)
	}
	for _, o := range s.players {
		if o != p && o != old && o.stream[e.ID] {
			s.sendRel(o, msgOwner, w.b)
		}
	}
}

// A direct shot by an active player at an already streamed common infected
// does not depend on other actors' NEW/BIND traffic. All usual onHit checks
// still run. Keep player combat, melee and scripted events strictly ordered.
func (s *server) readyZombieHit(p *player, b []byte) bool {
	if len(b) != 13 || b[12] != 0 || !p.Ready || p.AFK || p.Paused || p.changing || p.Dead ||
		p.SpecTarget != 0 || p.pauseHint != 0 || binary.LittleEndian.Uint32(b[4:]) != uint32(p.ID) {
		return false
	}
	if !bulletWeapon(b[8]) {
		return false
	}
	id := binary.LittleEndian.Uint32(b)
	e := s.world.ents[id]
	if e == nil || !p.stream[id] || e.isPlayer() || e.Owner == p.ID || e.Kind != kindPed || e.awaitingBody ||
		e.script != nil || len(e.Spawn) < 5 || e.Spawn[0] != pedZombie || e.Spawn[4] != 0 {
		return false
	}
	owner := s.byID[e.Owner]
	return owner != nil && owner.Ready && !owner.Paused && !owner.AFK && !owner.changing
}

func (s *server) onHit(p *player, payload []byte) {
	if len(payload) != 13 || p.AFK || p.Paused || p.SpecTarget != 0 {
		return
	}
	r := rbuf{b: payload}
	target, ok1 := r.u32()
	attacker, ok2 := r.u32()
	if !ok1 || !ok2 || len(r.b) < 4 {
		return
	}
	// Validate damage sanity (u8 weapon, u16 damage in tenths of HP <= 500 HP).
	_, _ = r.u8()
	dmgTenths, okDmg := r.u16()
	if !okDmg || dmgTenths == 0 || dmgTenths > 5000 {
		return
	}
	e := s.world.ents[target]
	if e == nil || e.Owner == p.ID || (e.Kind != kindPed && e.Kind != kindVeh) ||
		(p.sharedSeats && !p.stream[target]) {
		return
	}
	if e.Kind == kindPed {
		if hp, _, ok := pedHealth(e.State); ok && hp == 0 {
			return
		}
	}
	var attEnt *entity
	if attacker != 0 {
		a := s.world.ents[attacker]
		if a == nil || a.Owner != p.ID {
			return
		}
		attEnt = a
	}
	if dist2(p.X, p.Y, e.X, e.Y) > 400*400 {
		return
	}
	owner := s.byID[e.Owner]
	if owner == nil {
		return
	}
	if e.isPlayer() && (owner.God || owner.SpecTarget != 0) {
		return
	}
	if e.isPlayer() {
		// Server-authoritative spawn shield, dead/AFK immunity, and coop squad anti-FF.
		if owner.extracted || s.waitingForRescue(owner) || owner.Dead || owner.AFK || owner.Paused || owner.pauseHint != 0 || s.now < owner.SpawnShieldUntil {
			return
		}
		if attEnt != nil && !attEnt.isPlayer() && attEnt.Kind == kindPed &&
			attEnt.squadMember() &&
			(s.auto == 3 || s.auto == 5 || s.auto == 2) {
			return
		}
	}
	var action byte
	if payload[12] != 0 {
		if payload[12] != versusContact || payload[8] != 0 {
			return
		}
		action, dmgTenths = s.versusImpact(p, attEnt, e)
		if action == 0 {
			return
		}
	}
	if attEnt != nil && attEnt.isPlayer() && (e.isPlayer() || e.squadMember() || (e.Kind == kindVeh && owner.Car == e.ID)) {
		defender := owner
		if e.squadMember() && e.script != nil {
			defender = e.script.home
		}
		s.recordSquadHit(defender, p, dmgTenths)
	}
	w := wbuf{}
	w.b = append(w.b, payload...)
	w.b[12] = action // only the server can attach an absolute health correction
	if action != 0 {
		binary.LittleEndian.PutUint16(w.b[9:], dmgTenths)
	}
	w.u16(p.ID)
	// A retransmitted melee contact can outlive the fight. Original
	// receivers ignore the optional timestamp after the sender ID.
	if e.isPlayer() && attEnt != nil && attEnt.Kind == kindPed && !attEnt.isPlayer() &&
		len(attEnt.Spawn) >= 5 && attEnt.Spawn[0] == pedZombie && attEnt.Spawn[4] == 0 && payload[8] == 0 {
		// Validate both actors at the last accepted simulation sample.
		// The victim also checks the displayed distance before reacting.
		if hp, _, ok := pedHealth(attEnt.State); !ok || hp == 0 || dist2(attEnt.X, attEnt.Y, e.X, e.Y) > 7*7 ||
			!between(attEnt.Z, e.Z-4, e.Z+4) {
			return
		}
		w.u32(uint32(s.now))
	}
	if !e.isPlayer() && (owner.AFK || owner.Paused) {
		h := s.pausedHit(e, dmgTenths)
		if h == nil {
			return
		}
		if owner.sharedSeats {
			w.b[12] = 1
			w.f32(h.hp)
			w.u8(h.armour)
			w.u16(e.Model)
		}
	}
	s.sendRel(owner, msgHit, w.b)
}

const (
	evDeath      = 1
	evExplosion  = 2
	evShot       = 3
	evPickup     = 4
	evCarFlags   = 5
	evEscaped    = 6 // a helicopter or boat took the player out
	evCarLock    = 7
	evThrow      = 8
	evEvac       = 9 // rescue helicopter/boat called: x, y, z, timerMs
	evCarWheels  = 10
	evCarFuel    = 11
	evSound3D    = 12
	evFire       = 13 // ground fire spot (molotov/flamethrower/wreckage): x, y, z, size
	evCarAct     = 14 // ped enter/exit car task: x, y, z, pedId, carId, act (1=drv,2=pass,3=exit), seat
	evBoarding   = 16
	evEvacFailed = 17
	evFlight     = 18 // in-flight position, velocity and remaining fuse
	evImpact     = 19 // one final contact for an identified projectile
	evRescueJoin = 21 // client knows the passenger ending, optional request to board
	evFence      = 22 // level fence shattered by the driver, never a script handle
	evGroundFire = 20 // active ground fire positions from one owner
	evGate       = 15 // moving gate / script door: x, y, z, model(u16), home(f32x3), cur(f32x3)
)

func (s *server) onEvent(p *player, payload []byte) {
	if len(payload) < 1 {
		return
	}
	switch payload[0] {
	case evFence:
		s.onFence(p, payload)
		return
	case evGate:
		s.onGate(p, payload)
		return
	case evFlight, evThrow, evImpact:
		s.projectileEvent(p, payload)
		return
	case evGroundFire:
		s.fireFrame(p, payload)
		return
	case evPickup:
		if len(payload) == 15 {
			if x, y, z, ok := blobPos(payload[1:]); ok {
				s.takePickup(p, binary.LittleEndian.Uint16(payload[13:]), x, y, z)
			}
		}
		return
	case evDeath:
		if p.extracted {
			return
		}
		r := rbuf{b: payload[1:]}
		killer, _ := r.u32()
		weapon, _ := r.u8()
		// The early death path suspends regular sync before the frame
		// that destroyed the driver's vehicle can reach its passengers.
		if id, ok := r.u32(); ok {
			state, ok := r.blob()
			if e := s.world.ents[id]; ok && e != nil && e.Owner == p.ID && e.Kind == kindVeh &&
				len(state) >= vehStateMin && (p.Car == id || dist2(p.X, p.Y, e.X, e.Y) < 30*30) {
				s.world.setState(e, state, s.now)
				s.rememberWreck(e)
				for _, o := range s.players {
					if o.stream[id] {
						o.dirty[id] = true
					}
				}
			}
		}
		s.forgetThreat(p.ID)
		p.Dead = true
		p.Car = 0
		p.Seat = 255
		if s.arenaLife(p) {
			// WAVES and INF_WVS keep the actor pool. A life loss does
			// not end a wave, invalidate the pilot or create new NPC ids.
			s.announceDeath(p, killer, weapon)
			return
		}
		s.forgetScripts(p)
		// Transfer before the dying client sends its restart DEL batch.
		s.saveSquadThreats(p)
		{
			load := s.pedLoad()
			var deadGone []uint32
			for _, id := range s.world.owned(p.ID) {
				e := s.world.ents[id]
				if e == nil || e.isPlayer() {
					continue
				}
				// Hold and Crazy give the respawning player a fresh native
				// squad. Keeping the old formation would stack it at the spawn.
				if isWaveMode(s.mode) && e.squadMember() && len(e.Twins) == 0 {
					s.world.remove(id)
					deadGone = append(deadGone, id)
					continue
				}
				if s.returnScript(e) || s.adoptZombie(e, load) {
					continue
				}
				if e.Anchor == 0 && isWaveMode(s.mode) &&
					(e.Kind == kindPed || (e.Kind == kindVeh && !s.vehHasPlayer(e.ID))) {
					s.world.remove(id)
					deadGone = append(deadGone, id)
				}
			}
			s.unstream(deadGone)
		}
		s.announceDeath(p, killer, weapon)
		s.leaveEvac(p)
		// In Crazy and Versus a death can be just one lost life. Only
		// a completed native match resets the arena in these modes.
		next := s.preferredHost()
		if s.match.Active && s.match.Kind != matchWar {
			o := s.byID[next]
			if o != nil && o.Ready && !o.Dead && !o.AFK {
				if s.host == p.ID {
					s.host = next
					s.broadcastMatch(nil)
				}
			} else if s.match.Kind == matchHold {
				// A paused survivor can still resume on this base. Choose a
				// fresh base only once the entire team has actually died.
				alive := false
				for _, q := range s.players {
					if q.Ready && !q.Dead && !q.changing && q.SpecTarget == 0 {
						alive = true
						break
					}
				}
				if !alive {
					s.resetMatch()
					s.broadcastMatch(nil)
				}
			}
		}
		return
	case evEvacFailed:
		if s.evacReport(p, payload[1:]) && len(payload) == 5 {
			s.cancelEvac()
			s.sysAllL("Спасение сорвалось.", "Rescue failed.")
		}
		return
	case evRescueJoin:
		s.rescueJoin(p, payload[1:])
		return
	case evBoarding:
		if !s.evacBoarding && s.now+3000 >= s.evacUntil && s.now < s.evacUntil+60000 {
			if at, model, ok := s.boardingReport(p, payload[1:]); ok {
				s.evacBoarding = true
				s.evacPickup, s.evacModel = at, model
				s.evacVehicle = s.rescueVehicle(p, at, model)
				delay := int64(30000)
				if s.evacTimeLeft > 0 {
					delay = s.evacTimeLeft
					s.evacTimeLeft = 0
				}
				s.evacUntil = s.now + delay
				s.syncEvac()
				s.sysAllL("Посадка началась! Транспорт отмечен на карте.", "Boarding! Find the rescue vehicle on your map.")
			}
		}
		return
	case evEscaped:
		if !s.evacBoarding || s.now > s.evacUntil+1000 {
			return
		}
		at, model, ok := s.boardingReport(p, payload[1:])
		goal := s.evacPickup
		if !ok || model != s.evacModel || dist2(at.x, at.y, goal.x, goal.y) > 20*20 || !between(at.z, goal.z-12, goal.z+12) ||
			dist2(p.X, p.Y, goal.x, goal.y) > 30*30 || !between(p.Z, goal.z-14, goal.z+14) {
			return
		}
		s.finishRescue(p)
		return
	case evEvac:
		if s.beaconsClosed() {
			s.sendEvac(p)
			return
		}
		if len(payload) < 17 {
			return
		}
		r := rbuf{b: payload[1:]}
		x, ok1 := r.f32()
		y, ok2 := r.f32()
		z, ok3 := r.f32()
		if !ok1 || !ok2 || !ok3 || !between(x, -15000, 15000) || !between(y, -15000, 15000) || !between(z, -80, 1500) {
			return
		}
		ms, ok := r.u32()
		if !ok || ms == 0 || ms > 480000 || p.Dead || !p.Ready {
			return
		}
		if s.accounts != nil {
			if !hasRescue(s.auto) || !p.profileReady || p.extracted || p.SpecTarget != 0 || p.Car != 0 ||
				p.Area != 0 || dist2(x, y, p.X, p.Y) > 20*20 || !between(z, p.Z-12, p.Z+12) {
				return
			}
			if !p.InvKnown || p.Inv[invRadioIdx] < 1 {
				s.sysL(p, "Для вызова спасателей нужна рация.", "You need a radio to call for rescue.")
				return
			}
			ms = uint32(s.cfg.RescueSeconds * 1000)
		}
		if s.evacActive {
			s.sendEvac(p)
			return
		}
		site, pt := s.rescueSite(x, y, z)
		if site == 0 {
			if s.accounts != nil {
				return
			}
			pt = extractionPoint{x, y, z}
			site = 1
		}
		s.evacActive, s.evacFrom, s.evacSite = true, p.ID, site
		s.evacBoarding = false
		s.evacCall++
		if s.evacCall == 0 {
			s.evacCall++
		}
		s.evacModel, s.evacVehicle, s.evacTimeLeft = 0, 0, 0
		s.evacFlare = extractionPoint{x, y, z - 1}
		s.evacPickup = pt
		s.evacX, s.evacY, s.evacZ = pt.x, pt.y, pt.z
		s.evacUntil = s.now + int64(ms)
		sec := ms / 1000
		s.sysAllL(fmt.Sprintf("%s вызвал эвакуацию! (%d:%02d)", p.Nick, sec/60, sec%60),
			fmt.Sprintf("%s called evacuation! (%d:%02d)", p.Nick, sec/60, sec%60))
		s.syncEvac()
		return
	}
	if len(payload) < 13 {
		return
	}
	typ := payload[0]
	switch typ {
	case evExplosion, evFire:
		if len(payload) != 14 || !p.Ready || p.AFK || p.Paused || p.SpecTarget != 0 ||
			typ == evExplosion && payload[13] > 12 || typ == evFire && payload[13] > 2 {
			return
		}
		x, y, z, ok := blobPos(payload[1:])
		if !ok || dist2(x, y, p.X, p.Y) > 275*275 || !between(z, p.Z-240, p.Z+240) {
			return
		}
	case evCarAct:
		if !s.carAction(p, payload) {
			return
		}
	case evShot:
		if len(payload) < 34 || len(payload) > 35 || p.Paused || p.AFK || p.SpecTarget != 0 || p.Dead || payload[17] == 0 || payload[17] > 30 {
			return
		}
		shooter := s.world.ents[binary.LittleEndian.Uint32(payload[13:])]
		x, y, z, ok := blobPos(payload[1:])
		if !ok || shooter == nil || shooter.Owner != p.ID || shooter.Kind != kindPed ||
			dist2(x, y, shooter.X, shooter.Y) > 45*45 || !between(z, shooter.Z-35, shooter.Z+35) {
			return
		}
		if _, _, _, ok := blobPos(payload[18:]); !ok {
			return
		}
		if hp, _, ok := pedHealth(shooter.State); ok && hp == 0 {
			return
		}
	case evCarFlags, evCarLock, evCarWheels:
		if len(payload) < 18 {
			return
		}
	case evSound3D:
		// 3D CLEO/BASS audio stream (TANK/HUNTER/CHARGER/WITCH/ZOMBSYS):
		// payload = u8(12) f32 x,y,z u8 vol str8 relPath -> dedup + prioritize bosses.
		if len(payload) < 16 || len(payload) > 190 {
			return
		}
		r := rbuf{b: payload[1:]}
		sx, ok1 := r.f32()
		sy, ok2 := r.f32()
		_, ok3 := r.f32()
		_, ok4 := r.u8()
		rel, ok5 := r.str(150)
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || rel == "" {
			return
		}
		allow, highPrio := s.auth.allowSound3D(rel, sx, sy, s.now, p.Area)
		if !allow {
			return
		}
		w := wbuf{}
		w.u16(p.ID)
		w.b = append(w.b, payload...)
		for _, o := range s.players {
			if o != p && o.Ready && !o.AFK && o.Area == p.Area &&
				o.allowAudio(s.now, dist2(o.X, o.Y, sx, sy), highPrio) {
				s.sendUnrel(o, msgEvent, w.b)
			}
		}
		return
	case evCarFuel:
		if len(payload) != 22 {
			return
		}
		r := rbuf{b: payload[18:]}
		if fuel, ok := r.f32(); !ok || !between(fuel, 0, 10000) {
			return
		}
	}
	x, y, _, ok := blobPos(payload[1:])
	if !ok {
		return
	}
	if typ == evExplosion && !s.auth.allowExplosion(x, y, s.now) {
		return
	}
	var mustDeliver *player
	if typ == evCarFlags || typ == evCarLock || typ == evCarWheels || typ == evCarFuel {
		r := rbuf{b: payload[13:]}
		if carID, ok := r.u32(); ok {
			if e := s.world.ents[carID]; e != nil && e.Kind == kindVeh {
				if owner := s.byID[e.Owner]; owner != nil && owner != p {
					mustDeliver = owner
				}
			}
		}
	}
	w := wbuf{}
	w.u16(p.ID)
	w.b = append(w.b, payload...)
	// Prioritize player shots over remote NPC shots and cap explosion bursts per receiver.
	shot := typ == evShot
	npcShot := false
	if shot && len(payload) >= 17 {
		sr := rbuf{b: payload[13:]}
		if shooterID, okS := sr.u32(); okS && shooterID >= firstWorldID {
			npcShot = true
		}
	}
	for _, o := range s.players {
		if o == p {
			continue
		}
		if o == mustDeliver {
			s.sendRel(o, msgEvent, w.b)
			continue
		}
		if !o.Ready || o.AFK {
			continue
		}
		d := dist2(o.X, o.Y, x, y)
		if shot {
			if !o.stream[binary.LittleEndian.Uint32(payload[13:])] {
				continue
			}
			maxD := float32(250 * 250)
			if npcShot {
				maxD = 140 * 140
			}
			if d <= maxD && ((!npcShot && o.rxPlayerShot.allow(s.now, 36)) || (npcShot && o.rxNpcShot.allow(s.now, 12))) {
				s.sendUnrel(o, msgEvent, w.b)
			}
		} else if typ == evExplosion {
			if o.Area == p.Area && d <= 350*350 && o.rxExpl.allow(s.now, 8) {
				s.sendRel(o, msgEvent, w.b)
			}
		} else if typ == evFire {
			if d <= 200*200 && o.Area == p.Area && o.rxExpl.allow(s.now, 16) {
				s.sendRel(o, msgEvent, w.b)
			}
		} else if d <= 350*350 {
			s.sendRel(o, msgEvent, w.b)
		}
	}
}

// Zombie Andreas ped types (the first spawn byte of a ped).
const (
	pedZombie = 23
	pedSquad  = 26
)

// Game damage types that have no killer.
var deathCause = map[byte]string{
	37: "сгорел",
	51: "погиб при взрыве",
	53: "утонул",
	54: "разбился",
}

var deathCauseEn = map[byte]string{
	37: "burned to death",
	51: "blew up",
	53: "drowned",
	54: "fell to their death",
}

func (s *server) announceDeath(p *player, killer uint32, weapon byte) {
	s.sysAllL(s.deathLine(p, killer, weapon), s.deathLineEn(p, killer, weapon))
}

func (s *server) deathLineEn(p *player, killer uint32, weapon byte) string {
	if weapon == 53 || weapon == 54 {
		return p.Nick + " " + deathCauseEn[weapon]
	}
	e := s.world.ents[killer]
	switch {
	case e == nil:
	case e.isPlayer():
		if k := s.byID[uint16(e.ID)]; k != nil && k != p {
			return k.Nick + " killed " + p.Nick
		}
	case e.Kind == kindVeh:
		if k := s.occupant(killer); k != nil && k != p && k.Seat == 0 {
			return k.Nick + " ran over " + p.Nick
		}
		return p.Nick + " was run over"
	case e.Kind == kindPed && len(e.Spawn) > 0:
		switch e.Spawn[0] {
		case pedZombie:
			return p.Nick + " was killed by a zombie"
		case pedSquad:
			if e.squadMember() {
				return p.Nick + " was killed by squad"
			}
		}
		return p.Nick + " was killed by an NPC"
	}
	if c, ok := deathCauseEn[weapon]; ok {
		return p.Nick + " " + c
	}
	return p.Nick + " died"
}

func (s *server) deathLine(p *player, killer uint32, weapon byte) string {
	if weapon == 53 || weapon == 54 {
		return p.Nick + " " + deathCause[weapon]
	}
	e := s.world.ents[killer]
	switch {
	case e == nil:
	case e.isPlayer():
		if k := s.byID[uint16(e.ID)]; k != nil && k != p {
			return k.Nick + " убил " + p.Nick
		}
	case e.Kind == kindVeh:
		if k := s.occupant(killer); k != nil && k != p && k.Seat == 0 {
			return k.Nick + " сбил " + p.Nick
		}
		return p.Nick + " сбит машиной"
	case e.Kind == kindPed && len(e.Spawn) > 0:
		switch e.Spawn[0] {
		case pedZombie:
			return p.Nick + " убит зомби"
		case pedSquad:
			if e.squadMember() {
				return p.Nick + " убит отрядом"
			}
		}
		return p.Nick + " убит NPC"
	}
	if c, ok := deathCause[weapon]; ok {
		return p.Nick + " " + c
	}
	return p.Nick + " погиб"
}

// --- lifecycle --------------------------------------------------------------

func (s *server) drop(p *player, reason string) {
	if s.players[p.Key] != p {
		return
	}
	fmt.Printf("- %s (%s)\n", p.Nick, reason)
	s.forgetScripts(p)
	if p.AFK {
		p.seats.nextPassengerSave = 0
		s.followPausedSeat(p)
	}
	p.saveProfile()
	s.leaveEvac(p)
	s.forgetThreat(p.ID)
	s.saveSquadThreats(p)
	delete(s.players, p.Key)
	delete(s.byID, p.ID)
	if len(s.players) == 0 {
		clear(s.auth.takenPickups)
	}
	for _, o := range s.players {
		if o.InvitedBy == p.ID {
			o.InvitedBy = 0
		}
		if o.SpecTarget == p.ID {
			s.stopSpec(o)
		}
	}
	s.leaveGroup(p, "вышел из игры", true)
	var gone []uint32
	load := s.pedLoad()
	for _, id := range s.world.owned(p.ID) {
		e := s.world.ents[id]
		if e == nil {
			continue
		}
		if e.Kind == kindVeh {
			if heir := s.occupant(id); heir != nil {
				key := uint32(0x7F000000) | id
				if k, ok := e.Twins[heir.ID]; ok {
					key = k
				}
				s.handOffTo(e, heir, key)
				continue
			}
		}
		if s.keepBags(e) {
			continue
		}
		// Crew and reserved cars without another human occupant belong
		// to this profile. Do not leave copies with the nearest spectator.
		if s.returnScript(e) || s.returnLoan(e, p) || !p.savedEntity(e) && (s.adoptZombie(e, load) || s.handOff(e)) {
			continue
		}
		s.world.remove(id)
		gone = append(gone, id)
	}
	s.unstream(gone)
	w := wbuf{}
	w.u16(p.ID)
	for _, o := range s.players {
		s.sendRel(o, msgLeave, w.b)
	}
	if s.host == p.ID {
		s.host = s.preferredHost()
		if s.host != 0 {
			s.broadcastMatch(nil)
		} else {
			s.resetMatch()
		}
	}
	reasonRu, reasonEn := reason, reason
	switch reason {
	case "reconnected", "переподключение":
		reasonRu, reasonEn = "переподключение", "reconnected"
	case "вышел", "left":
		s.sysAllL(p.Nick+" вышел из игры.", p.Nick+" left the game.")
		return
	case "AFK таймаут":
		reasonRu, reasonEn = "долгое отсутствие", "AFK timeout"
	case "нет связи":
		reasonRu, reasonEn = "нет связи", "connection lost"
	case "таймаут", "timeout":
		reasonRu, reasonEn = "таймаут", "timeout"
	case "кик", "kicked":
		reasonRu, reasonEn = "кик", "kicked"
	}
	s.sysAllL(
		fmt.Sprintf("%s вышел (%s)", p.Nick, reasonRu),
		fmt.Sprintf("%s left (%s)", p.Nick, reasonEn),
	)
}

// occupant picks the player who should inherit a vehicle: driver first.
func (s *server) occupant(id uint32) *player {
	return s.occupantExcept(id, 0)
}

func (s *server) occupantExcept(id uint32, except uint16) *player {
	var best *player
	for _, q := range s.players {
		if q.ID == except || q.Car != id {
			continue
		}
		if best == nil || q.Seat < best.Seat {
			best = q
		}
	}
	return best
}

// SA's weather ids without sandstorm, underwater and the two extra-colour
// slots. VC/VCS use 0..6 (higher SA ids overexpose VC's timecyc to blinding white);
// III/LCS use clearer weathers so the map doesn't turn pitch black.
var randomWeathers = []uint16{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18}
var vcWeathers = []uint16{0, 1, 2, 3, 4, 5, 6}
var brightWeathers = []uint16{0, 1, 2, 3, 4, 5, 6, 7}

// setWeather sets the weather to id, or to a random one for id < 0.
func (s *server) setWeather(id int) {
	if id < 0 {
		list := randomWeathers
		if s.mapName == "vc" || s.mapName == "vcs" {
			list = vcWeathers
		} else if s.mapName == "iii" || s.mapName == "lcs" {
			list = brightWeathers
		}
		s.weather = list[rand.Intn(len(list))]
	} else {
		s.weather = clampWeatherForMap(s.mapName, id)
	}
}

func (s *server) broadcastTime() {
	w := wbuf{}
	w.u16(s.weather)
	w.u8(s.hour)
	w.u8(s.minute)
	w.u8(s.day)
	w.u8(s.month)
	w.u8(s.wday)
	s.escapePayload(&w)
	for _, p := range s.players {
		s.sendUnrel(p, msgTime, w.b)
	}
}

func daysIn(month byte) byte {
	switch month {
	case 2:
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

func (s *server) nextDay() {
	s.wday = s.wday%7 + 1
	s.day++
	if s.day > daysIn(s.month) {
		s.day = 1
		s.month = s.month%12 + 1
	}
}

func (s *server) tick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.clock()
	s.tickN++
	s.tickEscape()
	s.tickEvac()
	const afkTimeoutMs = 600000
	for _, p := range s.players {
		if p.Ready {
			wantAFK := p.Paused || (p.pauseHint != 0 && s.now >= p.pauseHint) || (p.LastSync > 0 && s.now-p.LastSync > 3500)
			s.setAFK(p, wantAFK)
		}
		if p.SpecTarget != 0 {
			if t := s.byID[p.SpecTarget]; t != nil && t.Ready {
				p.X, p.Y, p.Z, p.Area = t.X, t.Y, t.Z, t.Area
			} else if t == nil {
				s.stopSpec(p)
			}
		}
		s.recordRide(p)
		if p.AFK {
			s.followPausedSeat(p)
			if s.now-p.Heard > afkTimeoutMs {
				s.drop(p, "AFK таймаут")
				continue
			}
		} else if s.now-p.Heard > 60000 {
			s.drop(p, "нет связи")
			continue
		} else if p.S.stalled(s.now, relStallMs) {
			n, oldest, types := p.S.backlog(s.now)
			fmt.Printf("  %s: %d reliable unacked, oldest %d ms, by type %v\n", p.Nick, n, oldest, types)
			s.drop(p, "нет связи")
			continue
		}
	}
	if s.clockAt == 0 {
		s.clockAt = s.now
	}
	for s.now-s.clockAt >= int64(s.cfg.MinuteMs) {
		s.clockAt += int64(s.cfg.MinuteMs)
		s.minute++
		if s.minute >= 60 {
			s.minute = 0
			s.hour = (s.hour + 1) % 24
			if s.hour == 0 {
				s.nextDay()
			}
		}
	}
	if s.tickN%uint32(s.cfg.TickRate) == 0 {
		s.broadcastTime()
		s.stateTick()
	}
	s.groupTick()
	s.matchTick()
	s.authTick()
	refresh := s.tickN%uint32(s.cfg.TickRate/4+1) == 0
	if refresh {
		s.tickGates()
		s.tickFences()
		s.updatePopulation()
	}
	for _, p := range s.players {
		silentAFK := p.AFK && s.now-p.Heard > 3000
		if !p.changing && !silentAFK && (refresh || p.needRefresh) {
			p.needRefresh = false
			s.refreshStreams(p)
		}
		if !silentAFK {
			s.flushSync(p)
			for _, pkt := range p.S.resend(s.now, resendInterval(p.Ping)) {
				s.send(p.Addr, pkt)
			}
			if p.S.needAck {
				s.send(p.Addr, p.S.unreliable(msgAck, nil, s.now))
			}
		}
	}
}

func (s *server) loop() {
	interval := time.Second / time.Duration(s.cfg.TickRate)
	next := time.Now()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	for {
		select {
		case <-sig:
			s.shutdown()
			return
		case <-s.quit:
			return
		default:
		}
		next = next.Add(interval)
		s.tick()
		if d := time.Until(next); d > 0 {
			time.Sleep(d)
		} else {
			next = time.Now()
		}
	}
}

func (s *server) shutdown() {
	s.mu.Lock()
	s.state.save()
	s.inv.save()
	for _, p := range s.players {
		p.saveProfile()
		w := wbuf{}
		w.str16("Сервер выключен")
		for i := 0; i < 3; i++ {
			s.sendUnrel(p, msgKick, w.b)
		}
	}
	s.mu.Unlock()
	select {
	case <-s.quit:
	default:
		close(s.quit)
	}
	_ = s.conn.Close()
}

func (s *server) stdin() {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		s.mu.Lock()
		s.now = s.clock()
		out := s.console(line, nil)
		s.mu.Unlock()
		if out != "" {
			fmt.Println(out)
		}
	}
}

func main() {
	path := "server.json"
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	dir, _ := filepath.Abs(filepath.Dir(path))
	s := newServer(loadConfig(path), dir)
	if err := s.listen(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	if err := s.startAuth(dir); err != nil {
		fmt.Println("auth:", err)
		os.Exit(1)
	}
	fmt.Printf("ZAMP %s  %s  %s  mode=%s map=%s  tick=%d  stream=%.0f\n", serverVersion, s.cfg.Hostname, s.conn.LocalAddr(), s.mode, s.mapName, s.cfg.TickRate, s.cfg.Stream)
	go s.readLoop()
	go s.stdin()
	s.loop()
}

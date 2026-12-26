package main

import (
	"fmt"
	"math"
	"math/rand"
	"net"
	"sort"
	"strconv"
	"strings"
)

func (s *server) command(p *player, text string) {
	f := strings.Fields(text)
	if len(f) == 0 {
		return
	}
	cmd := strings.ToLower(f[0])
	rest := strings.TrimSpace(text[len(f[0]):])
	admin := p.Rcon
	switch cmd {
	case "/reset":
		if s.accounts == nil {
			return
		}
		if !p.profileReady || p.profilePath != s.profileFile(p.Nick) {
			return
		}
		if rest != "confirm" || p.resetUntil == 0 || p.resetUntil < s.now {
			p.resetUntil = s.now + 30000
			scope := s.mode + "/" + s.mapName
			s.sysL(p, "Удалить персонажа, вещи и достижения "+scope+"? Аккаунт останется.",
				"Delete your character, items and achievements in "+scope+"? Your account will remain.")
			s.sysL(p, "Подтвердите за 30 с командой /reset confirm", "Confirm within 30 seconds with /reset confirm")
			return
		}
		s.resetProfile(p)
	case "/evac":
		if !hasRescue(s.auto) {
			s.sysL(p, "В этом режиме нет спасения.", "Rescue is unavailable in this mode.")
			return
		}
		s.escapeStatus(p)
		if !s.evacActive {
			if s.beaconsClosed() {
				return
			}
			s.sysL(p, "Сигнала нет. Используйте рацию в точке спасения.", "No signal. Use your radio at a rescue site.")
			return
		}
		sec := max(int64(0), (s.evacUntil-s.now+999)/1000)
		distance := math.Sqrt(float64(dist2(p.X, p.Y, s.evacPickup.x, s.evacPickup.y)))
		timer := fmt.Sprintf("%02d:%02d", sec/60, sec%60)
		ru, en := "До прибытия "+timer, "Arrival in "+timer
		if s.evacBoarding {
			ru, en = "До конца посадки "+timer, "Boarding closes in "+timer
		} else if sec == 0 {
			ru, en = "Транспорт на подходе", "Transport approaching"
		}
		s.sysL(p, fmt.Sprintf("%s. До точки %.0f м.", ru, distance), fmt.Sprintf("%s. Distance %.0f m.", en, distance))
		s.sendEvac(p)
	case "/progress":
		unlocked := 0
		for _, n := range p.profile.Achievements {
			unlocked += int(n)
		}
		v := p.profile
		model := fmt.Sprint(v.Skin)
		if s.auto == 4 || s.auto == 3 || s.auto == 5 {
			model = "по роли"
			if p.Lang == "en" {
				model = "role"
			}
		}
		if s.auto == 0 && v.Faction > 0 && v.Faction <= 4 {
			ru := [...]string{"", "Военные", "Бандиты", "Фермеры", "Каратели"}
			en := [...]string{"", "Army", "Bandits", "Farmers", "SWAT"}
			s.sysL(p, fmt.Sprintf("%s | Скин %s | Достижения %d/147", ru[v.Faction], model, unlocked),
				fmt.Sprintf("%s | Skin %s | Achievements %d/147", en[v.Faction], model, unlocked))
		} else {
			s.sysL(p, fmt.Sprintf("Спасений %d | Скин %s | Достижения %d/147", v.Rescues, model, unlocked),
				fmt.Sprintf("Rescues %d | Skin %s | Achievements %d/147", v.Rescues, model, unlocked))
		}
		if hasGarage(s.auto) {
			if v.HasMoney {
				s.sysL(p, fmt.Sprintf("В кошельке $%d", v.Money), fmt.Sprintf("Wallet $%d", v.Money))
			}
			if s.auto == 0 || s.auto == 1 {
				t := v.LifeSeconds
				s.sysL(p, fmt.Sprintf("Время жизни %02d:%02d:%02d", t/3600, t/60%60, t%60),
					fmt.Sprintf("Time alive %02d:%02d:%02d", t/3600, t/60%60, t%60))
			}
		}
		if v.Skills.Level > 0 && hasRescue(s.auto) {
			ranks := 0
			for _, r := range v.Skills.Perks {
				ranks += int(r)
			}
			s.sysL(p, fmt.Sprintf("Уровень %d | Опыт %d/%d | Улучшений %d | Очков %d", v.Skills.Level, v.Skills.XP, v.Skills.NextXP, ranks, v.Skills.Points),
				fmt.Sprintf("Level %d | XP %d/%d | Skill ranks %d | Points %d", v.Skills.Level, v.Skills.XP, v.Skills.NextXP, ranks, v.Skills.Points))
		}
	case "/help":
		if p.Lang == "en" {
			lines := []string{
				"Commands (scroll: wheel or PgUp/PgDn):",
				"/help - list commands",
				"/progress - character stats | /reset - start over",
				"/language [ru|en] - switch language",
				"/players - online players, HP, armor, ping",
				"/pm <id|nick> <text> - private message",
				"/me <action> - action message",
				"/kill - respawn your character",
				"/invite [id|nick] - invite a player (nearest by default)",
				"/accept - accept group invite",
				"/group - current group members",
				"/g <text> - group chat",
				"/leave - leave group",
			}
			if hasRescue(s.auto) {
				lines = append(lines, "/rescue - mark the nearest rescue site | /evac - rescue status")
			} else if s.auto == 4 {
				lines = append(lines, "/team [surv|inf] - choose your side for the next round")
			}
			if admin {
				lines = append(lines,
					"RCON commands:",
					"/givemoney [id|nick] <amount> - give money (or /money)",
					"/giveitem [id|nick] <item> [count] - give inventory item (or /item)",
					"/gun [id|nick] <id|name> [ammo] - give weapon (or /giveweapon)",
					"/guns [id|nick] - open categorized weapon menu (or /weapons)",
					"/god - toggle invincibility (god mode)",
					"/spec <id|nick|off> - spectate a player in private",
					"/slap <id|nick> - launch player upward (unstuck/warn)",
					"/jetpack - equip or remove a jetpack",
					"/clearchat - clear chat for all players",
					"/kick <id|nick> [reason] - kick player",
					"/ban <id|nick> <minutes> [reason] - IP ban player",
					"/unban <ip> - remove IP ban",
					"/tp <id|nick> - teleport to player",
					"/gethere <id|nick|all> - teleport player (or all) to you",
					"Set a waypoint on the pause map to teleport when you resume.",
					"/mode [name] - list or change mode",
					"/loc [num|-1] - select the next Hold base",
					"/time <h> [m] - set time",
					"/date <dd> <mm> - set date",
					"/weather <id|-1> - set weather (-1 random)",
					"/rcon <cmd> - run server console command",
				)
			}
			for _, l := range lines {
				s.sys(p, l)
			}
		} else {
			lines := []string{
				"Команды (прокрутка: колесо или PgUp/PgDn):",
				"/help - список команд",
				"/progress - статистика и достижения | /reset - новый персонаж",
				"/language [ru|en] - сменить язык",
				"/players - список игроков, HP, броня, пинг",
				"/pm <id|ник> <текст> - личное сообщение",
				"/me <действие> - действие от 3-го лица",
				"/kill - возродиться",
				"/invite [id|ник] - позвать в группу (по умолчанию ближайшего)",
				"/accept - принять приглашение в группу",
				"/group - состав группы",
				"/g <текст> - чат группы",
				"/leave - выйти из группы",
			}
			if hasRescue(s.auto) {
				lines = append(lines, "/rescue - ближайшая точка спасения | /evac - ход спасения")
			} else if s.auto == 4 {
				lines = append(lines, "/team [surv|inf] - выбрать сторону на следующий раунд")
			}
			if admin {
				lines = append(lines,
					"Команды RCON:",
					"/givemoney [id|ник] <сумма> - выдать деньги (или /money)",
					"/giveitem [id|ник] <предмет> [кол-во] - выдать предмет инвентаря (или /item)",
					"/gun [id|ник] <id|имя> [патроны] - выдать оружие (или /giveweapon)",
					"/guns [id|ник] - открыть меню оружия",
					"/god - включить/выключить неуязвимость",
					"/spec <id|ник|off> - скрытое наблюдение за игроком",
					"/slap <id|ник> - подбросить игрока вверх",
					"/jetpack - выдать/снять реактивный ранец",
					"/clearchat - очистить чат для всех игроков",
					"/kick <id|ник> [причина] - кикнуть игрока",
					"/ban <id|ник> <минуты> [причина] - бан по IP",
					"/unban <ip> - разбанить IP",
					"/tp <id|ник> - телепорт к игроку",
					"/gethere <id|ник|all> - телепорт игрока (или всех) к себе",
					"Метка на карте (Esc -> Карта): авто-телепорт при выходе с паузы (RCON)",
					"/mode [имя] - список режимов или смена режима",
					"/loc [номер|-1] - выбрать базу в hold",
					"/time <ч> [м] - установить время",
					"/date <дд> <мм> - установить дату",
					"/weather <id|-1> - установить погоду (-1 случайная)",
					"/rcon <команда> - команда консоли сервера",
				)
			}
			for _, l := range lines {
				s.sys(p, l)
			}
		}
	case "/language", "/lang":
		if len(f) < 2 {
			s.sysL(p,
				"Язык: русский (ru). Сменить: /language en",
				"Language: English (en). Switch: /language ru",
			)
			return
		}
		if nl := normLang(f[1]); nl != "" {
			p.Lang = nl
		} else {
			s.sysL(p, "Использование: /language ru | /language en", "Usage: /language ru | /language en")
		}
	case "/players":
		ids := make([]int, 0, len(s.byID))
		for id := range s.byID {
			ids = append(ids, int(id))
		}
		sort.Ints(ids)
		for _, id := range ids {
			o := s.byID[uint16(id)]
			mark := ""
			if o.Rcon {
				mark += " [RCON]"
			}
			if o.AFKSince > 0 {
				sec := (s.now - o.AFKSince) / 1000
				if sec < 0 {
					sec = 0
				}
				mark += tr(p, fmt.Sprintf(" [AFK %dс]", sec), fmt.Sprintf(" [AFK %ds]", sec))
			}
			s.sysL(p,
				fmt.Sprintf("%d %s  HP %d  броня %d  пинг %d%s", o.ID, o.Nick, o.HP, o.Armour, o.Ping, mark),
				fmt.Sprintf("%d %s  HP %d  armor %d  ping %d%s", o.ID, o.Nick, o.HP, o.Armour, o.Ping, mark),
			)
		}
	case "/me":
		if rest == "" {
			return
		}
		line := chatPayload(p.ID, 2, p.Nick+" "+rest)
		for _, o := range s.players {
			s.sendRel(o, msgChat, line)
		}
	case "/pm":
		if len(f) < 3 {
			s.sysL(p, "/pm id текст", "/pm id text")
			return
		}
		t := s.findPlayer(f[1])
		if t == nil {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		msg := strings.TrimSpace(strings.TrimPrefix(rest, f[1]))
		s.sysL(t, fmt.Sprintf("[ЛС от %s] %s", p.Nick, msg), fmt.Sprintf("[PM from %s] %s", p.Nick, msg))
		s.sysL(p, fmt.Sprintf("[ЛС для %s] %s", t.Nick, msg), fmt.Sprintf("[PM to %s] %s", t.Nick, msg))
	case "/tp":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		s.cmdTp(p, f)
	case "/gethere":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		s.cmdGetHere(p, f)
	case "/tpmap":
		if !admin || len(f) < 3 {
			return
		}
		x, e1 := strconv.ParseFloat(f[1], 32)
		y, e2 := strconv.ParseFloat(f[2], 32)
		if e1 != nil || e2 != nil || math.IsNaN(x) || math.IsInf(x, 0) || math.IsNaN(y) || math.IsInf(y, 0) ||
			x < -6000 || x > 6000 || y < -6000 || y > 6000 {
			return
		}
		p.X, p.Y, p.Area = float32(x), float32(y), 0
		w := wbuf{}
		w.f32(float32(x))
		w.f32(float32(y))
		w.f32(0)
		w.f32(0)
		w.u8(26)
		w.u8(0)
		s.sendRel(p, msgSpawn, w.b)
		if p.Ready {
			p.needRefresh = false
			s.refreshStreams(p)
		}
	case "/invite":
		s.cmdInvite(p, f)
	case "/accept":
		s.cmdAccept(p)
	case "/leave":
		if p.Group == 0 {
			s.sysL(p, "Ты не в группе", "You are not in a group")
		} else {
			s.leaveGroup(p, "вышел из группы", false)
		}
	case "/group":
		s.cmdGroup(p)
	case "/g":
		s.cmdGroupChat(p, rest)
	case "/kill":
		s.sendRel(p, msgSpawn, spawnPayload(0, 0, 0, 0, 1))
	case "/team":
		if s.auto != 4 {
			s.sysL(p, "/team работает только в режиме versus", "/team only works in versus mode")
			return
		}
		// A team request applies at the next round boundary. Changing
		// INF_SIDE live can leave the old infected death thread running.
		if !s.match.Active || s.match.Kind != matchVersus || !p.Ready {
			s.sysL(p, "Дождитесь начала раунда.", "Wait for the round to start.")
			return
		}
		if s.match.Round == 5 {
			s.sysL(p, "Идёт последний раунд.", "This is the final round.")
			return
		}
		flip := byte(s.match.Round & 1)
		want := p.versusSide ^ flip ^ 1
		if len(f) >= 2 {
			switch strings.ToLower(f[1]) {
			case "0", "surv":
				want = 0
			case "1", "inf", "zomb":
				want = 1
			default:
				s.sysL(p, "/team surv или /team inf", "/team surv or /team inf")
				return
			}
		}
		p.versusSide = want ^ flip
		s.sendRel(p, msgSpawn, spawnPayload(float32(p.versusSide), 0, 0, 0, 4<<want))
	case "/loc":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if msg := s.console("loc "+strings.Join(f[1:], " "), p); msg != "" {
			s.sys(p, msg)
		}
	case "/mode":
		if len(f) < 2 {
			names := make([]string, 0, len(s.cfg.Modes))
			for n := range s.cfg.Modes {
				names = append(names, n)
			}
			sort.Strings(names)
			s.sysL(p,
				"Сейчас: "+s.mode+" / "+s.mapName+". Есть: "+strings.Join(names, ", "),
				"Current: "+s.mode+" / "+s.mapName+". Available: "+strings.Join(names, ", "),
			)
			return
		}
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if !s.applyMode(f[1], true) {
			s.sysL(p, "Нет такого режима. /mode - список", "Unknown mode. Use /mode for list")
		}
	case "/time":
		if !admin || len(f) < 2 {
			s.sysL(p,
				fmt.Sprintf("Время %02d:%02d, дата %02d.%02d, погода %d", s.hour, s.minute, s.day, s.month, s.weather),
				fmt.Sprintf("Time %02d:%02d, date %02d.%02d, weather %d", s.hour, s.minute, s.day, s.month, s.weather),
			)
			return
		}
		h, err := strconv.Atoi(f[1])
		if err != nil || h < 0 || h > 23 {
			return
		}
		s.hour, s.clockAt = byte(h), s.now
		if len(f) > 2 {
			if m, err := strconv.Atoi(f[2]); err == nil && m >= 0 && m < 60 {
				s.minute = byte(m)
			}
		}
		s.broadcastTime()
	case "/date":
		if !admin || len(f) < 3 {
			s.sysL(p, fmt.Sprintf("Дата %02d.%02d", s.day, s.month), fmt.Sprintf("Date %02d.%02d", s.day, s.month))
			return
		}
		d, err1 := strconv.Atoi(f[1])
		m, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil || m < 1 || m > 12 || d < 1 || d > int(daysIn(byte(m))) {
			return
		}
		s.day, s.month = byte(d), byte(m)
		s.broadcastTime()
	case "/weather":
		if !admin || len(f) < 2 {
			return
		}
		id, err := strconv.Atoi(f[1])
		if err != nil || id < -1 || id > 255 {
			return
		}
		s.setWeather(id)
		s.broadcastTime()
	case "/rcon":
		if len(f) >= 3 && f[1] == "login" {
			if s.now-p.RconFailAt > 60000 {
				p.RconFails = 0
			}
			if p.RconFails >= 5 {
				s.sysL(p, "Слишком много неверных попыток входа в RCON. Подождите 1 мин.", "Too many failed RCON attempts. Wait 1 min.")
				return
			}
			if s.cfg.Rcon != "" && f[2] == s.cfg.Rcon {
				p.Rcon = true
				p.RconFails = 0
				s.sendRel(p, msgSpawn, spawnPayload(1, 0, 0, 0, 25))
				s.sysL(p, "rcon: вход выполнен", "rcon: logged in")
				return
			}
			p.RconFails++
			p.RconFailAt = s.now
			s.sysL(p, "rcon: неверный пароль", "rcon: wrong password")
			return
		}
		if p.Rcon && len(f) >= 2 {
			s.sys(p, s.console(rest, p))
			return
		}
		s.sysL(p, "/rcon login пароль", "/rcon login password")
	case "/kick":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if len(f) < 2 {
			s.sysL(p, "/kick <id|ник> [причина]", "/kick <id|nick> [reason]")
			return
		}
		t := s.findPlayer(f[1])
		if t == nil {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		reason := strings.TrimSpace(strings.TrimPrefix(rest, f[1]))
		if reason == "" {
			reason = tr(t, "Вас исключили с сервера", "You were kicked from the server")
		}
		s.kick(t, reason)
	case "/ban":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if len(f) < 3 {
			s.sysL(p, "/ban <id|ник> <минуты> [причина]", "/ban <id|nick> <minutes> [reason]")
			return
		}
		t := s.findPlayer(f[1])
		if t == nil {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		mins, err := strconv.Atoi(f[2])
		if err != nil || mins < 1 || mins > 525600 {
			s.sysL(p, "Укажите время бана в минутах (1..525600)", "Specify ban duration in minutes (1..525600)")
			return
		}
		reason := ""
		if len(f) >= 4 {
			reason = strings.Join(f[3:], " ")
		}
		ip := t.Addr.IP.String()
		s.addBan(ip, t.Nick, reason, mins)
		if reason != "" {
			s.sysAllL(
				fmt.Sprintf("%s забанен на %d мин (%s)", t.Nick, mins, reason),
				fmt.Sprintf("%s was banned for %d min (%s)", t.Nick, mins, reason),
			)
			s.kick(t, fmt.Sprintf(tr(t, "Бан на %d мин. %s", "Banned for %d min. %s"), mins, reason))
		} else {
			s.sysAllL(
				fmt.Sprintf("%s забанен на %d мин", t.Nick, mins),
				fmt.Sprintf("%s was banned for %d min", t.Nick, mins),
			)
			s.kick(t, fmt.Sprintf(tr(t, "Бан на %d мин.", "Banned for %d min."), mins))
		}
	case "/unban":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if len(f) < 2 {
			s.sysL(p, "/unban <ip>", "/unban <ip>")
			return
		}
		if s.removeBan(f[1]) {
			s.sysL(p, "IP разбанен: "+f[1], "IP unbanned: "+f[1])
		} else {
			s.sysL(p, "IP не найден в списке банов", "IP not found in ban list")
		}
	case "/god":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		p.God = !p.God
		v := float32(0)
		if p.God {
			v = 1
		}
		s.sendRel(p, msgSpawn, spawnPayload(v, 0, 0, 0, 16))
	case "/slap":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if len(f) < 2 {
			s.sysL(p, "/slap <id|ник>", "/slap <id|nick>")
			return
		}
		t := s.findPlayer(f[1])
		if t == nil || !t.Ready {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		s.sendRel(t, msgSpawn, spawnPayload(4.5, 0, 0, 0, 17))
		s.sysL(p, "Подброшен: "+t.Nick, "Slapped: "+t.Nick)
		if t != p {
			s.sysL(t, "Админ подбросил тебя", "An admin slapped you")
		}
	case "/jetpack":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		s.sendRel(p, msgSpawn, spawnPayload(0, 0, 0, 0, 18))
	case "/clearchat":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		clearPkt := spawnPayload(0, 0, 0, 0, 19)
		for _, o := range s.players {
			s.sendRel(o, msgSpawn, clearPkt)
		}
	case "/givemoney", "/money":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		var target *player
		var amt int
		var err error
		if len(f) == 2 {
			target = p
			amt, err = strconv.Atoi(f[1])
		} else if len(f) >= 3 {
			target = s.findPlayer(f[1])
			amt, err = strconv.Atoi(f[2])
		} else {
			s.sysL(p, "/givemoney [id|ник] <сумма>", "/givemoney [id|nick] <amount>")
			return
		}
		if target == nil || !target.Ready {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		if err != nil || amt < -9999999 || amt > 9999999 || amt == 0 {
			s.sysL(p, "Укажите сумму (-9999999..9999999)", "Specify amount (-9999999..9999999)")
			return
		}
		s.sendRel(target, msgSpawn, spawnPayload(float32(amt), 0, 0, 0, 22))
		if target == p {
			s.sysL(p, fmt.Sprintf("Выдано $%d", amt), fmt.Sprintf("Gave $%d", amt))
		} else {
			s.sysL(p, fmt.Sprintf("Выдано $%d игроку %s", amt, target.Nick), fmt.Sprintf("Gave $%d to %s", amt, target.Nick))
			s.sysL(target, fmt.Sprintf("Админ выдал тебе $%d", amt), fmt.Sprintf("An admin gave you $%d", amt))
		}
	case "/giveitem", "/item":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if len(f) < 2 {
			s.sysL(p,
				"/giveitem [id|ник] <предмет> [кол-во]. Предметы: еда, аптечка, бинты, рация (макс 1), отмычка, инструменты",
				"/giveitem [id|nick] <item> [count]. Items: food, medkit, bandages, radio (max 1), lockpick, tools",
			)
			return
		}
		var target *player
		var itemArg, cntArg string
		if len(f) >= 3 {
			if t := s.findPlayer(f[1]); t != nil {
				target, itemArg = t, f[2]
				if len(f) >= 4 {
					cntArg = f[3]
				}
			} else {
				target, itemArg, cntArg = p, f[1], f[2]
			}
		} else {
			target, itemArg = p, f[1]
		}
		if target == nil || !target.Ready {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		idx, ok := lookupInvItem(itemArg)
		if !ok {
			s.sysL(p,
				"Неизвестный предмет. Доступно: еда, аптечка, бинты, рация, отмычка, инструменты",
				"Unknown item. Available: food, medkit, bandages, radio, lockpick, tools",
			)
			return
		}
		want := 1
		if cntArg != "" {
			n, err := strconv.Atoi(cntArg)
			if err != nil || n < 1 || n > 99 {
				s.sysL(p, "Количество должно быть от 1 до 99", "Count must be between 1 and 99")
				return
			}
			want = n
		}
		fit := target.invCanFit(idx, want)
		if fit <= 0 {
			if idx == invRadioIdx {
				s.sysL(p, "У игрока уже есть рация (максимум 1)", "Player already has a radio (max 1)")
			} else {
				s.sysL(p,
					fmt.Sprintf("Не помещается по весу рюкзака (%.1f / %.1f кг)", target.carriedWeight(), target.packLimit()+0.1),
					fmt.Sprintf("Exceeds backpack weight limit (%.1f / %.1f kg)", target.carriedWeight(), target.packLimit()+0.1),
				)
			}
			return
		}
		target.invWeight = float32(target.carriedWeight() + float64(fit)*invWeights[idx])
		target.Inv[idx] += uint16(fit)
		target.InvKnown = true
		s.savePack(target)
		s.inv.save()
		s.replyGive(target, giveGot, p.ID, byte(idx), uint16(fit), 0)
		def := invDefs[idx]
		if target == p {
			s.sysL(p,
				fmt.Sprintf("Выдано: %s x%d (вес %.1f / %.1f кг)", def.NameRu, fit, target.carriedWeight(), target.packLimit()+0.1),
				fmt.Sprintf("Gave: %s x%d (weight %.1f / %.1f kg)", def.NameEn, fit, target.carriedWeight(), target.packLimit()+0.1),
			)
		} else {
			s.sysL(p,
				fmt.Sprintf("Выдано %s x%d игроку %s (вес %.1f / %.1f кг)", def.NameRu, fit, target.Nick, target.carriedWeight(), target.packLimit()+0.1),
				fmt.Sprintf("Gave %s x%d to %s (weight %.1f / %.1f kg)", def.NameEn, fit, target.Nick, target.carriedWeight(), target.packLimit()+0.1),
			)
		}
	case "/giveweapon", "/gun", "/gw":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if len(f) < 2 {
			s.sysL(p, "/gun [id|ник] <id|имя> [патроны] или /guns - меню оружия", "/gun [id|nick] <id|name> [ammo] or /guns for weapon menu")
			return
		}
		var target *player
		var wepArg, ammoArg string
		if len(f) >= 3 {
			if t := s.findPlayer(f[1]); t != nil {
				target, wepArg = t, f[2]
				if len(f) >= 4 {
					ammoArg = f[3]
				}
			} else {
				target, wepArg, ammoArg = p, f[1], f[2]
			}
		} else {
			target, wepArg = p, f[1]
		}
		if target == nil || !target.Ready {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		wid, wname, defAmmo, ok := lookupWeapon(wepArg)
		if !ok {
			s.sysL(p, "Оружие не найдено. Используй /guns для выбора из меню", "Weapon not found. Use /guns to open the weapon menu")
			return
		}
		ammo := defAmmo
		if ammoArg != "" {
			if a, err := strconv.Atoi(ammoArg); err == nil && a >= 1 && a <= 99999 {
				ammo = a
			}
		}
		s.sendRel(target, msgSpawn, spawnPayload(float32(wid), float32(ammo), 0, 0, 23))
		if target == p {
			s.sysL(p, fmt.Sprintf("Выдано: %s (id %d, x%d)", wname, wid, ammo), fmt.Sprintf("Equipped: %s (id %d, x%d)", wname, wid, ammo))
		} else {
			s.sysL(p, fmt.Sprintf("Выдано %s (id %d, x%d) игроку %s", wname, wid, ammo, target.Nick), fmt.Sprintf("Gave %s (id %d, x%d) to %s", wname, wid, ammo, target.Nick))
			s.sysL(target, fmt.Sprintf("Админ выдал тебе: %s (x%d)", wname, ammo), fmt.Sprintf("An admin gave you: %s (x%d)", wname, ammo))
		}
	case "/guns", "/weapons":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		target := p
		if len(f) >= 2 {
			target = s.findPlayer(f[1])
		}
		if target == nil || !target.Ready {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		s.sendRel(p, msgSpawn, spawnPayload(0, 0, 0, float32(target.ID), 24))
	case "/spec":
		if !admin {
			s.sysL(p, "Только для RCON", "RCON only")
			return
		}
		if len(f) < 2 || strings.EqualFold(f[1], "off") || f[1] == "0" {
			if p.SpecTarget == 0 {
				s.sysL(p, "/spec <id|ник> - начать наблюдение, /spec off - выйти", "/spec <id|nick> to spectate, /spec off to stop")
				return
			}
			s.stopSpec(p)
			return
		}
		t := s.findPlayer(f[1])
		if t == nil || !t.Ready {
			s.sysL(p, "Нет такого игрока", "Player not found")
			return
		}
		if t == p {
			s.sysL(p, "За собой наблюдать нельзя", "Cannot spectate yourself")
			return
		}
		s.startSpec(p, t)
	default:
		s.sysL(p, "Нет такой команды. /help", "Unknown command. /help")
	}
}

func (s *server) startSpec(p, t *player) {
	if !p.SpecSaved {
		p.SpecRetX, p.SpecRetY, p.SpecRetZ, p.SpecRetA = p.X, p.Y, p.Z, p.Area
		p.SpecSaved = true
	}
	p.SpecTarget = t.ID
	// Hide spectating admin from all other clients immediately
	s.unstream([]uint32{uint32(p.ID)})
	p.X, p.Y, p.Z, p.Area = t.X, t.Y, t.Z, t.Area
	w := wbuf{}
	w.f32(t.X)
	w.f32(t.Y)
	w.f32(t.Z)
	w.f32(float32(t.ID))
	w.u8(20)
	w.u8(t.Area)
	s.sendRel(p, msgSpawn, w.b)
	s.refreshStreams(p)
	s.sysL(p,
		fmt.Sprintf("Скрытое наблюдение за %s (id %d). /spec off - выйти", t.Nick, t.ID),
		fmt.Sprintf("Hidden spectating %s (id %d). /spec off to exit", t.Nick, t.ID),
	)
}

func (s *server) stopSpec(p *player) {
	if p.SpecTarget == 0 {
		return
	}
	p.SpecTarget = 0
	rx, ry, rz, ra := p.SpecRetX, p.SpecRetY, p.SpecRetZ, p.SpecRetA
	p.SpecSaved = false
	p.X, p.Y, p.Z, p.Area = rx, ry, rz, ra
	w := wbuf{}
	w.f32(rx)
	w.f32(ry)
	w.f32(rz)
	w.f32(0)
	w.u8(21)
	w.u8(ra)
	s.sendRel(p, msgSpawn, w.b)
	for _, o := range s.players {
		if o.Ready {
			s.refreshStreams(o)
		}
	}
	s.sysL(p, "Режим наблюдения выключен", "Spectate mode disabled")
}

func (s *server) findPlayer(arg string) *player {
	if id, err := strconv.Atoi(arg); err == nil {
		return s.byID[uint16(id)]
	}
	for _, p := range s.players {
		if strings.EqualFold(p.Nick, arg) {
			return p
		}
	}
	return nil
}

func (s *server) kick(p *player, reason string) {
	w := wbuf{}
	w.str16(reason)
	for i := 0; i < 3; i++ {
		s.sendUnrel(p, msgKick, w.b)
	}
	s.drop(p, reason)
}

// SPAWN asks a client to move its own player. flags: 1 kill, 2 heal.
func spawnPayload(x, y, z, h float32, flags byte) []byte {
	w := wbuf{}
	w.f32(x)
	w.f32(y)
	w.f32(z)
	w.f32(h)
	w.u8(flags)
	return w.b
}

func (s *server) teleportPlayer(p *player, x, y, z float32, area byte) {
	dz := z - p.Z
	p.tpUntil = 0
	if p.Ready && dist2(x, y, p.X, p.Y)+dz*dz > 50*50 {
		p.tpUntil = s.now + 2500
	}
	p.X, p.Y, p.Z, p.Area = x, y, z, area
	w := wbuf{}
	w.f32(x)
	w.f32(y)
	w.f32(z)
	w.f32(0)
	w.u8(0)
	w.u8(area)
	s.sendRel(p, msgSpawn, w.b)
	if p.Ready {
		p.needRefresh = false
		s.refreshStreams(p)
	}
}

// Allow for the vehicle body and the walking companions that arrive next
// to the admin. A fixed 1.5 m offset can place them inside an occupied car.
func (s *server) tpMargin(t *player) float32 {
	if t.Car != 0 || t.profile.HasParty && t.profile.Party.Player.Car != 0 {
		return 5
	}
	return 1.5
}

func (s *server) cmdTp(p *player, f []string) {
	if len(f) < 2 {
		s.sysL(p, "/tp <id|ник>", "/tp <id|nick>")
		return
	}
	t := s.findPlayer(f[1])
	if t == nil || t == p || !t.Ready {
		s.sysL(p, "Нет такого игрока", "Player not found")
		return
	}
	s.teleportPlayer(p, t.X+s.tpMargin(t), t.Y, t.Z, t.Area)
	s.sysL(p, "Телепорт к "+t.Nick, "Teleported to "+t.Nick)
}

func (s *server) cmdGetHere(p *player, f []string) {
	if len(f) < 2 {
		s.sysL(p, "/gethere <id|ник|all>", "/gethere <id|nick|all>")
		return
	}
	if strings.EqualFold(f[1], "all") {
		n := 0
		for _, o := range s.players {
			if o == p || !o.Ready {
				continue
			}
			off := s.tpMargin(p) + 1.5*float32(n)
			s.teleportPlayer(o, p.X+off, p.Y, p.Z, p.Area)
			n++
		}
		if n == 0 {
			s.sysL(p, "Больше никого нет", "No other players online")
			return
		}
		s.sysAllL(p.Nick+" телепортировал всех к себе", p.Nick+" teleported everyone to themselves")
		return
	}
	t := s.findPlayer(f[1])
	if t == nil || t == p || !t.Ready {
		s.sysL(p, "Нет такого игрока", "Player not found")
		return
	}
	s.teleportPlayer(t, p.X+s.tpMargin(p), p.Y, p.Z, p.Area)
	s.sysL(p, "Телепортирован к тебе: "+t.Nick, "Teleported to you: "+t.Nick)
	s.sysL(t, "Админ телепортировал тебя к себе", "An admin teleported you to them")
}

// console runs an admin command from stdin, rcon or /rcon and returns its output.
func (s *server) console(line string, from *player) string {
	f := strings.Fields(line)
	if len(f) == 0 {
		return ""
	}
	rest := strings.TrimSpace(line[len(f[0]):])
	var b strings.Builder
	switch strings.ToLower(f[0]) {
	case "say":
		s.sysAll(rest)
	case "players":
		for _, p := range s.players {
			n, oldest, _ := p.S.backlog(s.now)
			afk := ""
			if p.AFKSince > 0 {
				label := "idle"
				if p.AFK {
					label = "paused"
				}
				afk = fmt.Sprintf(" %s=%ds", label, (s.now-p.AFKSince)/1000)
			}
			fmt.Fprintf(&b, "%d %s hp=%d ar=%d pos=%.1f,%.1f,%.1f car=%d/%d ping=%d streamed=%d lost=%d late=%d unacked=%d/%dms%s %s\n",
				p.ID, p.Nick, p.HP, p.Armour, p.X, p.Y, p.Z, p.Car, p.Seat, p.Ping, len(p.stream), p.LostSyncs, p.LateSyncs, n, oldest, afk, p.Addr)
		}
	case "ents":
		// ents [nick kind]: totals, or models and spread of one owner's kind
		count := map[string]int{}
		for _, e := range s.world.ents {
			owner := "?"
			if o := s.byID[e.Owner]; o != nil {
				owner = o.Nick
			}
			if len(f) > 2 {
				if !strings.EqualFold(owner, f[1]) || strconv.Itoa(int(e.Kind)) != f[2] {
					continue
				}
				x, y, _, _ := blobPos(e.State)
				count[fmt.Sprintf("model %d near %.0f,%.0f", e.Model, math.Round(float64(x)/100)*100, math.Round(float64(y)/100)*100)]++
				continue
			}
			count[fmt.Sprintf("%s kind=%d", owner, e.Kind)]++
		}
		keys := make([]string, 0, len(count))
		for k := range count {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s: %d\n", k, count[k])
		}
	case "kick":
		if len(f) > 1 {
			if p := s.findPlayer(f[1]); p != nil {
				s.kick(p, tr(p, "Вас исключили с сервера", "You were kicked from the server"))
			}
		}
	case "unban":
		if len(f) > 1 && s.removeBan(f[1]) {
			b.WriteString("unbanned " + f[1])
		} else {
			b.WriteString("not found")
		}
	case "loc":
		if s.auto != 3 {
			return tr(from, "Базу можно выбрать в Hold", "Base selection requires Hold")
		}
		n := holdLocCount(s.mapName)
		if len(f) == 1 {
			return fmt.Sprintf(tr(from, "База Hold %d (0..%d, -1 случайная)", "Hold base %d (0..%d, -1 random)"), s.holdLoc, n-1)
		}
		loc, err := strconv.Atoi(f[1])
		if err != nil || loc < -1 || loc >= n {
			return fmt.Sprintf(tr(from, "loc 0..%d или -1", "loc 0..%d or -1"), n-1)
		}
		if loc < 0 {
			loc = rand.Intn(n)
		}
		next := byte(loc)
		s.holdNext = &next
		ru := fmt.Sprintf("Выбрана база №%d. Для перехода введите /mode %s.", next, s.mode)
		en := fmt.Sprintf("Base #%d selected. Use /mode %s to switch.", next, s.mode)
		s.sysAllL(ru, en)
		if from != nil {
			return ""
		}
		return fmt.Sprintf("base=%d, mode %s", next, s.mode)
	case "mode":
		if len(f) > 1 && !s.applyMode(f[1], true) {
			b.WriteString(tr(from, "нет такого режима. ", "Unknown mode. "))
		}
		fmt.Fprintf(&b, "mode=%s map=%s id=%d", s.mode, s.mapName, s.auto)
	case "time":
		if len(f) > 1 {
			if h, err := strconv.Atoi(f[1]); err == nil && h >= 0 && h < 24 {
				s.hour, s.minute, s.clockAt = byte(h), 0, s.now
				s.broadcastTime()
			}
		}
		fmt.Fprintf(&b, "%02d:%02d %02d.%02d weather=%d", s.hour, s.minute, s.day, s.month, s.weather)
	case "weather":
		if len(f) > 1 {
			if w, err := strconv.Atoi(f[1]); err == nil && w >= -1 && w < 256 {
				s.setWeather(w)
				s.broadcastTime()
			}
		}
		fmt.Fprintf(&b, "weather=%d", s.weather)
	case "world":
		// world: what the shared world holds; world reset: forget it, the
		// games offer theirs again; world <group> <i> <value>: set one fact.
		if len(f) > 1 && strings.EqualFold(f[1], "reset") {
			s.state.reset()
			for _, p := range s.players {
				s.sendState(p, stateReset, nil)
			}
			b.WriteString(tr(from, "Мир сброшен.\n", "World reset.\n"))
		}
		if len(f) > 3 {
			i, err1 := strconv.Atoi(f[2])
			v, err2 := strconv.Atoi(f[3])
			for _, g := range s.state.groups {
				if g.Name != f[1] || err1 != nil || err2 != nil || i < 0 || i >= int(g.Count) {
					continue
				}
				e := stateEntry{g.Base + uint32(i)*4, int32(v)}
				s.state.set(e.Off, e.Val, wallMs())
				for _, p := range s.players {
					s.sendState(p, 0, []stateEntry{e})
				}
				fmt.Fprintf(&b, "%s[%d] = %d\n", g.Name, i, v)
			}
		}
		anchored := 0
		for _, e := range s.world.ents {
			if e.Anchor != 0 {
				anchored++
			}
		}
		fmt.Fprintf(&b, tr(from, "Мир %s: %d значений, сущностей с якорем %d", "World %s: %d values, %d anchored entities"), s.state.path, len(s.state.vals), anchored)
		for _, g := range s.state.groups {
			n, gone := 0, 0
			for i := uint32(0); i < uint32(g.Count); i++ {
				if v, ok := s.state.vals[g.Base+i*4]; ok {
					n++
					if g.Respawn != nil && v == g.Respawn.When {
						gone++
					}
				}
			}
			fmt.Fprintf(&b, "\n  %s: %d", g.Name, n)
			if g.Respawn != nil {
				fmt.Fprintf(&b, tr(from, ", нет %d (вернутся через %s)", ", %d missing (respawn after %s)"), gone, g.Respawn.After)
			}
		}
	case "quit", "exit":
		go func() {
			s.shutdown()
		}()
		b.WriteString(tr(from, "Сервер выключается", "Server shutting down"))
	default:
		b.WriteString(tr(from,
			"say, players, ents, kick <id>, unban <ip>, loc [n|-1], mode <имя>, time <ч> [м], weather <id|-1>, world [reset | <группа> <i> <значение>], quit",
			"say, players, ents, kick <id>, unban <ip>, loc [n|-1], mode <name>, time <h> [m], weather <id|-1>, world [reset | <group> <i> <value>], quit"))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (s *server) onRcon(addr *net.UDPAddr, payload []byte) {
	r := rbuf{b: payload}
	pass, ok1 := r.str16()
	line, ok2 := r.str16()
	if !ok1 || !ok2 {
		return
	}
	out := "неверный пароль"
	if s.cfg.Rcon != "" && pass == s.cfg.Rcon {
		out = s.console(line, nil)
	}
	w := wbuf{}
	w.str16(out)
	s.sendLoose(addr, msgRconOut, w.b)
}

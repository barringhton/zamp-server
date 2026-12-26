package main

import (
	"strconv"
	"strings"
)

type weaponDef struct {
	ID      int
	Name    string
	Aliases []string
	Ammo    int
}

// Bullet weapons in ZA, including the alternate cities' loadouts.
// Scripted explosives and tranquilizers stay on the ordered path.
func bulletWeapon(id byte) bool {
	return id >= 22 && id <= 34 || id == 38 ||
		id >= 70 && id <= 91 || id >= 94 && id <= 105 ||
		id >= 111 && id <= 113 || id == 116 || id == 117 || id == 120 ||
		id >= 136 && id <= 147 || id == 149 || id == 150 || id == 152 ||
		id >= 165 && id <= 176 || id == 181 || id == 182 ||
		id >= 195 && id <= 206 || id == 211 || id == 212 ||
		id >= 225 && id <= 229
}

// Stock GTA SA + popular custom Zombie Andreas weapon definitions for /gun <name|id>.
var weaponTable = []weaponDef{
	// Melee
	{1, "Brass Knuckles", []string{"brass", "knuckles", "кастет"}, 1},
	{2, "Golf Club", []string{"golf", "клюшка"}, 1},
	{3, "Nightstick", []string{"stick", "дубинка"}, 1},
	{4, "Knife", []string{"нож"}, 1},
	{5, "Baseball Bat", []string{"bat", "бита"}, 1},
	{6, "Shovel", []string{"лопата"}, 1},
	{7, "Pool Cue", []string{"cue", "кий"}, 1},
	{8, "Katana", []string{"катана"}, 1},
	{9, "Chainsaw", []string{"saw", "бензопила", "пила"}, 1},
	{106, "Mech Wrench", []string{"wrench", "мехключ"}, 1},
	{108, "Technoblade", []string{"blade", "техноклинок"}, 1},
	{214, "Scythe", []string{"коса"}, 1},
	{231, "Pickaxe", []string{"кирка"}, 1},
	// Explosives & thrown
	{16, "Grenade", []string{"gren", "граната"}, 20},
	{17, "Teargas", []string{"smoke", "дым", "шашка"}, 20},
	{18, "Molotov", []string{"молотов"}, 20},
	{39, "Satchel", []string{"c4", "взрывпакет"}, 15},
	// Pistols
	{22, "Pistol", []string{"colt", "colt45", "пистолет"}, 300},
	{23, "Silenced 9mm", []string{"silenced", "sdpistol", "глушитель"}, 300},
	{24, "Desert Eagle", []string{"deagle", "desert", "дигл"}, 250},
	{89, "Beretta", []string{"беретта"}, 300},
	{98, "CZ75", []string{"cz"}, 300},
	{109, "Tranquilizer", []string{"tranq"}, 100},
	{225, "Mauser", []string{"маузер"}, 250},
	// Shotguns
	{25, "Shotgun", []string{"дробовик"}, 150},
	{26, "Sawnoff", []string{"sawn", "обрез"}, 150},
	{27, "SPAS-12", []string{"spas", "spas12", "спас"}, 200},
	{91, "Stubby", []string{"стабби"}, 150},
	{100, "Saiga-12", []string{"saiga", "saiga12", "сайга"}, 200},
	{102, "Striker", []string{"страйкер"}, 200},
	{103, "XM1014", []string{"xm"}, 200},
	{226, "BM3", []string{}, 200},
	// SMGs
	{28, "Micro Uzi", []string{"uzi", "узи"}, 500},
	{29, "MP5", []string{"мп5"}, 500},
	{32, "Tec-9", []string{"tec", "tec9", "тек"}, 500},
	{85, "KMP", []string{}, 500},
	{86, "P90", []string{"п90"}, 500},
	{87, "Scorpion", []string{"скорпион"}, 500},
	{227, "Kriss Vector", []string{"kvector", "vector", "вектор"}, 500},
	// Rifles
	{30, "AK-47", []string{"ak", "ak47", "ак", "калаш"}, 500},
	{31, "M4", []string{"м4"}, 500},
	{88, "CR15", []string{}, 500},
	{95, "AR-15", []string{"ar15", "ar"}, 500},
	{99, "G36C", []string{"g36"}, 500},
	{101, "SIG 550", []string{"sig", "sig550"}, 500},
	{104, "Galil", []string{"галил"}, 500},
	{105, "HK416", []string{"hk"}, 500},
	{228, "HK G3", []string{"hkg3", "g3"}, 500},
	// Snipers & heavy
	{33, "Country Rifle", []string{"rifle", "винтовка"}, 150},
	{34, "Sniper Rifle", []string{"sniper", "снайперка"}, 150},
	{96, "SVD", []string{"свд"}, 150},
	{97, "Bolt 308", []string{"bolt", "bolt308", "308"}, 150},
	{229, "AWP", []string{"авп"}, 150},
	{35, "RPG", []string{"rocket", "rlauncher", "рпг", "гранатомет"}, 25},
	{36, "Heat-Seeker RPG", []string{"hsrpg", "homing", "тепловой"}, 25},
	{37, "Flamethrower", []string{"flame", "огнемет"}, 500},
	{38, "Minigun", []string{"mini", "миниган"}, 2000},
	{92, "M79", []string{}, 30},
	{93, "Quad Rocket", []string{"quadrock", "quad"}, 20},
	{94, "M249", []string{"пулемет"}, 1000},
	{107, "MGL", []string{}, 30},
	{230, "SMAW", []string{}, 25},
	// Gear
	{41, "Spraycan", []string{"spray"}, 500},
	{42, "Extinguisher", []string{"огнетушитель"}, 500},
	{43, "Camera", []string{"камера"}, 50},
	{44, "Nightvision", []string{"nvg", "пнв"}, 1},
	{45, "Thermal Goggles", []string{"infrared", "thermal", "тепловизор"}, 1},
	{46, "Parachute", []string{"para", "парашют"}, 1},
	{151, "Binoculars", []string{"бинокль"}, 1},
}

func lookupWeapon(arg string) (int, string, int, bool) {
	q := strings.ToLower(strings.TrimSpace(arg))
	if q == "" {
		return 0, "", 0, false
	}
	if id, err := strconv.Atoi(q); err == nil {
		if id < 1 || id > 255 || id == 19 || id == 20 || id == 21 || id == 40 {
			return 0, "", 0, false
		}
		for _, w := range weaponTable {
			if w.ID == id {
				return w.ID, w.Name, w.Ammo, true
			}
		}
		defAmmo := 500
		if id <= 15 || id == 46 || id >= 214 && id <= 224 || id == 231 {
			defAmmo = 1
		}
		return id, "Weapon #" + strconv.Itoa(id), defAmmo, true
	}
	// Exact name or alias match first
	for _, w := range weaponTable {
		if strings.ToLower(w.Name) == q {
			return w.ID, w.Name, w.Ammo, true
		}
		for _, a := range w.Aliases {
			if a == q {
				return w.ID, w.Name, w.Ammo, true
			}
		}
	}
	// Prefix / substring match
	for _, w := range weaponTable {
		if strings.Contains(strings.ToLower(w.Name), q) {
			return w.ID, w.Name, w.Ammo, true
		}
		for _, a := range w.Aliases {
			if strings.Contains(a, q) {
				return w.ID, w.Name, w.Ammo, true
			}
		}
	}
	return 0, "", 0, false
}

# ZAMP Server

English | [Русский](README-ru.md)

Dedicated UDP multiplayer server for Zombie Andreas (Windows / Linux, Go).
Client repository: https://github.com/barringhton/zamp-client

Built as a personal experiment and shared as-is: bugs and crashes exist.

## Build & Run
```bash
go build -o zamp-server .
./zamp-server
```

Cross-compile Linux binary from Windows:
```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
go build -o zamp-server-linux-amd64 .
```

## Tests
```bash
go test ./...
```

## Configuration
Edit `server.json` (UDP port `7777`, RCON password, default gamemode, stream distance, tick rate).
Use `/rcon login <password>` in-game for admin commands (`/help` to view).

## Credits
Original Zombie Andreas mod: https://github.com/BloodTiger/zombie-andreas
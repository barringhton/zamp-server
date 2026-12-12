# ZAMP Server

[English](README.md) | Русский

Выделенный UDP-сервер мультиплеера для Zombie Andreas (Windows / Linux, Go).
Репозиторий клиента: https://github.com/barringhton/zamp-client

Сделано ради интереса и выложено как есть: баги и краши присутствуют.

## Сборка и запуск
```bash
go build -o zamp-server .
./zamp-server
```

Кросс-компиляция под Linux из Windows:
```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
go build -o zamp-server-linux-amd64 .
```

## Тесты
```bash
go test ./...
```

## Настройка
Параметры задаются в `server.json` (UDP порт `7777`, пароль RCON, стартовый режим, дистанция стрима, тикрейт).
В игре для админ-команд используйте `/rcon login <пароль>` (список команд: `/help`).

## Авторы оригинального мода
Zombie Andreas: https://github.com/BloodTiger/zombie-andreas
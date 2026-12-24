// zampctl sends one RCON command to a ZAMP server and prints the replies.
//
//	zampctl [-s host:port] [-p password] [-w seconds] command...
//	zampctl players
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

func main() {
	addr := flag.String("s", "127.0.0.1:7777", "server")
	pass := flag.String("p", "", "rcon password")
	wait := flag.Float64("w", 1, "seconds to wait for replies")
	flag.Parse()
	line := strings.Join(flag.Args(), " ")
	if strings.TrimSpace(line) == "" {
		fmt.Println("usage: zampctl [-s host:port] [-p pass] command")
		os.Exit(2)
	}
	if *wait <= 0 {
		*wait = 1
	}
	raddr, err := net.ResolveUDPAddr("udp4", *addr)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	c, err := net.DialUDP("udp4", nil, raddr)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer c.Close()
	body := str16(nil, *pass)
	body = str16(body, line)
	pkt := make([]byte, 12, 12+len(body))
	binary.LittleEndian.PutUint16(pkt, 0x415A)
	pkt[2], pkt[3] = 2, 22
	pkt = append(pkt, body...)
	if _, err := c.Write(pkt); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	deadline := time.Now().Add(time.Duration(*wait * float64(time.Second)))
	buf := make([]byte, 65536)
	got := 0
	for time.Now().Before(deadline) {
		_ = c.SetReadDeadline(deadline)
		n, err := c.Read(buf)
		if err != nil {
			break
		}
		if n < 14 || buf[3] != 23 {
			continue
		}
		l := int(binary.LittleEndian.Uint16(buf[12:]))
		if 14+l > n {
			l = n - 14
		}
		fmt.Println(string(buf[14 : 14+l]))
		got++
	}
	if got == 0 {
		fmt.Println("(нет ответа)")
		os.Exit(1)
	}
}

func str16(b []byte, s string) []byte {
	b = binary.LittleEndian.AppendUint16(b, uint16(len(s)))
	return append(b, s...)
}

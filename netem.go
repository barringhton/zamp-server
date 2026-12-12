package main

import (
	"fmt"
	"math/rand"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Optional UDP network impairment emulator for local stress testing.
// Controlled by env ZAMP_NETEM="delayMs,jitterMs,lossPct" (e.g. "50,15,3" gives
// ~100 ms RTT, ±30 ms jitter, and 3% packet loss). Disabled (nil) in production.
type netem struct {
	delayMs  int
	jitterMs int
	lossPct  int
}

func loadNetem() *netem {
	raw := strings.TrimSpace(os.Getenv("ZAMP_NETEM"))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) < 1 {
		return nil
	}
	d, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
	j, l := 0, 0
	if len(parts) >= 2 {
		j, _ = strconv.Atoi(strings.TrimSpace(parts[1]))
	}
	if len(parts) >= 3 {
		l, _ = strconv.Atoi(strings.TrimSpace(parts[2]))
	}
	if d <= 0 && j <= 0 && l <= 0 {
		return nil
	}
	fmt.Printf("netem enabled: delay=%dms jitter=%dms loss=%d%%\n", d, j, l)
	return &netem{delayMs: d, jitterMs: j, lossPct: l}
}

func (n *netem) send(conn *net.UDPConn, addr *net.UDPAddr, b []byte) {
	if n.lossPct > 0 && rand.Intn(100) < n.lossPct {
		return
	}
	ms := n.delayMs
	if n.jitterMs > 0 {
		ms += rand.Intn(2*n.jitterMs+1) - n.jitterMs
	}
	if ms <= 0 {
		_, _ = conn.WriteToUDP(b, addr)
		return
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	time.AfterFunc(time.Duration(ms)*time.Millisecond, func() {
		_, _ = conn.WriteToUDP(cp, addr)
	})
}
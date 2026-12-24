package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

var validLogin = regexp.MustCompile("^[A-Za-z0-9_]{1,24}$")

// v1 records use Argon2id with the parameters below. The version lets
// future builds migrate credentials at login without breaking old profiles.
const accountVersion = 1

type credential struct {
	Version    int
	Salt, Hash []byte
}
type grant struct {
	ip, nick string
	expiry   time.Time
}
type authService struct {
	dir      string
	mu       sync.Mutex
	grants   map[string]grant
	attempts map[string]time.Time
	workers  chan struct{}
}

func writePrivate(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".saving-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func (s *server) startAuth(dir string) error {
	dir = filepath.Join(dir, "accounts")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	a := &authService{dir: dir, grants: map[string]grant{}, attempts: map[string]time.Time{}, workers: make(chan struct{}, 3)}
	addr := s.conn.LocalAddr().(*net.UDPAddr)
	var cert *tls.Certificate
	if s.cfg.Cert != "" || s.cfg.Key != "" {
		c, err := tls.LoadX509KeyPair(s.cfg.Cert, s.cfg.Key)
		if err != nil {
			return err
		}
		cert = &c
	} else if !addr.IP.IsLoopback() {
		return fmt.Errorf("configure authCert and authKey for non-loopback servers")
	}
	ln, err := net.Listen("tcp4", addr.String())
	if err != nil {
		return err
	}
	if cert != nil {
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12})
	}
	s.accounts = a
	srv := http.Server{Handler: a, ReadTimeout: 5 * time.Second, WriteTimeout: 8 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096}
	go func() {
		if err := srv.Serve(ln); err != nil {
			fmt.Println("auth:", err)
		}
	}()
	return nil
}
func (a *authService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "POST" || r.URL.Path != "/session" || r.Header.Get("Origin") != "" {
		w.WriteHeader(404)
		return
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 416))
	defer clear(data)
	if e != nil {
		w.WriteHeader(400)
		return
	}
	user, password, ok := bytes.Cut(data, []byte{'\n'})
	nick := string(user)
	length := utf8.RuneCount(password)
	if !ok || !validLogin.MatchString(nick) || !utf8.Valid(password) || length < 10 || length > 96 || bytes.IndexFunc(password, unicode.IsControl) >= 0 {
		w.WriteHeader(400)
		return
	}
	nick = strings.ToLower(nick)
	select {
	case a.workers <- struct{}{}:
		defer func() { <-a.workers }()
	default:
		w.WriteHeader(429)
		return
	}
	a.mu.Lock()
	now := time.Now()
	for k, t := range a.attempts {
		if now.After(t) {
			delete(a.attempts, k)
		}
	}
	for k, g := range a.grants {
		if now.After(g.expiry) {
			delete(a.grants, k)
		}
	}
	if len(a.attempts) > 4096 || len(a.grants) > 2048 || now.Before(a.attempts[ip]) || now.Before(a.attempts["/"+nick]) {
		a.mu.Unlock()
		w.WriteHeader(429)
		return
	}
	a.attempts[ip] = now.Add(time.Second)
	a.attempts["/"+nick] = now.Add(2 * time.Second)
	a.mu.Unlock()
	path := filepath.Join(a.dir, "user-"+nick+".json")
	raw, err := os.ReadFile(path)
	fresh := os.IsNotExist(err)
	var c credential
	if fresh {
		c.Version = accountVersion
		c.Salt = make([]byte, 16)
		rand.Read(c.Salt)
	} else if err != nil || json.Unmarshal(raw, &c) != nil || (c.Version != 0 && c.Version != accountVersion) || len(c.Salt) != 16 || len(c.Hash) != 32 {
		w.WriteHeader(500)
		return
	}
	key := argon2.IDKey(password, c.Salt, 3, 64*1024, 2, 32)
	defer clear(key)
	if fresh {
		if r.Header.Get("X-Register") != "1" {
			w.WriteHeader(401)
			return
		}
		c.Hash = key
		a.mu.Lock()
		_, err = os.Stat(path)
		if os.IsNotExist(err) {
			err = writePrivate(path, c)
		} else {
			err = fmt.Errorf("already exists")
		}
		a.mu.Unlock()
		if err != nil {
			w.WriteHeader(409)
			return
		}
	} else if subtle.ConstantTimeCompare(key, c.Hash) != 1 || r.Header.Get("X-Register") == "1" {
		w.WriteHeader(401)
		return
	}
	token := make([]byte, 32)
	rand.Read(token)
	ticket := hex.EncodeToString(token)
	clear(token)
	a.mu.Lock()
	a.grants[ticket] = grant{ip, nick, time.Now().Add(time.Minute)}
	a.mu.Unlock()
	io.WriteString(w, ticket)
}
func (a *authService) consume(ip, nick, ticket string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	g, ok := a.grants[ticket]
	if !ok || g.ip != ip || g.nick != strings.ToLower(nick) || time.Now().After(g.expiry) {
		return false
	}
	delete(a.grants, ticket)
	return true
}

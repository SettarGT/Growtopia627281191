// Command udpbot is a native UDP test client for the gameserver.
//
// It speaks the same binary protocol as a real game client over raw UDP
// (no WebSocket), registers/logs in with Argon2-verified credentials,
// streams 30 Hz movement intent and prints live counters. Use it to:
//
//	prove the UDP path works:        udpbot -addr host:8080 -name demo
//	spawn many cubes at once:        udpbot -n 20
//	load-test the server:            udpbot -n 200 -quiet -duration 2m
package main

import (
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/settargt/gtcore/internal/protocol"
)

var (
	addrFlag     = flag.String("addr", "127.0.0.1:8080", "server udp address")
	nameFlag     = flag.String("name", "", "bot base name (default: bot_<random>)")
	passFlag     = flag.String("pass", "botpass123", "bot account password")
	countFlag    = flag.Int("n", 1, "number of bots")
	durationFlag = flag.Duration("duration", 0, "run duration (0 = until Ctrl+C)")
	quietFlag    = flag.Bool("quiet", false, "only print aggregate stats")
	loginMode    = flag.String("mode", "register", "register | password | token")
	tokenFlag    = flag.String("token", "", "JWT for token mode")
	hwidFlag     = flag.String("hwid", "", "device id (default: random per run)")
	jitterFlag   = flag.Bool("jitter", false, "simulate lossy network (drop 2% inputs)")
)

func main() {
	flag.Parse()
	rand.Seed(time.Now().UnixNano())

	baseName := *nameFlag
	if baseName == "" {
		baseName = fmt.Sprintf("bot_%04d", rand.Intn(10000))
	}
	hwid := *hwidFlag
	if hwid == "" {
		hwid = fmt.Sprintf("botdevice-%s-%d", sanitize(baseName), rand.Int63())
	}

	log.SetPrefix("[udpbot] ")
	fmt.Printf("UDP bot client -> %s  (%d bot, hwid=%s)\n", *addrFlag, *countFlag, hwid)

	// signal channel (owned by the signal package, never closed by us)
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	// our own stop channel: closed exactly once when we decide to finish
	stop := make(chan struct{})

	var totals struct {
		sent     atomic.Uint64
		recv     atomic.Uint64
		snapshots atomic.Uint64
		pongs    atomic.Uint64
		corrections atomic.Uint64
	}

	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < *countFlag; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := baseName
			if *countFlag > 1 {
				name = fmt.Sprintf("%s_%d", baseName, idx+1)
			}
			if err := runBot(name, hwid, &totals, stop); err != nil {
				if !*quietFlag {
					log.Printf("bot %s exited: %v", name, err)
				}
			}
		}(i)
	}

	// periodic aggregate report
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		lastSent, lastRecv := uint64(0), uint64(0)
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				sent, recv := totals.sent.Load(), totals.recv.Load()
				fmt.Printf("[%6.1fs] bots=%d pps_tx=%d pps_rx=%d snapshots=%d pongs=%d\n",
					time.Since(start).Seconds(), *countFlag,
					(sent-lastSent)/5, (recv-lastRecv)/5,
					totals.snapshots.Load(), totals.pongs.Load())
				lastSent, lastRecv = sent, recv
			}
		}
	}()

	if *durationFlag > 0 {
		time.AfterFunc(*durationFlag, func() { close(stop) })
	}
	go func() {
		<-sigCh
		select {
		case <-stop:
		default:
			close(stop)
		}
	}()
	wg.Wait()
	fmt.Printf("done: sent=%d recv=%d snapshots=%d pongs=%d\n",
		totals.sent.Load(), totals.recv.Load(), totals.snapshots.Load(), totals.pongs.Load())
}

func runBot(name, hwid string, totals *struct {
	sent        atomic.Uint64
	recv        atomic.Uint64
	snapshots   atomic.Uint64
	pongs       atomic.Uint64
	corrections atomic.Uint64
}, stop <-chan struct{}) error {

	raddr, err := net.ResolveUDPAddr("udp", *addrFlag)
	if err != nil {
		return err
	}
	conn, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		return err
	}
	defer conn.Close()

	// ---- login (register first run, then password) ----
	mode := byte(protocol.LoginModeRegister)
	switch *loginMode {
	case "password":
		mode = protocol.LoginModePassword
	case "token":
		mode = protocol.LoginModeToken
	}
	secret := *passFlag
	if mode == protocol.LoginModeToken {
		secret = *tokenFlag
	}
	login := &protocol.Login{
		Version:  protocol.ProtocolVersion,
		Mode:     mode,
		Username: name,
		Secret:   secret,
		HWID:     hwid,
	}
	if _, err := conn.Write(login.Encode()); err != nil {
		return err
	}

	var (
		sessionID uint32
		token     string
		worldOK   bool
	)
	_ = token
	deadline := time.Now().Add(10 * time.Second)
	for !worldOK {
		if time.Now().After(deadline) {
			return fmt.Errorf("login/world handshake timeout")
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 1500)
		n, err := conn.Read(buf)
		if err != nil {
			// retry register once in case the account already exists
			if mode == protocol.LoginModeRegister {
				mode = protocol.LoginModePassword
				login.Mode = mode
				_, _ = conn.Write(login.Encode())
				continue
			}
			return err
		}
		totals.recv.Add(1)
		switch buf[0] {
		case protocol.S2CLoginOK:
			r, err := protocol.NewReader(buf[:n])
			if err != nil {
				return err
			}
			_ = r.ID()
			if sessionID, err = r.U32(); err != nil {
				return err
			}
			if _, err = r.U32(); err != nil { // player id
				return err
			}
			if token, err = r.Str(protocol.MaxTokenLen); err != nil {
				return err
			}
			if !*quietFlag {
				log.Printf("%s logged in (session=%d, token=%d b)", name, sessionID, len(token))
			}
		case protocol.S2CWorldData:
			worldOK = true
		case protocol.S2CLoginFail:
			r, _ := protocol.NewReader(buf[:n])
			_ = r.ID()
			code, _ := r.U8()
			msg, _ := r.Str(128)
			return fmt.Errorf("login failed (%d): %s", code, msg)
		case protocol.S2CKick:
			return fmt.Errorf("kicked during login")
		}
	}

	// ---- game loop: input stream at 30 Hz ----
	seq := uint32(0)
	dir := 1
	lastDirSwitch := time.Now()
	lastJump := time.Now()
	pingTicker := time.NewTicker(time.Second)
	defer pingTicker.Stop()

	inputTicker := time.NewTicker(time.Second / 30)
	defer inputTicker.Stop()

	inBuf := make([]byte, 1500)
	go func() {
		for {
			_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
			n, err := conn.Read(inBuf)
			if err != nil || n < 1 {
				return
			}
			totals.recv.Add(1)
			switch inBuf[0] {
			case protocol.S2CSnapshot:
				totals.snapshots.Add(1)
			case protocol.S2CPong:
				totals.pongs.Add(1)
			case protocol.S2CKick:
				return
			}
		}
	}()

	for {
		select {
		case <-stop:
			_, _ = conn.Write(protocol.Logout{SessionID: sessionID}.Encode())
			return nil
		case <-pingTicker.C:
			_, _ = conn.Write(protocol.Ping{SessionID: sessionID, ClientTime: uint32(time.Now().UnixMilli() & 0xffffffff)}.Encode())
			totals.sent.Add(1)
		case <-inputTicker.C:
			if time.Since(lastDirSwitch) > time.Duration(1500+rand.Intn(2500))*time.Millisecond {
				dir = -dir
				lastDirSwitch = time.Now()
			}
			mask := byte(0)
			if dir < 0 {
				mask |= protocol.InputLeft
			} else {
				mask |= protocol.InputRight
			}
			if time.Since(lastJump) > time.Duration(2000+rand.Intn(4000))*time.Millisecond {
				mask |= protocol.InputJump
				lastJump = time.Now()
			}
			seq++
			pkt := protocol.Input{SessionID: sessionID, Seq: seq, Mask: mask}.Encode()
			if *jitterFlag && rand.Intn(50) < 1 {
				continue // simulated loss
			}
			if _, err := conn.Write(pkt); err != nil {
				return err
			}
			totals.sent.Add(1)
		}
	}
}

func sanitize(s string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(s) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

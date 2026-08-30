package store

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MiniRedis is a deliberately small Redis client speaking the RESP
// protocol directly. Part 1 needs only SET/GET/DEL/SADD/SREM/SCARD for the
// presence layer, so instead of pulling a heavy dependency the server ships
// ~150 auditable lines. A production node can swap this for any client
// library without touching call sites (Presence interface).
type MiniRedis struct {
	addr string

	mu   sync.Mutex
	conn net.Conn
	rw   *bufio.ReadWriter
}

// NewMiniRedis creates a lazily-connecting Redis client.
func NewMiniRedis(addr string) *MiniRedis { return &MiniRedis{addr: addr} }

// Close closes the connection.
func (r *MiniRedis) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn != nil {
		err := r.conn.Close()
		r.conn, r.rw = nil, nil
		return err
	}
	return nil
}

func (r *MiniRedis) connect() error {
	if r.conn != nil {
		return nil
	}
	conn, err := net.DialTimeout("tcp", r.addr, 3*time.Second)
	if err != nil {
		return err
	}
	r.conn = conn
	r.rw = bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	return nil
}

func (r *MiniRedis) reset() {
	if r.conn != nil {
		_ = r.conn.Close()
	}
	r.conn, r.rw = nil, nil
}

// Do executes a command and returns the parsed reply:
// string for simple/bulk replies, int64 for integers, nil for nil replies.
func (r *MiniRedis) Do(_ context.Context, args ...string) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.connect(); err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	if _, err := r.rw.WriteString(b.String()); err != nil {
		r.reset()
		return nil, err
	}
	if err := r.rw.Flush(); err != nil {
		r.reset()
		return nil, err
	}
	reply, err := readReply(r.rw.Reader)
	if err != nil {
		r.reset()
		return nil, err
	}
	return reply, nil
}

func readReply(br *bufio.Reader) (any, error) {
	line, err := readLine(br)
	if err != nil {
		return nil, err
	}
	if len(line) == 0 {
		return nil, errors.New("redis: empty reply")
	}
	switch line[0] {
	case '+':
		return line[1:], nil
	case '-':
		return nil, errors.New("redis: " + line[1:])
	case ':':
		return strconv.ParseInt(line[1:], 10, 64)
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		buf := make([]byte, n+2) // data + CRLF
		if _, err := readFull(br, buf); err != nil {
			return nil, err
		}
		return string(buf[:n]), nil
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			v, err := readReply(br)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	return nil, fmt.Errorf("redis: unknown reply %q", line)
}

func readLine(br *bufio.Reader) (string, error) {
	s, err := br.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(s, "\r\n"), nil
}

func readFull(br *bufio.Reader, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := br.Read(buf[total:])
		if n > 0 {
			total += n
		}
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// ---------------------------------------------------------------------------
// RedisPresence: the volatile live layer (who is online, in which world)
// ---------------------------------------------------------------------------

// RedisPresence implements Presence on Redis.
//
// Layout:
//	gt:online            SET of user ids currently connected
//	gt:user:<id>:world   STRING world name with a TTL (self-healing if a
//	                     node crashes without calling SetOffline)
type RedisPresence struct {
	r        *MiniRedis
	fallback *MemPresence // used when Redis is unreachable, so the demo never breaks
}

// NewRedisPresence wraps a MiniRedis into the Presence interface.
func NewRedisPresence(r *MiniRedis) *RedisPresence {
	return &RedisPresence{r: r, fallback: NewMemPresence()}
}

// SetOnline marks a user online and refreshes the TTL.
func (p *RedisPresence) SetOnline(ctx context.Context, userID int64, world string) error {
	p.fallback.SetOnline(ctx, userID, world)
	_, err := p.r.Do(ctx, "SADD", "gt:online", strconv.FormatInt(userID, 10))
	if err != nil {
		return err
	}
	_, err = p.r.Do(ctx, "SET", "gt:user:"+strconv.FormatInt(userID, 10)+":world", world, "EX", "180")
	return err
}

// SetOffline removes a user from the online set.
func (p *RedisPresence) SetOffline(ctx context.Context, userID int64) error {
	p.fallback.SetOffline(ctx, userID)
	id := strconv.FormatInt(userID, 10)
	_, err := p.r.Do(ctx, "SREM", "gt:online", id)
	if err != nil {
		return err
	}
	_, err = p.r.Do(ctx, "DEL", "gt:user:"+id+":world")
	return err
}

// OnlineCount returns the number of connected users.
func (p *RedisPresence) OnlineCount(ctx context.Context) (int, error) {
	v, err := p.r.Do(ctx, "SCARD", "gt:online")
	if err != nil {
		// degrade gracefully to the local mirror
		return p.fallback.OnlineCount(ctx)
	}
	n, _ := v.(int64)
	return int(n), nil
}

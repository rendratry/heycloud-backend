package projectzip

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"time"
)

// ClamAV asks a clamd server, which must not be reachable from the internet.
type ClamAV struct{ Addr string }

type clamSession struct {
	conn net.Conn
	r    *bufio.Reader
	stop func() bool
}

func (c ClamAV) Open(ctx context.Context) (Scan, error) {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", c.Addr)
	if err != nil {
		return nil, fmt.Errorf("reach the virus scanner: %w", err)
	}
	s := &clamSession{conn: conn, r: bufio.NewReader(conn), stop: context.AfterFunc(ctx, func() { conn.Close() })}
	if _, err := conn.Write([]byte("zIDSESSION\x00")); err != nil {
		s.Close()
		return nil, fmt.Errorf("reach the virus scanner: %w", err)
	}
	return s, nil
}

// Check sends one file and waits for "<n>: stream: OK" or "... <name> FOUND".
func (s *clamSession) Check(content []byte) (string, error) {
	s.conn.SetDeadline(time.Now().Add(time.Minute)) //nolint:errcheck
	message := append([]byte("zINSTREAM\x00"), binary.BigEndian.AppendUint32(nil, uint32(len(content)))...)
	buffers := net.Buffers{message, content, make([]byte, 4)}
	if _, err := buffers.WriteTo(s.conn); err != nil {
		return "", err
	}
	reply, err := s.r.ReadString(0)
	if err != nil {
		return "", err
	}
	reply = strings.TrimSuffix(reply, "\x00")
	_, verdict, _ := strings.Cut(reply, "stream: ")
	if verdict == "OK" {
		return "", nil
	}
	if name, found := strings.CutSuffix(verdict, " FOUND"); found {
		return name, nil
	}
	return "", fmt.Errorf("unexpected answer %q", reply)
}

func (s *clamSession) Close() error {
	s.stop()
	return s.conn.Close()
}

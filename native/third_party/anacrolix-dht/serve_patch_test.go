package dht

import (
	"errors"
	"net"
	"testing"
	"time"

)

type brokenConn struct{ n int }

var testAddr net.Addr = &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 49159}

func (c *brokenConn) ReadFrom(b []byte) (int, net.Addr, error) {
	c.n++
	if c.n > 1 {
		return 0, testAddr, errors.New("read udp4 0.0.0.0:49159: recvfrom: socket is not connected")
	}
	return 0, testAddr, nil
}
func (c *brokenConn) WriteTo(b []byte, addr net.Addr) (int, error) { return len(b), nil }
func (c *brokenConn) Close() error                                 { return nil }
func (c *brokenConn) LocalAddr() net.Addr                          { return &net.UDPAddr{} }
func (c *brokenConn) SetDeadline(t time.Time) error                { return nil }
func (c *brokenConn) SetReadDeadline(t time.Time) error            { return nil }
func (c *brokenConn) SetWriteDeadline(t time.Time) error           { return nil }

func TestServeSocketErrorDoesNotPanic(t *testing.T) {
	cfg := NewDefaultServerConfig()
	cfg.Conn = &brokenConn{}
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	s.Close()
	t.Log("no panic, patched behavior OK")
}

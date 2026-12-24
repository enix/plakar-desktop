package webui

import (
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"testing"
)

func TestOtherUsersAreRefused(t *testing.T) {
	for name, peer := range map[string]func(net.Conn) (int, error){
		"other user": func(net.Conn) (int, error) { return os.Getuid() + 1, nil },
		"unknown":    func(net.Conn) (int, error) { return -1, errPeerNotFound },
	} {
		s := New(&fakeBackend{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		s.peerUID = peer
		u, err := s.URL("/")
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := http.Get(u); err == nil {
			resp.Body.Close()
			t.Errorf("%s: got an answer: %s", name, resp.Status)
		}
		if len(s.tokens) != 1 {
			t.Errorf("%s: the login token was used", name)
		}
		s.Close()
	}
}

func TestPeerUID(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if uid, err := peerUID(c); err != nil || uid != os.Getuid() {
		t.Errorf("uid = %d, %v", uid, err)
	}
	if _, err := peerUID(nopConn{}); !errors.Is(err, errPeerNotFound) {
		t.Errorf("not TCP: %v", err)
	}
}

type nopConn struct{ net.Conn }

func (nopConn) LocalAddr() net.Addr  { return &net.UnixAddr{} }
func (nopConn) RemoteAddr() net.Addr { return &net.UnixAddr{} }

func TestFindUID(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("sample from a little-endian computer")
	}
	const table = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1 1 0 100 0 0 10 0
   1: 0100007F:1F90 0100007F:C350 01 00000000:00000000 00:00000000 00000000  1000        0 2 1 0 100 0 0 10 0
   2: 0100007F:C350 0100007F:1F90 01 00000000:00000000 00:00000000 00000000  1001        0 3 1 0 100 0 0 10 0
   3: 0000000000000000FFFF00000100007F:C351 0000000000000000FFFF00000100007F:1F90 01 00000000:00000000 00:00000000 00000000  1002        0 4 1 0 100 0 0 10 0
`
	server := netip.MustParseAddrPort("127.0.0.1:8080")
	for client, want := range map[string]int{"127.0.0.1:50000": 1001, "127.0.0.1:50001": 1002} {
		if uid, ok := findUID(table, netip.MustParseAddrPort(client), server); !ok || uid != want {
			t.Errorf("%s: uid = %d, %v, want %d", client, uid, ok, want)
		}
	}
	if _, ok := findUID(table, netip.MustParseAddrPort("127.0.0.1:50002"), server); ok {
		t.Error("unknown connection found")
	}
}

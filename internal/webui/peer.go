package webui

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// ownerListener only accepts connections made by the user running the application. The
// loopback interface is shared by all the users of the computer, and what opens a session
// can leak to them: a login token through the arguments of xdg-open, the session cookie
// through another web server on 127.0.0.1 (cookies are shared by all the ports of a host).
type ownerListener struct {
	net.Listener
	uid     int
	peerUID func(net.Conn) (int, error)
	log     *slog.Logger
}

func (l *ownerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uid, err := l.peerUID(c)
		if err == nil && uid == l.uid {
			return c, nil
		}
		l.log.Warn("configuration UI: connection refused, it does not come from the current user", "uid", uid, "err", err)
		c.Close()
	}
}

var errPeerNotFound = errors.New("owner of the connection not found")

// peerUID returns the user who owns the other end of a loopback TCP connection.
func peerUID(c net.Conn) (int, error) {
	local, ok1 := c.LocalAddr().(*net.TCPAddr)
	remote, ok2 := c.RemoteAddr().(*net.TCPAddr)
	if !ok1 || !ok2 {
		return -1, errPeerNotFound
	}
	// The kernel does not produce these files atomically: a line can be missed while other
	// connections open and close.
	for range 3 {
		for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
			table, err := os.ReadFile(file)
			if errors.Is(err, os.ErrNotExist) { // IPv6 disabled
				continue
			}
			if err != nil {
				return -1, err
			}
			if uid, ok := findUID(string(table), remote.AddrPort(), local.AddrPort()); ok {
				return uid, nil
			}
		}
	}
	return -1, errPeerNotFound
}

// findUID looks for the socket going from one address to another in the format of
// /proc/net/tcp and tcp6.
func findUID(table string, from, to netip.AddrPort) (int, bool) {
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		v6 := len(f[1]) > len("0100007F:1F90")
		if f[1] != procAddr(from, v6) || f[2] != procAddr(to, v6) {
			continue
		}
		uid, err := strconv.Atoi(f[7])
		return uid, err == nil
	}
	return 0, false
}

// procAddr formats an address as the kernel does: 32-bit words in native byte order.
func procAddr(a netip.AddrPort, v6 bool) string {
	b := a.Addr().Unmap().AsSlice()
	if v6 {
		b16 := a.Addr().As16()
		b = b16[:]
	}
	var s strings.Builder
	for i := 0; i < len(b); i += 4 {
		fmt.Fprintf(&s, "%08X", binary.NativeEndian.Uint32(b[i:]))
	}
	return fmt.Sprintf("%s:%04X", s.String(), a.Port())
}

package portal

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

// startBus runs a private session bus.
func startBus(t *testing.T) *dbus.Conn {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon not installed")
	}
	cmd := exec.Command(bin, "--session", "--nofork", "--print-address", "--address=unix:dir="+t.TempDir())
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", strings.TrimSpace(addr))
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// fakePortal answers OpenFile with a fixed response, or never if respond is false.
type fakePortal struct {
	conn    *dbus.Conn
	mu      sync.Mutex // protects what follows, except closed
	respond bool
	code    uint32
	uris    []string
	options map[string]dbus.Variant
	closed  chan struct{}
}

type request struct{ closed chan struct{} }

func (r request) Close() *dbus.Error { close(r.closed); return nil }

func (f *fakePortal) OpenFile(sender dbus.Sender, _, _ string, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.options = options
	token, _ := options["handle_token"].Value().(string)
	path := dbus.ObjectPath(objectPath + "/request/" + strings.ReplaceAll(strings.TrimPrefix(string(sender), ":"), ".", "_") + "/" + token)
	_ = f.conn.Export(request{f.closed}, path, requestIfc)
	if f.respond {
		_ = f.conn.Emit(path, requestIfc+".Response", f.code, map[string]dbus.Variant{"uris": dbus.MakeVariant(f.uris)})
	}
	return path, nil
}

func serve(t *testing.T, f *fakePortal, version uint32) {
	t.Helper()
	f.conn = startBus(t)
	f.closed = make(chan struct{})
	if err := f.conn.Export(f, objectPath, chooser); err != nil {
		t.Fatal(err)
	}
	if _, err := prop.Export(f.conn, objectPath, prop.Map{chooser: {"version": {Value: version}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.RequestName(busName, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
}

func TestChooseFolders(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f := &fakePortal{respond: true, uris: []string{"file:///home/me/Mes%20donn%C3%A9es", "file:///srv"}}
	serve(t, f, 4)
	got, err := ChooseFolders(ctx, "Folders")
	if err != nil || !slices.Equal(got, []string{"/home/me/Mes données", "/srv"}) {
		t.Errorf("got %q, %v", got, err)
	}
	set := func(code uint32, uris ...string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.code, f.uris = code, uris
	}
	f.mu.Lock()
	if d, _ := f.options["directory"].Value().(bool); !d {
		t.Error("the dialog does not choose folders")
	}
	f.mu.Unlock()
	set(1)
	if got, err := ChooseFolders(ctx, "Folders"); err != nil || got != nil {
		t.Errorf("cancelled: got %q, %v", got, err)
	}
	set(0, "sftp://host/x")
	if _, err := ChooseFolders(ctx, "Folders"); err == nil {
		t.Error("remote folder accepted")
	}
}

func TestContextClosesDialog(t *testing.T) {
	f := &fakePortal{}
	serve(t, f, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := ChooseFolders(ctx, "Folders"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	select {
	case <-f.closed:
	case <-time.After(5 * time.Second):
		t.Error("dialog left open")
	}
}

func TestUnavailable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	startBus(t)
	if _, err := ChooseFolders(ctx, "Folders"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no portal: err = %v", err)
	}
	serve(t, &fakePortal{}, 2)
	if _, err := ChooseFolders(ctx, "Folders"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("old portal: err = %v", err)
	}
}

// Package notify sends desktop notifications through org.freedesktop.Notifications.
package notify

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	busName    = "org.freedesktop.Notifications"
	objectPath = "/org/freedesktop/Notifications"
	iface      = "org.freedesktop.Notifications"
)

// callTimeout bounds calls to the desktop: notifications are sent by the goroutines that run
// the backups, which a frozen service must not block. A variable for the tests.
var callTimeout = 5 * time.Second

// Urgency levels of the notification specification.
const (
	UrgencyLow      byte = 0
	UrgencyNormal   byte = 1
	UrgencyCritical byte = 2
)

// Action is a button shown on a notification.
type Action struct {
	Key    string
	Label  string
	Invoke func()
}

// Notification is a desktop notification.
type Notification struct {
	Summary string
	Body    string
	Icon    string // freedesktop icon name, e.g. "dialog-error"
	Urgency byte
	Actions []Action
	// ReplaceKey replaces the previous notification sent with the same key.
	ReplaceKey string
}

// Notifier sends notifications. If the session bus is unavailable it only logs them.
type Notifier struct {
	appName string
	log     *slog.Logger
	conn    *dbus.Conn

	mu       sync.Mutex
	actions  map[uint32][]Action
	replaced map[string]uint32
}

// New connects to the session bus. It never fails: without a bus, notifications are logged.
func New(appName string, log *slog.Logger) *Notifier {
	n := &Notifier{appName: appName, log: log, actions: map[uint32][]Action{}, replaced: map[string]uint32{}}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		log.Warn("desktop notifications unavailable", "err", err)
		return n
	}
	n.conn = conn
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchInterface(iface), dbus.WithMatchObjectPath(objectPath)); err != nil {
		log.Warn("cannot subscribe to notification signals", "err", err)
	}
	ch := make(chan *dbus.Signal, 16)
	conn.Signal(ch)
	go n.listen(ch)
	return n
}

func (n *Notifier) listen(ch chan *dbus.Signal) {
	for sig := range ch {
		switch sig.Name {
		case iface + ".ActionInvoked":
			if len(sig.Body) != 2 {
				continue
			}
			id, _ := sig.Body[0].(uint32)
			key, _ := sig.Body[1].(string)
			n.mu.Lock()
			acts := n.actions[id]
			n.mu.Unlock()
			for _, a := range acts {
				if a.Key == key && a.Invoke != nil {
					go a.Invoke()
				}
			}
		case iface + ".NotificationClosed":
			if len(sig.Body) < 1 {
				continue
			}
			id, _ := sig.Body[0].(uint32)
			n.mu.Lock()
			delete(n.actions, id)
			n.mu.Unlock()
		}
	}
}

// Send shows a notification.
func (n *Notifier) Send(nt Notification) {
	n.log.Info("notification", "summary", nt.Summary, "body", nt.Body)
	if n.conn == nil {
		return
	}
	n.mu.Lock()
	replaces := n.replaced[nt.ReplaceKey]
	n.mu.Unlock()

	var actions []string
	for _, a := range nt.Actions {
		actions = append(actions, a.Key, a.Label)
	}
	hints := map[string]dbus.Variant{"urgency": dbus.MakeVariant(nt.Urgency)}
	var id uint32
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	err := n.conn.Object(busName, objectPath).CallWithContext(ctx, iface+".Notify", 0,
		n.appName, replaces, nt.Icon, nt.Summary, nt.Body, actions, hints, int32(-1)).Store(&id)
	if err != nil {
		n.log.Warn("cannot send notification", "err", err)
		return
	}
	n.mu.Lock()
	if len(nt.Actions) > 0 {
		n.actions[id] = nt.Actions
	}
	if nt.ReplaceKey != "" {
		n.replaced[nt.ReplaceKey] = id
	}
	n.mu.Unlock()
}

// Close releases the bus connection.
func (n *Notifier) Close() {
	if n.conn != nil {
		n.conn.Close()
	}
}

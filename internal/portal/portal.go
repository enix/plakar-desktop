// Package portal opens the desktop's native folder chooser through xdg-desktop-portal.
package portal

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	busName    = "org.freedesktop.portal.Desktop"
	objectPath = "/org/freedesktop/portal/desktop"
	chooser    = "org.freedesktop.portal.FileChooser"
	requestIfc = "org.freedesktop.portal.Request"
	// callTimeout leaves time for the portal to start.
	callTimeout = 10 * time.Second
	minVersion  = 3 // FileChooser version that can choose folders
)

// ErrUnavailable is returned when the desktop has no usable folder chooser.
var ErrUnavailable = errors.New("no folder chooser is available on this desktop")

// ChooseFolders lets the user choose folders and returns their absolute paths, or nothing
// if the dialog was cancelled. Cancelling ctx closes the dialog.
func ChooseFolders(ctx context.Context, title string) ([]string, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrUnavailable, err)
	}
	defer conn.Close()
	desktop := conn.Object(busName, objectPath)

	var version dbus.Variant
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err = desktop.CallWithContext(callCtx, "org.freedesktop.DBus.Properties.Get", 0, chooser, "version").Store(&version)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrUnavailable, err)
	}
	if v, _ := version.Value().(uint32); v < minVersion {
		return nil, fmt.Errorf("%w (FileChooser portal version %d)", ErrUnavailable, v)
	}

	// Subscribe before the call: the path of the request is derived from the token.
	token := "plakar_desktop_" + rand.Text()
	sender := strings.ReplaceAll(strings.TrimPrefix(conn.Names()[0], ":"), ".", "_")
	path := dbus.ObjectPath(objectPath + "/request/" + sender + "/" + token)
	signals := make(chan *dbus.Signal, 4)
	conn.Signal(signals)
	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchObjectPath(path), dbus.WithMatchInterface(requestIfc)); err != nil {
		return nil, err
	}
	var handle dbus.ObjectPath
	err = desktop.CallWithContext(ctx, chooser+".OpenFile", 0, "", title, map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(token),
		"directory":    dbus.MakeVariant(true),
		"multiple":     dbus.MakeVariant(true),
	}).Store(&handle)
	if err != nil {
		return nil, fmt.Errorf("open the folder chooser: %w", err)
	}

	for {
		select {
		case <-ctx.Done():
			closeCtx, cancel := context.WithTimeout(context.Background(), callTimeout)
			defer cancel()
			conn.Object(busName, path).CallWithContext(closeCtx, requestIfc+".Close", 0)
			return nil, ctx.Err()
		case sig, ok := <-signals:
			if !ok {
				return nil, errors.New("connection to the desktop lost")
			}
			if sig.Path == path && sig.Name == requestIfc+".Response" {
				return parseResponse(sig.Body)
			}
		}
	}
}

func parseResponse(body []any) ([]string, error) {
	var (
		code    uint32
		results map[string]dbus.Variant
	)
	if err := dbus.Store(body, &code, &results); err != nil {
		return nil, fmt.Errorf("folder chooser: %w", err)
	}
	switch code {
	case 0:
	case 1: // cancelled by the user
		return nil, nil
	default:
		return nil, errors.New("the folder chooser was closed unexpectedly")
	}
	uris, _ := results["uris"].Value().([]string)
	var paths []string
	for _, s := range uris {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "file" || u.Path == "" {
			return nil, fmt.Errorf("%q is not a local folder", s)
		}
		paths = append(paths, u.Path)
	}
	return paths, nil
}

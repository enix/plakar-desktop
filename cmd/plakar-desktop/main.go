// Command plakar-desktop is a tray application that schedules plakar backups and reports
// their status.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"fyne.io/systray"

	"github.com/enix/plakar-desktop/internal/app"
	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/ipc"
	"github.com/enix/plakar-desktop/internal/plakarcli"
	"github.com/enix/plakar-desktop/internal/runner"
	"github.com/enix/plakar-desktop/internal/state"
	"github.com/enix/plakar-desktop/internal/status"
	"github.com/enix/plakar-desktop/internal/tray"
	"github.com/enix/plakar-desktop/internal/uimanager"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `Usage: plakar-desktop [global flags] <command> [flags]

Commands:
  run                  start the tray and the scheduler (default)
  status               show the status of the jobs
  backup-now [job]     back up a job (or all jobs) now
  configure            open the job configuration UI of the running instance
  reload               make the running instance reload its configuration
  install-autostart    start plakar-desktop automatically at session login
  version              print the version

Global flags:
`

type globals struct {
	configPath string
	stateDir   string
	socketPath string
	verbose    bool
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	var g globals
	fs := flag.NewFlagSet("plakar-desktop", flag.ContinueOnError)
	defConfig, _ := config.DefaultPath()
	defState, _ := state.DefaultDir()
	fs.StringVar(&g.configPath, "config", defConfig, "configuration file")
	fs.StringVar(&g.stateDir, "state-dir", defState, "directory for history and logs")
	fs.StringVar(&g.socketPath, "socket", ipc.SocketPath(), "control socket path")
	fs.BoolVar(&g.verbose, "v", false, "verbose logging")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 64
	}
	cmd, rest := "run", fs.Args()
	if len(rest) > 0 {
		cmd, rest = rest[0], rest[1:]
	}

	level := slog.LevelInfo
	if g.verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	var err error
	switch cmd {
	case "run":
		err = cmdRun(g, rest, log)
	case "status":
		err = cmdStatus(g, rest)
	case "backup-now":
		err = cmdBackupNow(g, rest, log)
	case "configure":
		err = cmdConfigure(g, rest)
	case "reload":
		err = ipc.RequestReload(g.socketPath)
	case "install-autostart":
		err = cmdInstallAutostart(g)
	case "version":
		fmt.Println("plakar-desktop", version)
	case "help", "-h", "--help":
		fs.Usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		fs.Usage()
		return 64
	}
	if err != nil {
		var ee exitError
		if errors.As(err, &ee) {
			return int(ee)
		}
		fmt.Fprintln(os.Stderr, "plakar-desktop:", err)
		return 1
	}
	return 0
}

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func cmdRun(g globals, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	noTray := fs.Bool("no-tray", false, "run without tray icon (scheduler and notifications only)")
	if err := fs.Parse(args); err != nil {
		return exitError(64)
	}

	quit := make(chan struct{}, 1)
	requestQuit := func() {
		select {
		case quit <- struct{}{}:
		default:
		}
	}
	a, err := app.New(app.Options{
		ConfigPath: g.configPath,
		StateDir:   g.stateDir,
		SocketPath: g.socketPath,
		Log:        log,
		OnQuit:     requestQuit,
	})
	if err != nil {
		return err
	}

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigs
		requestQuit()
	}()

	if *noTray {
		if err := a.Start(); err != nil {
			return err
		}
		log.Info("plakar-desktop started without tray", "config", g.configPath)
		<-quit
		log.Info("stopping")
		a.Stop()
		return nil
	}

	var startErr error
	onReady := func() {
		t := tray.New(a)
		a.AttachTray(t)
		t.Build()
		if err := a.Start(); err != nil {
			startErr = err
			systray.Quit()
			return
		}
		log.Info("plakar-desktop started", "config", g.configPath)
		go func() {
			<-quit
			systray.Quit()
		}()
	}
	onExit := func() {
		log.Info("stopping")
		if startErr == nil {
			a.Stop()
		}
	}
	systray.Run(onReady, onExit)
	return startErr
}

func cmdStatus(g globals, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return exitError(64)
	}
	sum, err := ipc.GetStatus(g.socketPath)
	if err != nil {
		return fmt.Errorf("plakar-desktop does not seem to be running (%v)", err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(sum)
	}
	printStatus(os.Stdout, sum)
	return nil
}

func cmdConfigure(g globals, args []string) error {
	fs := flag.NewFlagSet("configure", flag.ContinueOnError)
	printURL := fs.Bool("print-url", false, "print the address (valid once, for 5 minutes) instead of opening it")
	if err := fs.Parse(args); err != nil {
		return exitError(64)
	}
	u, err := ipc.ConfigureURL(g.socketPath)
	if err != nil {
		return fmt.Errorf("plakar-desktop does not seem to be running (%v)", err)
	}
	if *printURL {
		fmt.Println(u)
		return nil
	}
	return uimanager.OpenURL(u)
}

func printStatus(w io.Writer, sum *status.Summary) {
	state := sum.Level.String()
	if sum.Running {
		state += " (running)"
	}
	if sum.Paused {
		state += " (paused)"
	}
	fmt.Fprintf(w, "Overall: %s\n\n", state)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "JOB\tSTORE\tSTATUS\tLAST SUCCESS\tNEXT\tLAST MESSAGE")
	for _, j := range sum.Jobs {
		st := j.Level.String()
		if j.Disabled {
			st = "disabled"
		}
		if j.Running {
			st = "running"
		}
		msg := ""
		if j.LastRun != nil {
			msg = j.LastRun.Message
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", j.Name, j.Store, st,
			status.Ago(j.LastSuccess, sum.At), status.When(j.Next, sum.At), msg)
	}
	tw.Flush()
}

func cmdBackupNow(g globals, args []string, log *slog.Logger) error {
	job := ""
	if len(args) > 0 {
		job = args[0]
	}
	if ipc.Ping(g.socketPath) == nil {
		if err := ipc.RequestBackup(g.socketPath, job); err != nil {
			return err
		}
		fmt.Println("Backup requested to the running instance.")
		return nil
	}

	// One-shot mode: no running instance, run synchronously.
	cfg, err := config.Load(g.configPath)
	if err != nil {
		return err
	}
	st, err := state.Open(g.stateDir)
	if err != nil {
		return err
	}
	client := &plakarcli.Client{Binary: cfg.Plakar.Binary, ExtraArgs: cfg.Plakar.ExtraArgs}
	r := runner.New(client, st, nil, log)
	ran, failed := 0, 0
	for _, j := range cfg.Jobs {
		if job == "" && !j.IsEnabled() || job != "" && j.Name != job {
			continue
		}
		ran++
		res := r.RunNow(runner.Task{Job: j, Kind: state.KindBackup, Trigger: state.TriggerManual})
		fmt.Printf("%s: %s — %s", j.Name, res.Status, res.Message)
		if res.SnapshotID != "" {
			fmt.Printf(" (snapshot %s)", res.SnapshotID)
		}
		fmt.Printf("\n  log: %s\n", res.LogFile)
		if res.Status == state.StatusFailure {
			failed++
		}
	}
	if err := st.Clean(time.Now(), app.LogRetention(cfg.Logs)); err != nil {
		log.Warn("cleaning logs and history", "err", err)
	}
	if ran == 0 {
		if job != "" {
			return fmt.Errorf("unknown job %q", job)
		}
		return errors.New("no enabled job configured")
	}
	if failed > 0 {
		return exitError(1)
	}
	return nil
}

func cmdInstallAutostart(g globals) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "autostart", app.AppName+".desktop")
	execLine := quoteExec(exe)
	if def, _ := config.DefaultPath(); g.configPath != def {
		execLine += " -config " + quoteExec(g.configPath)
	}
	content := strings.Join([]string{
		"[Desktop Entry]",
		"Type=Application",
		"Name=plakar-desktop",
		"Comment=Scheduled plakar backups with tray status",
		"Exec=" + execLine + " run",
		"Icon=drive-harddisk",
		"Terminal=false",
		"X-GNOME-Autostart-enabled=true",
		"X-GNOME-Autostart-Delay=10",
		"",
	}, "\n")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	fmt.Println("Autostart entry written to", path)
	return nil
}

// quoteExec quotes an argument for a desktop entry Exec key.
func quoteExec(s string) string {
	if !strings.ContainsAny(s, " \t\"'\\$`") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`)
	return `"` + r.Replace(s) + `"`
}

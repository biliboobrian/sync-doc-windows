//go:build windows

// SyncDoc for Windows: a tray icon that keeps a local folder in sync with a SyncDoc server.
package main

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/lxn/walk"
	"golang.org/x/sys/windows"

	"syncdoc/windows/internal/engine"
	"syncdoc/windows/internal/icon"
)

var version = "dev"

type App struct {
	mw  *walk.MainWindow
	ni  *walk.NotifyIcon
	cfg *Config

	icons map[engine.StatusKind]*walk.Icon

	statusAct, pauseAct, webAct *walk.Action

	mu     sync.Mutex
	eng    *engine.Engine
	cancel context.CancelFunc
	done   chan struct{}

	lastErrNotice time.Time
}

func main() {
	if !singleInstance() {
		walk.MsgBox(nil, "SyncDoc", "SyncDoc est déjà lancé : son icône est dans la zone de notification, près de l'horloge.", walk.MsgBoxIconInformation)
		return
	}
	setupLog()
	background := len(os.Args) > 1 && os.Args[1] == "--background"

	a := &App{cfg: loadConfig()}
	if err := a.initUI(); err != nil {
		walk.MsgBox(nil, "SyncDoc", "Impossible de démarrer : "+err.Error(), walk.MsgBoxIconError)
		return
	}
	defer a.ni.Dispose()

	if a.cfg.complete() {
		a.startEngine()
	} else {
		a.setTray(engine.NeedLogin, "Configuration requise")
		if !background {
			a.mw.Synchronize(a.showSettings)
		}
	}
	a.mw.Run()
	a.stopEngine()
}

func singleInstance() bool {
	name, _ := windows.UTF16PtrFromString("Local\\SyncDocTray")
	_, err := windows.CreateMutex(nil, false, name)
	return !errors.Is(err, windows.ERROR_ALREADY_EXISTS)
}

func setupLog() {
	_ = os.MkdirAll(appDir(), 0o700)
	if fi, err := os.Stat(logFile()); err == nil && fi.Size() > 2<<20 {
		_ = os.Rename(logFile(), logFile()+".old")
	}
	f, err := os.OpenFile(logFile(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.SetOutput(io.Discard)
		return
	}
	log.SetOutput(f)
	log.Printf("SyncDoc %s started", version)
}

// ---------- tray ----------

func (a *App) initUI() error {
	var err error
	if a.mw, err = walk.NewMainWindow(); err != nil {
		return err
	}
	a.icons = map[engine.StatusKind]*walk.Icon{}
	badge := func(c color.RGBA) *color.RGBA { return &c }
	for k, img := range map[engine.StatusKind]struct {
		c     color.RGBA
		badge *color.RGBA
	}{
		engine.Idle:      {icon.Blue, nil},
		engine.Syncing:   {icon.Blue, badge(icon.Green)},
		engine.Paused:    {icon.Gray, nil},
		engine.Offline:   {icon.Gray, badge(icon.Orange)},
		engine.Failed:    {icon.Blue, badge(icon.Red)},
		engine.NeedLogin: {icon.Gray, badge(icon.Red)},
	} {
		ic, err := walk.NewIconFromImageForDPI(icon.Draw(32, img.c, img.badge), 96)
		if err != nil {
			return err
		}
		a.icons[k] = ic
	}

	if a.ni, err = walk.NewNotifyIcon(a.mw); err != nil {
		return err
	}
	a.ni.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton {
			a.openFolder()
		}
	})

	menu := a.ni.ContextMenu().Actions()
	add := func(text string, fn func()) *walk.Action {
		act := walk.NewAction()
		_ = act.SetText(text)
		if fn != nil {
			act.Triggered().Attach(fn)
		}
		_ = menu.Add(act)
		return act
	}
	sep := func() { _ = menu.Add(walk.NewSeparatorAction()) }

	a.statusAct = add("…", nil)
	_ = a.statusAct.SetEnabled(false)
	sep()
	_ = add("Ouvrir le dossier SyncDoc", a.openFolder).SetDefault(true)
	a.webAct = add("Ouvrir dans le navigateur", func() { shellOpen(a.cfg.Server) })
	sep()
	add("Synchroniser maintenant", func() {
		if e := a.engine(); e != nil {
			e.Trigger()
		}
	})
	a.pauseAct = add("Mettre en pause", a.togglePause)
	_ = a.pauseAct.SetCheckable(true)
	_ = a.pauseAct.SetChecked(a.cfg.Paused)
	sep()
	add("Paramètres…", a.showSettings)
	add("Afficher le journal", func() { shellOpen(logFile()) })
	sep()
	add("Quitter", func() { walk.App().Exit(0) })

	a.setTray(engine.Idle, "Démarrage…")
	return a.ni.SetVisible(true)
}

func (a *App) setTray(k engine.StatusKind, text string) {
	if ic := a.icons[k]; ic != nil {
		_ = a.ni.SetIcon(ic)
	}
	tip := "SyncDoc — " + text
	if r := []rune(tip); len(r) > 120 {
		tip = string(r[:119]) + "…"
	}
	_ = a.ni.SetToolTip(tip)
	_ = a.statusAct.SetText(text)
	_ = a.webAct.SetEnabled(a.cfg.Server != "")
}

func (a *App) onStatus(s engine.Status) {
	a.mw.Synchronize(func() {
		text := s.Text
		if s.Kind == engine.Idle && !s.LastSync.IsZero() {
			text = "À jour (" + s.LastSync.Format("15:04") + ")"
		}
		a.setTray(s.Kind, text)
		switch s.Kind {
		case engine.NeedLogin:
			_ = a.ni.ShowWarning("SyncDoc", "La connexion au serveur a expiré. Ouvrez les paramètres pour vous reconnecter.")
		case engine.Failed:
			if time.Since(a.lastErrNotice) > 30*time.Minute {
				a.lastErrNotice = time.Now()
				_ = a.ni.ShowWarning("SyncDoc", s.Text)
			}
		}
	})
}

func (a *App) onConflict(p string) {
	a.mw.Synchronize(func() {
		_ = a.ni.ShowInfo("Conflit de modification",
			"Le fichier a été modifié ici et ailleurs. Votre version a été conservée sous :\n"+baseName(p))
	})
}

func (a *App) onRootChanged(root string) {
	a.mw.Synchronize(func() {
		_ = a.ni.ShowInfo("Dossier du serveur modifié",
			"Votre compte synchronise maintenant le dossier « "+root+" ». Vos fichiers locaux y sont fusionnés.")
	})
}

func baseName(p string) string {
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// ---------- engine lifecycle ----------

func (a *App) engine() *engine.Engine {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.eng
}

func (a *App) startEngine() {
	a.stopEngine()
	if err := os.MkdirAll(a.cfg.Folder, 0o755); err != nil {
		a.setTray(engine.Failed, "Dossier inaccessible : "+err.Error())
		return
	}
	host, _ := os.Hostname()
	e := engine.New(engine.Options{
		Server:        a.cfg.Server,
		Token:         a.cfg.Token,
		Root:          a.cfg.Folder,
		StateFile:     stateFile(),
		Device:        host,
		OnStatus:      a.onStatus,
		OnConflict:    a.onConflict,
		OnRootChanged: a.onRootChanged,
		Logf:          log.Printf,
	})
	e.SetPaused(a.cfg.Paused)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.mu.Lock()
	a.eng, a.cancel, a.done = e, cancel, done
	a.mu.Unlock()
	go func() {
		defer close(done)
		e.Run(ctx)
	}()
}

func (a *App) stopEngine() {
	a.mu.Lock()
	cancel, done := a.cancel, a.done
	a.eng, a.cancel, a.done = nil, nil, nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

func (a *App) togglePause() {
	a.cfg.Paused = !a.cfg.Paused
	_ = a.pauseAct.SetChecked(a.cfg.Paused)
	_ = a.cfg.save()
	if e := a.engine(); e != nil {
		e.SetPaused(a.cfg.Paused)
	}
}

func (a *App) openFolder() {
	_ = os.MkdirAll(a.cfg.Folder, 0o755)
	shellOpen(a.cfg.Folder)
}

func shellOpen(target string) {
	if target == "" {
		return
	}
	verb, _ := windows.UTF16PtrFromString("open")
	file, _ := windows.UTF16PtrFromString(target)
	if err := windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL); err != nil {
		log.Printf("open %s: %v", target, err)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	var ae *engine.APIError
	if errors.As(err, &ae) {
		return ae.Msg
	}
	s := err.Error()
	if strings.Contains(s, "connectex") || strings.Contains(s, "no such host") || strings.Contains(s, "dial tcp") {
		return "serveur injoignable, vérifiez l'adresse"
	}
	return fmt.Sprint(s)
}

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/godbus/dbus/v5"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
)

// desktopEntry is how the desktop starts Finestra.
func desktopEntry(exe, args, icon string) []byte {
	return fmt.Appendf(nil, "[Desktop Entry]\nType=Application\nName=Finestra\nComment=Usa questo PC dal PC principale\nExec=\"%s\"%s\nIcon=%s\nCategories=Utility;\nX-GNOME-Autostart-enabled=true\n", exe, args, icon)
}

func autostartFile() string {
	d, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "autostart", "finestra.desktop")
}

func autostartEnabled() bool {
	_, err := os.Stat(autostartFile())
	return err == nil
}

func setAutostart(on bool) error {
	p := autostartFile()
	if !on {
		return os.Remove(p)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	os.MkdirAll(filepath.Dir(p), 0o755)
	return os.WriteFile(p, desktopEntry(exe, " --background", iconFile()), 0o644)
}

func iconFile() string { return filepath.Join(configDir(), "finestra.png") }

// addToMenu puts Finestra among the applications: a downloaded file would
// have to be looked for each time.
func addToMenu() {
	exe, err := os.Executable()
	home, herr := os.UserHomeDir()
	if err != nil || herr != nil || version == "dev" {
		return
	}
	os.WriteFile(iconFile(), iconPNG(128, false), 0o644)
	dir := filepath.Join(home, ".local", "share", "applications")
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "finestra.desktop"), desktopEntry(exe, "", iconFile()), 0o644); err != nil {
		logf("menu delle applicazioni: %v", err)
	}
}

// ---------- window ----------

var (
	shellURL string
	shellOn  atomic.Bool // the program is running, not a test
)

func runShell(app *App, url string, show bool) {
	shellURL = url
	shellOn.Store(true)
	addToMenu()
	startTray(app)
	if show {
		openWindow(url)
	}
	select {}
}

func showExisting(token string) {
	openWindow(fmt.Sprintf("http://127.0.0.1:%d/?t=%s", uiPort(), token))
}

func showWindow() { openWindow(shellURL) }

func quitApp(app *App) {
	app.shutdown()
	exit()
}

// openWindow shows the page as an app window when Chrome or a relative is
// installed, otherwise in the default browser.
func openWindow(url string) {
	run := func(name string, args ...string) bool {
		cmd := exec.Command(name, args...)
		if cmd.Start() != nil {
			return false
		}
		go cmd.Wait()
		return true
	}
	for _, b := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "brave-browser", "microsoft-edge"} {
		if p, err := exec.LookPath(b); err == nil && run(p, "--app="+url, "--window-size=1000,760") {
			return
		}
	}
	if !run("xdg-open", url) {
		logf("nessun browser: apri %s", url)
	}
}

func showViewer(bool) {} // Linux computers are only controlled, for now

// ---------- desktop services ----------

func notify(title, text string) {
	logf("avviso: %s: %s", title, text)
	if !shellOn.Load() {
		return
	}
	go func() {
		conn, err := dbus.SessionBus()
		if err != nil {
			return
		}
		conn.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications").Call(
			"org.freedesktop.Notifications.Notify", 0, "Finestra", uint32(0), iconFile(), title, text, []string{}, map[string]dbus.Variant{}, int32(-1))
	}()
}

var controlled struct {
	sync.Mutex
	told  bool   // the first time a notification explains the border
	awake uint32 // cookie of the screen saver
}

// showControlled tells whoever sits here that name is using this computer: a
// colored border along the top of the screen. (The screen is captured whole,
// so the main computer sees it too: hence no text over it.)
func showControlled(name string) {
	c := xIfOpen()
	if c == nil || !shellOn.Load() {
		return
	}
	go func() {
		controlled.Lock()
		defer controlled.Unlock()
		c.setBorder(name != "")
		keepAwake(name != "")
		if name != "" && !controlled.told {
			controlled.told = true
			notify(name+" sta usando questo PC", "Finché lo usa c'è una riga colorata in cima allo schermo. Per riprenderlo muovi il mouse.")
		}
	}()
}

const borderHeight = 4

func (c *xConn) setBorder(on bool) {
	if !on {
		if c.border != 0 {
			xproto.DestroyWindow(c.Conn, c.border)
			c.border = 0
		}
		return
	}
	if c.border != 0 {
		return
	}
	id, err := xproto.NewWindowId(c.Conn)
	if err != nil {
		return
	}
	v := c.view.Load()
	xproto.CreateWindow(c.Conn, 0, id, c.root, int16(v.x), int16(v.y), uint16(v.w), borderHeight, 0, xproto.WindowClassInputOutput, 0,
		xproto.CwBackPixel|xproto.CwOverrideRedirect, []uint32{0x12a5b5, 1})
	// Clicks go through it.
	if region, err := xfixes.NewRegionId(c.Conn); err == nil {
		xfixes.CreateRegion(c.Conn, region, nil)
		xfixes.SetWindowShapeRegion(c.Conn, id, 2, 0, 0, region) // input
		xfixes.DestroyRegion(c.Conn, region)
	}
	xproto.MapWindow(c.Conn, id)
	xproto.ConfigureWindow(c.Conn, id, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
	c.border = id
}

// keepAwake stops the screen from turning off while it is watched.
func keepAwake(on bool) {
	conn, err := dbus.SessionBus()
	if err != nil {
		return
	}
	saver := conn.Object("org.freedesktop.ScreenSaver", "/org/freedesktop/ScreenSaver")
	const iface = "org.freedesktop.ScreenSaver."
	if controlled.awake != 0 {
		saver.Call(iface+"UnInhibit", 0, controlled.awake)
		controlled.awake = 0
	}
	if on {
		saver.Call(iface+"Inhibit", 0, "Finestra", "Schermo in uso dal PC principale").Store(&controlled.awake)
	}
}

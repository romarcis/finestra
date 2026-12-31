// Finestra shows the other computers on this one's monitor. Move the pointer
// past the edge of the screen and the computer next to it opens full screen,
// used with this computer's mouse and keyboard.
package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

func itoa(n int) string { return strconv.Itoa(n) }

func logf(format string, args ...any) { log.Printf(format, args...) }

// uiPort is where the window's page is served, to this computer only.
func uiPort() int {
	if p, err := strconv.Atoi(os.Getenv("FINESTRA_UI_PORT")); err == nil {
		return p
	}
	return 24811
}

func logFile() string { return filepath.Join(configDir(), "finestra.log") }

func setupLog() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	os.MkdirAll(configDir(), 0o700)
	f, err := os.OpenFile(logFile(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	if runtime.GOOS == "windows" {
		log.SetOutput(f) // a window program has no console
	} else {
		log.SetOutput(io.MultiWriter(f, os.Stderr))
	}
}

func main() {
	background, afterUpdate := false, false
	for _, a := range os.Args[1:] {
		switch a {
		case "--background", "-b":
			background = true
		case "--after-update":
			afterUpdate = true
		case "--version", "-v":
			fmt.Println("Finestra", version)
			return
		}
	}
	app := newApp()
	url := fmt.Sprintf("http://127.0.0.1:%d/?t=%s", uiPort(), app.cfg.UIToken)
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", uiPort()))
	// After an update the old Finestra is still closing: wait for it.
	for i := 0; err != nil && afterUpdate && i < 50; i++ {
		time.Sleep(200 * time.Millisecond)
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", uiPort()))
	}
	if err != nil {
		showExisting(app.cfg.UIToken) // already running: just show its window
		return
	}
	// Only now: a second Finestra started by mistake must not wipe the log
	// of the one already running.
	setupLog()
	logf("Finestra %s (%s/%s)", version, runtime.GOOS, runtime.GOARCH)
	cleanupUpdate()
	go app.watchPonte()
	go watchUpdates()
	go serveUI(ln, app)
	app.start()
	runShell(app, url, !background)
}

//go:build !windows

package main

// Zorin and the other Linux systems come later: for now this build only runs
// the tests and the page, for development.

var errUnsupported = &setupError{
	msg:  "Questo sistema operativo non è ancora supportato",
	help: "Per ora Finestra funziona su Windows. Zorin OS è la prossima tappa.",
}

type noCapture struct{}

func newCapture() inputCapture                  { return noCapture{} }
func (noCapture) Start(chan<- inputEvent) error { return errUnsupported }
func (noCapture) Stop()                         {}
func (noCapture) Bounds() rect                  { return rect{0, 0, 1, 1} }
func (noCapture) View() rect                    { return rect{0, 0, 1, 1} }
func (noCapture) SetGrab(bool)                  {}
func (noCapture) Warp(int, int)                 {}

type noInjector struct{}

func newInjector() inputInjector           { return noInjector{} }
func (noInjector) MouseAbs(uint16, uint16) {}
func (noInjector) Button(uint8, bool)      {}
func (noInjector) Wheel(uint8, int)        {}
func (noInjector) Key(uint16, uint8)       {}
func (noInjector) Refused() string         { return "" }

func screenSize() (int, int) { return 1920, 1080 }

func cursorName() string { return "default" }

func videoThread() func() { return func() {} }

func encoderFailed(videoEncoder) {}

var (
	openScreen  = func() (screenGrabber, error) { return nil, errUnsupported }
	openEncoder = func(w, h, bps int) (videoEncoder, error) { return nil, errUnsupported }
)

func autostartEnabled() bool { return false }

func setAutostart(bool) error { return errUnsupported }

func showViewer(bool) {}

func showControlled(string) {}

func notify(title, text string) { logf("avviso: %s: %s", title, text) }

func showWindow() {}

func quitApp(app *App) {
	app.shutdown()
	exit()
}

func showExisting(string) { logf("Finestra è già aperta") }

func runShell(_ *App, url string, _ bool) {
	logf("pagina: %s", url)
	select {}
}

var reopenFast = func() (screenGrabber, error) { return nil, errUnsupported }

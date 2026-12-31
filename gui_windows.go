package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"
)

// On Windows Finestra has its own window (the page is shown through the
// WebView2 component built into Windows, not in a browser), an icon in the
// notification area, where it keeps running when the window is closed, and on
// the main computer the viewer: a borderless window over the whole monitor,
// hidden until the pointer goes to another computer.

var (
	pRegisterClassEx    = user32.NewProc("RegisterClassExW")
	pCreateWindowEx     = user32.NewProc("CreateWindowExW")
	pDefWindowProc      = user32.NewProc("DefWindowProcW")
	pDestroyWindow      = user32.NewProc("DestroyWindow")
	pShowWindow         = user32.NewProc("ShowWindow")
	pSetForegroundWin   = user32.NewProc("SetForegroundWindow")
	pTranslateMessage   = user32.NewProc("TranslateMessage")
	pDispatchMessage    = user32.NewProc("DispatchMessageW")
	pPostMessage        = user32.NewProc("PostMessageW")
	pSendMessage        = user32.NewProc("SendMessageW")
	pPostQuitMessage    = user32.NewProc("PostQuitMessage")
	pLoadCursor         = user32.NewProc("LoadCursorW")
	pCreateIconFromRes  = user32.NewProc("CreateIconFromResourceEx")
	pRegisterWindowMsg  = user32.NewProc("RegisterWindowMessageW")
	pCreatePopupMenu    = user32.NewProc("CreatePopupMenu")
	pAppendMenu         = user32.NewProc("AppendMenuW")
	pSetMenuDefaultItem = user32.NewProc("SetMenuDefaultItem")
	pTrackPopupMenu     = user32.NewProc("TrackPopupMenu")
	pDestroyMenu        = user32.NewProc("DestroyMenu")
	pGetCursorPos       = user32.NewProc("GetCursorPos")
	pSetTimer           = user32.NewProc("SetTimer")
	pGetDpiForSystem    = user32.NewProc("GetDpiForSystem")
	pMessageBox         = user32.NewProc("MessageBoxW")
	pIsIconic           = user32.NewProc("IsIconic")
	shell32             = syscall.NewLazyDLL("shell32.dll")
	pShellNotifyIcon    = shell32.NewProc("Shell_NotifyIconW")
)

const (
	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmActivate      = 0x0006
	wmClose         = 0x0010
	wmGetMinMaxInfo = 0x0024
	wmTimer         = 0x0113
	wmNull          = 0x0000
	wmApp           = 0x8000
	wmTrayIcon      = wmApp + 11
	wmShowMain      = wmApp + 12
	wmExitApp       = wmApp + 13
	wmViewer        = wmApp + 14
	wmBanner        = wmApp + 16
	wmNotify        = wmApp + 15
	wmSetIcon       = 0x0080
	wmLButtonUpMsg  = 0x0202
	wmRButtonUpMsg  = 0x0205
	wmContextMenu   = 0x007B

	wsOverlappedWindow = 0x00CF0000
	cwUseDefault       = 0x80000000
	swHide             = 0
	swShow             = 5
	swRestore          = 9

	nimAdd     = 0
	nimModify  = 1
	nimDelete  = 2
	nifMessage = 0x01
	nifIcon    = 0x02
	nifTip     = 0x04
	nifInfo    = 0x10
	niifUser   = 0x04
	niifLarge  = 0x20

	menuOpen  = 1
	menuQuit  = 2
	menuPause = 3
)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
	private uint32
}

type notifyIconData struct {
	size        uint32
	hwnd        uintptr
	id          uint32
	flags       uint32
	callbackMsg uint32
	icon        uintptr
	tip         [128]uint16
	state       uint32
	stateMask   uint32
	info        [256]uint16
	version     uint32
	infoTitle   [64]uint16
	infoFlags   uint32
	guid        [16]byte
	balloonIcon uintptr
}

var gui struct {
	mu        sync.Mutex
	app       *App
	url       string
	inst      uintptr
	trayHwnd  uintptr
	mainHwnd  uintptr
	web       *edge.Chromium
	nid       notifyIconData
	iconBig   uintptr
	iconSmall uintptr
	iconNote  uintptr // large one, for notifications
	tip       string
	reAdd     uint32 // "TaskbarCreated": Explorer restarted
	paused    bool   // as drawn in the icon

	viewHwnd   uintptr
	viewWeb    *edge.Chromium
	bannerHwnd uintptr
	banner     string // who controls this client, "" for nobody
	dpi        int
	notes      []note // notifications waiting to be shown (notify)
	ready      bool   // the tray window exists
}

type note struct{ title, text string }

func wstr(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

func copyUTF16(dst []uint16, s string) {
	u, _ := syscall.UTF16FromString(s)
	if len(u) > len(dst) {
		u = u[:len(dst)-1]
		u = append(u, 0)
	}
	copy(dst, u)
}

// loadIcon builds the icon from the embedded PNG closest to size pixels.
func loadIcon(size int) uintptr {
	b := iconPNG(size, gui.paused)
	h, _, _ := pCreateIconFromRes.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 1, 0x00030000, uintptr(size), uintptr(size), 0)
	return h
}

func scale(v int) int { return v * gui.dpi / 96 }

// runShell shows the window (unless starting in the background) and the
// notification area icon. It returns when Finestra quits.
func runShell(app *App, url string, show bool) {
	runtime.LockOSThread()
	gui.app, gui.url, gui.dpi = app, url, 96
	if pGetDpiForSystem.Find() == nil {
		if d, _, _ := pGetDpiForSystem.Call(); d != 0 {
			gui.dpi = int(d)
		}
	}
	gui.inst, _, _ = pGetModuleHandle.Call(0)
	gui.iconBig = loadIcon(metric(11))   // SM_CXICON
	gui.iconSmall = loadIcon(metric(49)) // SM_CXSMICON
	gui.iconNote = loadIcon(64)
	cursor, _, _ := pLoadCursor.Call(0, 32512)

	for _, c := range []struct {
		name string
		proc uintptr
	}{{"FinestraTray", syscall.NewCallback(trayProc)}, {"FinestraMain", syscall.NewCallback(mainProc)}, {"FinestraView", syscall.NewCallback(viewProc)}} {
		wc := wndClassEx{
			wndProc: c.proc, instance: gui.inst, icon: gui.iconBig, iconSm: gui.iconSmall,
			cursor: cursor, background: 5 + 1, className: wstr(c.name),
		}
		wc.size = uint32(unsafe.Sizeof(wc))
		pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))
	}
	gui.trayHwnd, _, _ = pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(wstr("FinestraTray"))), uintptr(unsafe.Pointer(wstr("Finestra"))),
		0, 0, 0, 0, 0, 0, 0, gui.inst, 0)
	gui.reAdd = registerMsg("TaskbarCreated")
	addTrayIcon()
	pSetTimer.Call(gui.trayHwnd, 1, 1000, 0)
	// What was notified before the window existed (a computer connecting
	// as Finestra starts) is shown now.
	gui.mu.Lock()
	gui.ready = true
	queued := len(gui.notes) > 0
	gui.mu.Unlock()
	if queued {
		pPostMessage.Call(gui.trayHwnd, wmNotify, 0, 0)
	}
	if app.role() == roleMain {
		openViewer() // warm, so the first switch is immediate
	}
	if show {
		showMain()
	}

	var m winMsg
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if r == 0 || int32(r) == -1 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func registerMsg(name string) uint32 {
	r, _, _ := pRegisterWindowMsg.Call(uintptr(unsafe.Pointer(wstr(name))))
	return uint32(r)
}

func addTrayIcon() {
	gui.nid = notifyIconData{hwnd: gui.trayHwnd, id: 1, flags: nifMessage | nifIcon | nifTip, callbackMsg: wmTrayIcon, icon: gui.iconSmall}
	gui.nid.size = uint32(unsafe.Sizeof(gui.nid))
	copyUTF16(gui.nid.tip[:], "Finestra")
	pShellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&gui.nid)))
}

func removeTrayIcon() {
	gui.mu.Lock()
	defer gui.mu.Unlock()
	if gui.nid.hwnd != 0 {
		pShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&gui.nid)))
		gui.nid.hwnd = 0
	}
}

func updateTrayTip() {
	tip := trayTip(gui.app.status())
	if tip == gui.tip || gui.nid.hwnd == 0 {
		return
	}
	gui.tip = tip
	gui.nid.flags = nifTip
	copyUTF16(gui.nid.tip[:], tip)
	pShellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&gui.nid)))
}

func trayBalloon(title, text string) {
	gui.nid.flags = nifInfo
	gui.nid.infoFlags = niifUser | niifLarge
	gui.nid.balloonIcon = gui.iconNote
	copyUTF16(gui.nid.infoTitle[:], title)
	copyUTF16(gui.nid.info[:], text)
	pShellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&gui.nid)))
}

func trayMenu() {
	h, _, _ := pCreatePopupMenu.Call()
	pAppendMenu.Call(h, 0, menuOpen, uintptr(unsafe.Pointer(wstr("Apri Finestra"))))
	paused := gui.app.isPaused()
	pAppendMenu.Call(h, 0, menuPause, uintptr(unsafe.Pointer(wstr(map[bool]string{false: "Metti in pausa", true: "Riprendi"}[paused]))))
	pAppendMenu.Call(h, 0x800, 0, 0) // separator
	pAppendMenu.Call(h, 0, menuQuit, uintptr(unsafe.Pointer(wstr("Esci da Finestra"))))
	pSetMenuDefaultItem.Call(h, menuOpen, 0)
	var pt point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pSetForegroundWin.Call(gui.trayHwnd)
	cmd, _, _ := pTrackPopupMenu.Call(h, 0x0100|0x0080|0x0002, uintptr(pt.x), uintptr(pt.y), 0, gui.trayHwnd, 0)
	pPostMessage.Call(gui.trayHwnd, wmNull, 0, 0)
	pDestroyMenu.Call(h)
	switch cmd {
	case menuOpen:
		showMain()
	case menuQuit:
		exitApp()
	case menuPause:
		// Stopping waits for the connections: not on the window's thread.
		go func() {
			if paused {
				gui.app.start()
			} else {
				gui.app.pause()
			}
			pPostMessage.Call(gui.trayHwnd, wmTimer, 0, 0)
		}()
	}
}

func trayProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch {
	case msg == wmTrayIcon:
		switch lp & 0xFFFF {
		case wmLButtonUpMsg:
			showMain()
		case wmRButtonUpMsg, wmContextMenu:
			trayMenu()
		}
		return 0
	case msg == wmShowMain:
		showMain()
		return 0
	case msg == wmExitApp:
		exitApp()
		return 0
	case msg == wmViewer:
		setViewer(wp != 0)
		return 0
	case msg == wmBanner:
		setBanner()
		return 0
	case msg == wmNotify:
		gui.mu.Lock()
		notes := gui.notes
		gui.notes = nil
		gui.mu.Unlock()
		if len(notes) > 0 {
			title, text := notes[0].title, notes[0].text
			for _, n := range notes[1:] { // one balloon for the ones that came together
				title += ", " + strings.TrimPrefix(n.title, "Collegato a ")
			}
			if len(notes) > 1 {
				text = "Apri Finestra per scegliere la loro posizione."
			}
			trayBalloon(title, text)
		}
		return 0
	case msg == wmTimer:
		updateTrayTip()
		if p := gui.app.isPaused(); p != gui.paused {
			gui.paused = p
			reloadIcons()
		}
		if gui.viewHwnd == 0 && gui.app.role() == roleMain {
			openViewer() // just chosen as main computer
		}
		return 0
	case gui.reAdd != 0 && uint32(msg) == gui.reAdd:
		addTrayIcon()
		gui.tip = ""
		return 0
	}
	r, _, _ := pDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

// showMain opens the window, creating it (and the page inside it) if it was
// closed. Closing destroys it, so a hidden Finestra uses little memory.
func showMain() {
	if gui.mainHwnd != 0 {
		if r, _, _ := pIsIconic.Call(gui.mainHwnd); r != 0 {
			pShowWindow.Call(gui.mainHwnd, swRestore)
		}
		pShowWindow.Call(gui.mainHwnd, swShow)
		pSetForegroundWin.Call(gui.mainHwnd)
		return
	}
	w, h := scale(1000), scale(760)
	x, y, sw, sh := metric(76), metric(77), metric(78), metric(79)
	if pw, ph := metric(0), metric(1); pw > 0 { // center on the primary screen
		x, y, sw, sh = 0, 0, pw, ph
	}
	hwnd, _, _ := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(wstr("FinestraMain"))), uintptr(unsafe.Pointer(wstr("Finestra"))),
		wsOverlappedWindow, uintptr(x+(sw-w)/2), uintptr(y+(sh-h)/2), uintptr(w), uintptr(h), 0, 0, gui.inst, 0)
	gui.mainHwnd = hwnd
	setWindowIcons()
	pShowWindow.Call(hwnd, swShow)
	pSetForegroundWin.Call(hwnd)

	web := edge.NewChromium()
	web.DataPath = filepath.Join(configDir(), "WebView2")
	if !web.Embed(hwnd) {
		pDestroyWindow.Call(hwnd)
		gui.mainHwnd = 0
		pMessageBox.Call(0, uintptr(unsafe.Pointer(wstr("Finestra usa il componente Microsoft WebView2, che su questo computer manca.\n\nScaricalo da https://go.microsoft.com/fwlink/p/?LinkId=2124703 e riapri Finestra."))),
			uintptr(unsafe.Pointer(wstr("Finestra"))), 0x40)
		return
	}
	if st, err := web.GetSettings(); err == nil {
		st.PutAreDefaultContextMenusEnabled(false)
		st.PutAreDevToolsEnabled(false)
		st.PutIsStatusBarEnabled(false)
		st.PutIsZoomControlEnabled(false)
	}
	gui.web = web
	web.Resize()
	web.Navigate(gui.url)
}

func closeMain() {
	if gui.web != nil {
		gui.web = nil // destroying the window releases the page too
	}
	if gui.mainHwnd != 0 {
		pDestroyWindow.Call(gui.mainHwnd)
		gui.mainHwnd = 0
	}
	gui.app.mu.Lock()
	first := !gui.app.cfg.TrayHintShown
	gui.app.cfg.TrayHintShown = true
	gui.app.cfg.save()
	gui.app.mu.Unlock()
	if first {
		trayBalloon("Finestra è ancora attiva", "La trovi qui, nell'area di notifica. Clicca sull'icona per riaprirla.")
	}
}

func mainProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch msg {
	case wmSize:
		if gui.web != nil {
			gui.web.Resize()
		}
	case wmMove:
		if gui.web != nil {
			gui.web.NotifyParentWindowPositionChanged()
		}
	case wmActivate:
		if wp&0xFFFF != 0 && gui.web != nil {
			gui.web.Focus()
		}
	case wmGetMinMaxInfo:
		mmi := (*[5]point)(unsafe.Pointer(lp))
		mmi[3] = point{int32(scale(760)), int32(scale(600))}
		return 0
	case wmClose:
		closeMain()
		return 0
	}
	r, _, _ := pDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

func quitApp(*App) { quitShell() }

func exitApp() {
	removeTrayIcon()
	gui.app.shutdown()
	os.Exit(0)
}

// quitShell is called when Finestra is closed from its page.
func quitShell() {
	pPostMessage.Call(gui.trayHwnd, wmExitApp, 0, 0)
}

// showExisting asks the Finestra that is already running to show its window.
func showExisting(token string) {
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/api/show", uiPort()), nil)
	req.Header.Set("X-Finestra-Token", token)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
}

func showWindow() { pPostMessage.Call(gui.trayHwnd, wmShowMain, 0, 0) }

func reloadIcons() {
	gui.iconBig = loadIcon(metric(11))
	gui.iconSmall = loadIcon(metric(49))
	gui.iconNote = loadIcon(64)
	if gui.nid.hwnd != 0 {
		gui.nid.flags = nifIcon
		gui.nid.icon = gui.iconSmall
		pShellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&gui.nid)))
	}
	setWindowIcons()
}

func setWindowIcons() {
	if gui.mainHwnd != 0 {
		pSendMessage.Call(gui.mainHwnd, wmSetIcon, 1, gui.iconBig)
		pSendMessage.Call(gui.mainHwnd, wmSetIcon, 0, gui.iconSmall)
	}
}

// notify shows a notification next to the clock.
func notify(title, text string) {
	gui.mu.Lock()
	gui.notes = append(gui.notes, note{title, text})
	ready := gui.ready
	gui.mu.Unlock()
	if ready {
		pPostMessage.Call(gui.trayHwnd, wmNotify, 0, 0)
	}
}

// ---------- viewer ----------

const (
	wsPopup        = 0x80000000
	wsExTopmost    = 0x00000008
	wsExTransp     = 0x00000020
	wsExToolWindow = 0x00000080
	wsExLayered    = 0x00080000
	wsExNoActivate = 0x08000000
	swpNoActivate  = 0x0010
	swpShow        = 0x0040
	swpHide        = 0x0080
	swpNoMoveSize  = 0x0003
	hwndTopmost    = ^uintptr(0)
)

var (
	pSetWindowPos       = user32.NewProc("SetWindowPos")
	pSetLayeredAttr     = user32.NewProc("SetLayeredWindowAttributes")
	pSetDisplayAffinity = user32.NewProc("SetWindowDisplayAffinity")
	pSetWindowText      = user32.NewProc("SetWindowTextW")
	pCreateFont         = gdi32.NewProc("CreateFontW")
	pSetExecState       = kernel32.NewProc("SetThreadExecutionState")
)

// openViewer creates the viewer, hidden, with its page loaded: the video
// connections are ready before they are needed.
func openViewer() {
	// Never activated: the program in use here keeps the focus, and finds it
	// again when the pointer comes back.
	gui.viewHwnd, _, _ = pCreateWindowEx.Call(wsExTopmost|wsExToolWindow|wsExNoActivate,
		uintptr(unsafe.Pointer(wstr("FinestraView"))), uintptr(unsafe.Pointer(wstr("Finestra – schermo remoto"))),
		wsPopup, 0, 0, uintptr(metric(smCXScreen)), uintptr(metric(smCYScreen)), 0, 0, gui.inst, 0)
	if gui.viewHwnd == 0 {
		return
	}
	// A hidden window must keep its connections going.
	os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS",
		"--disable-features=CalculateNativeWinOcclusion --disable-background-timer-throttling --disable-renderer-backgrounding --autoplay-policy=no-user-gesture-required")
	defer os.Unsetenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS")
	web := edge.NewChromium()
	web.DataPath = filepath.Join(configDir(), "WebView2-schermo")
	if !web.Embed(gui.viewHwnd) {
		logf("visualizzatore non disponibile: manca WebView2")
		return
	}
	if st, err := web.GetSettings(); err == nil {
		st.PutAreDefaultContextMenusEnabled(false)
		st.PutAreDevToolsEnabled(false)
		st.PutIsStatusBarEnabled(false)
		st.PutIsZoomControlEnabled(false)
	}
	gui.viewWeb = web
	web.Resize()
	web.Navigate(strings.Replace(gui.url, "/?t=", "/view?t=", 1))
}

func setViewer(on bool) {
	if gui.viewHwnd == 0 {
		return
	}
	if !on {
		if gui.viewWeb != nil {
			gui.viewWeb.Hide()
		}
		pSetWindowPos.Call(gui.viewHwnd, 0, 0, 0, 0, 0, swpHide|swpNoActivate|swpNoMoveSize)
		return
	}
	pSetWindowPos.Call(gui.viewHwnd, hwndTopmost, 0, 0, uintptr(metric(smCXScreen)), uintptr(metric(smCYScreen)), swpShow|swpNoActivate)
	// The page was loaded in a hidden window: it draws nothing until told that
	// it is on screen.
	if gui.viewWeb != nil {
		gui.viewWeb.Resize()
		gui.viewWeb.Show()
	}
}

func viewProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch msg {
	case wmSize:
		if gui.viewWeb != nil {
			gui.viewWeb.Resize()
		}
	case wmClose:
		return 0
	}
	r, _, _ := pDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

// showViewer puts the viewer over the monitor, or takes it away.
func showViewer(on bool) {
	if gui.trayHwnd != 0 {
		pPostMessage.Call(gui.trayHwnd, wmViewer, uintptr(b2i(on)), 0)
	}
}

// showControlled tells whoever sits at this client that name is using it,
// with a small banner; "" takes it away.
func showControlled(name string) {
	gui.mu.Lock()
	gui.banner = name
	gui.mu.Unlock()
	if gui.trayHwnd != 0 {
		pPostMessage.Call(gui.trayHwnd, wmBanner, 0, 0)
	}
}

func setBanner() {
	gui.mu.Lock()
	name := gui.banner
	gui.mu.Unlock()
	if name == "" {
		pSetExecState.Call(0x80000000)
		if gui.bannerHwnd != 0 {
			pSetWindowPos.Call(gui.bannerHwnd, 0, 0, 0, 0, 0, swpHide|swpNoActivate|swpNoMoveSize)
		}
		return
	}
	pSetExecState.Call(0x80000000 | 0x2 | 0x1) // the screen stays on while it is watched
	if gui.bannerHwnd == 0 {
		gui.bannerHwnd, _, _ = pCreateWindowEx.Call(wsExTopmost|wsExToolWindow|wsExNoActivate|wsExLayered|wsExTransp,
			uintptr(unsafe.Pointer(wstr("STATIC"))), 0, wsPopup|0x1|0x200, 0, 0, 0, 0, 0, 0, gui.inst, 0)
		font, _, _ := pCreateFont.Call(uintptr(int32(-scale(14))), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(wstr("Segoe UI"))))
		pSendMessage.Call(gui.bannerHwnd, 0x0030, font, 1) // WM_SETFONT
		pSetLayeredAttr.Call(gui.bannerHwnd, 0, 235, 2)
		// Only for whoever is here: left out of the captured image.
		pSetDisplayAffinity.Call(gui.bannerHwnd, 0x11)
	}
	pSetWindowText.Call(gui.bannerHwnd, uintptr(unsafe.Pointer(wstr(name+" sta usando questo PC · muovi il mouse per riprenderlo"))))
	w, h := scale(560), scale(34)
	pSetWindowPos.Call(gui.bannerHwnd, hwndTopmost, uintptr((metric(smCXScreen)-w)/2), 0, uintptr(w), uintptr(h), swpShow|swpNoActivate)
}

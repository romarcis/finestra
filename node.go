package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// The node keeps the connections and moves the pointer between computers.
//
// On the main computer it listens for the clients, reads the mouse and
// keyboard, and decides which computer is on the monitor: past a screen edge
// it opens the viewer on the computer next to it on the map. On a client it
// dials the main computer, replays the input it receives and sends the
// screen (stream.go).

// listenAddr is where the main computer waits for the clients (changed in
// tests).
var listenAddr = ":" + itoa(dataPort)

// link is the connection to one computer.
type link struct {
	sc       *secureConn
	id       string
	name, os string
	w, h     int // a client's screen
	addr     string
	fresh    bool // it just paired
	refused  bool // Windows there is refusing the input
	seen     atomic.Int64
	once     sync.Once
	in       inbox // files it is sending
}

func (l *link) close() { l.once.Do(func() { l.sc.Close() }) }

func (l *link) send(b []byte) {
	if err := l.sc.WriteMsg(b); err != nil {
		l.close()
	}
}

type linkMsg struct {
	l   *link
	msg []byte
}

// nodeView is what the window shows about the links.
type nodeView struct {
	online     map[string]bool
	target     string // the client on the monitor
	controlled bool   // this client is being used
}

type node struct {
	app  *App
	id   string
	role string
	cap  inputCapture
	inj  inputInjector // client
	str  *streamer     // client
	cs   *clipSync
	disc *discovery // client
	ln   net.Listener
	port int

	events chan inputEvent
	msgs   chan linkMsg
	newL   chan *link
	gone   chan *link
	calls  chan func()
	stop   chan struct{}
	done   chan struct{}

	all atomic.Pointer[[]*link] // for the clipboard, which runs on its own

	viewMu sync.Mutex
	view   nodeView

	// Owned by loop.
	links    map[string]*link
	dialing  bool
	lastDial time.Time
	refusals int // refusals in a row
	tries    int // connections tried to the main computer since the last good one

	// Main computer.
	target   *link
	mx, my   uint16 // where the pointer is on the target
	switched time.Time
	offEdge  bool                 // the pointer left the screen edges since the last switch
	local    map[uint16]time.Time // keys and buttons (1000+b) held here
	held     map[uint16]bool      // keys held on the target
	heldBtn  map[uint8]bool       // buttons held on the target

	// Client.
	by        *link // the main computer, while it uses this one
	injKeys   map[uint16]bool
	injBtns   map[uint8]bool
	refused   string
	lastCheck time.Time
	moves     []time.Time // own mouse motions while controlled

	// Ctrl+V held back until the requested clipboard content arrives.
	paste   *pasteWait
	pasting atomic.Bool // for the keyboard hook
}

type pasteWait struct {
	from     string // the computer sending the content
	id       uint32
	text     bool
	revision uint64
	paste    bool  // false: prepare the text for any paste command, including menus
	by       *link // the main computer, when Ctrl+V was pressed while it used this one
	at       time.Time
}

const pasteTimeout = 2 * time.Minute

func startNode(a *App, role string) (*node, error) {
	n := &node{
		app: a, id: hex.EncodeToString(a.deviceID()), role: role,
		events: make(chan inputEvent, 4096),
		msgs:   make(chan linkMsg, 256),
		newL:   make(chan *link),
		gone:   make(chan *link),
		calls:  make(chan func(), 16),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
		links:  map[string]*link{},
		local:  map[uint16]time.Time{}, held: map[uint16]bool{}, heldBtn: map[uint8]bool{},
		injKeys: map[uint16]bool{}, injBtns: map[uint8]bool{},
		offEdge: true,
	}
	n.all.Store(&[]*link{})
	n.view.online = map[string]bool{}
	n.cap = makeCapture()
	if err := n.cap.Start(n.events); err != nil {
		return nil, err
	}
	if role == roleMain {
		ln, err := net.Listen("tcp", listenAddr)
		if err != nil {
			n.cap.Stop()
			return nil, &setupError{msg: "La porta " + itoa(dataPort) + " è occupata", help: "Forse Finestra è già aperta. Chiudila e riprova. (" + err.Error() + ")"}
		}
		n.ln, n.port = ln, ln.Addr().(*net.TCPAddr).Port
		go n.acceptLoop()
		go announce(func() beacon {
			return beacon{App: "finestra", ID: n.id, Name: a.name(), OS: thisOS(), Port: n.port, Proto: protoVersion, Version: version}
		}, n.stop)
	} else {
		n.inj = makeInjector()
		n.str = newStreamer(n.toMain)
		d, err := startDiscovery()
		if err != nil {
			logf("ricerca in rete non disponibile: %v", err) // the address still works
		} else {
			n.disc = d
		}
	}
	n.cs = startClipSync(a, makeClipboard(), n.broadcast, n.stop)
	n.cs.onFiles = func(from string, ok bool) { n.call(func() { n.filesArrived(from, ok) }) }
	if ph, ok := n.cap.(pasteHolder); ok {
		ph.HoldPaste(func() bool { return n.cs.armed.Load() || n.pasting.Load() })
	}
	go n.loop()
	return n, nil
}

func (n *node) Stop() {
	close(n.stop)
	<-n.done
	if n.ln != nil {
		n.ln.Close()
	}
	if n.disc != nil {
		n.disc.close()
	}
	if n.str != nil {
		n.str.close()
	}
	n.cap.Stop()
}

// call runs f in the loop.
func (n *node) call(f func()) {
	select {
	case n.calls <- f:
	case <-n.stop:
	}
}

func (n *node) broadcast(b []byte) {
	for _, l := range *n.all.Load() {
		l.send(b)
	}
}

// toMain sends from a client, whose only link is the main computer.
func (n *node) toMain(b []byte) { n.broadcast(b) }

func (n *node) snapshot() nodeView {
	n.viewMu.Lock()
	defer n.viewMu.Unlock()
	return n.view
}

// publish updates what the window and the clipboard see of the loop's state.
func (n *node) publish() {
	v := nodeView{online: map[string]bool{}, controlled: n.by != nil}
	all := make([]*link, 0, len(n.links))
	for id, l := range n.links {
		v.online[id] = true
		all = append(all, l)
	}
	if n.target != nil {
		v.target = n.target.id
	}
	n.all.Store(&all)
	n.viewMu.Lock()
	n.view = v
	n.viewMu.Unlock()
}

// ---------- connections ----------

func (n *node) acceptLoop() {
	for {
		c, err := n.ln.Accept()
		if err != nil {
			return
		}
		go n.accept(c)
	}
}

func (n *node) accept(c net.Conn) {
	sc, cid, mode, err := serverHandshake(c, n.app.deviceID(), n.app.lookupSecret)
	if err != nil {
		c.Close()
		if mode == authModeCode {
			n.app.codeFailed()
		}
		logf("collegamento rifiutato da %s: %v", c.RemoteAddr(), err)
		return
	}
	msg, err := sc.ReadMsg(10 * time.Second)
	if err != nil || len(msg) == 0 || msg[0] != msgHello {
		sc.Close()
		return
	}
	r := &rbuf{b: msg[1:]}
	l := &link{sc: sc, id: hex.EncodeToString(cid), addr: c.RemoteAddr().String()}
	l.in.from = l.id
	l.w, l.h = int(r.i32()), int(r.i32())
	l.name, l.os = r.str(), r.str()
	ver := r.str()
	if r.err != nil || l.w <= 0 || l.h <= 0 || l.id == n.id {
		sc.Close()
		return
	}
	var key []byte
	if mode == authModeCode {
		key = randomBytes(32)
		n.app.pairPeer(l.id, pairedPeer{Name: l.name, OS: l.os, Key: key, W: l.w, H: l.h})
		l.fresh = true
	} else {
		n.app.updatePeer(l.id, func(p *pairedPeer) { p.Name, p.OS, p.W, p.H = l.name, l.os, l.w, l.h })
	}
	if err := sc.WriteMsg(encWelcome(n.app.name(), key, thisOS())); err != nil {
		sc.Close()
		return
	}
	logf("collegato %s (%s, %s, %dx%d, Finestra %s)", l.name, l.addr, l.os, l.w, l.h, ver)
	n.run(l)
}

// pair connects this client to the main computer with the code it shows.
func (n *node) pair(id, addr, code string) {
	n.app.clearError()
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, itoa(dataPort))
	}
	go n.dial(id, addr, code)
}

func (n *node) dial(id, addr, code string) {
	err := n.dialErr(id, addr, code)
	if err != nil {
		logf("collegamento a %s: %v", addr, err)
	}
	n.call(func() {
		if code == "" {
			n.dialing = false
		}
		switch {
		case err == nil:
			n.refusals, n.tries = 0, 0
		case errors.Is(err, errOldPeer):
			n.app.setError("Versioni diverse di Finestra", "Usa la stessa versione sui due computer.")
		case errors.Is(err, errAuth) && code != "":
			n.app.setError("Codice non corretto o scaduto", "Controlla il codice mostrato sul PC principale, o creane uno nuovo.")
		case errors.Is(err, errAuth):
			// Refused again and again: the main computer forgot this one.
			if n.refusals++; n.refusals >= 3 {
				n.app.removePeer(id)
				n.app.setError("Il PC principale non riconosce più questo computer", "Collegalo di nuovo con un codice.")
			}
		case code != "":
			n.app.setError("PC principale non raggiungibile", "Controlla che sia acceso, nella stessa rete, che Finestra sia aperta e che il firewall di Windows la consenta.")
		}
	})
}

func (n *node) dialErr(id, addr, code string) error {
	mode, secret := authModeCode, []byte(code)
	var expect []byte
	if id != "" {
		expect, _ = hex.DecodeString(id)
	}
	if code == "" {
		if secret = n.app.peerKey(id); secret == nil {
			return errors.New("computer non abbinato")
		}
		mode = authModeKey
	}
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return err
	}
	sc, sid, err := clientHandshake(c, n.app.deviceID(), mode, secret, expect)
	if err != nil {
		c.Close()
		return err
	}
	w, h := screenSize()
	if err := sc.WriteMsg(encHello(w, h, n.app.name(), thisOS())); err != nil {
		sc.Close()
		return err
	}
	msg, err := sc.ReadMsg(10 * time.Second)
	if err != nil || len(msg) == 0 || msg[0] != msgWelcome {
		sc.Close()
		return errors.New("risposta non valida")
	}
	r := &rbuf{b: msg[1:]}
	l := &link{sc: sc, id: hex.EncodeToString(sid), addr: addr}
	l.in.from = l.id
	l.name = r.str()
	key := r.bytes()
	l.os = r.str()
	ver := r.str()
	if r.err != nil || l.id == n.id || (code != "" && len(key) != 32) {
		sc.Close()
		return errors.New("risposta non valida")
	}
	if code != "" {
		n.app.pairPeer(l.id, pairedPeer{Name: l.name, OS: l.os, Key: key, Addr: addr})
		l.fresh = true
	} else {
		n.app.updatePeer(l.id, func(p *pairedPeer) { p.Name, p.OS, p.Addr = l.name, l.os, addr })
	}
	logf("collegato al PC principale %s (%s, %s, Finestra %s)", l.name, addr, l.os, ver)
	go n.run(l)
	return nil
}

// run hands a new link to the loop and reads from it until it closes.
func (n *node) run(l *link) {
	l.seen.Store(time.Now().UnixNano())
	select {
	case n.newL <- l:
	case <-n.stop:
		l.close()
		return
	}
	for {
		msg, err := l.sc.ReadMsg(peerTimeout + time.Second)
		if err == nil && len(msg) > 0 {
			l.seen.Store(time.Now().UnixNano())
			switch msg[0] {
			case msgFileOffer, msgTextOffer, msgFileStart, msgFileEntry, msgFileData, msgFileEnd:
				n.cs.receivedIn(&l.in, msg)
				continue
			case msgBye:
				err = errors.New("Finestra chiusa sull'altro computer")
			default:
				select {
				case n.msgs <- linkMsg{l, msg}:
				case <-n.stop:
					return
				}
				continue
			}
		}
		if err != nil {
			l.close()
			select {
			case n.gone <- l:
			case <-n.stop:
			}
			return
		}
	}
}

func (n *node) added(l *link) {
	if n.app.peerKey(l.id) == nil {
		l.close() // removed while connecting
		return
	}
	for _, old := range n.links {
		if old.id == l.id || n.role == roleClient { // a client has one link
			n.dropLink(old, "collegamento sostituito")
			old.close()
		}
	}
	n.links[l.id] = l
	n.publish()
	if l.fresh {
		notify("Collegato a "+l.name, map[string]string{
			roleMain:   "Scegli la sua posizione sulla mappa, poi passa il bordo dello schermo.",
			roleClient: l.name + " può vedere e usare questo computer.",
		}[n.role])
	}
	for _, b := range n.cs.announcements() {
		l.send(b)
	}
	if n.role == roleMain && n.app.view.ready() {
		l.send([]byte{msgVideoWant})
	}
}

func (n *node) dropLink(l *link, why string) {
	if n.links[l.id] != l {
		return
	}
	delete(n.links, l.id)
	if n.target == l {
		n.target = nil
		n.leave("", 0, why)
	}
	if n.by == l {
		n.release()
	}
	if n.str != nil {
		n.str.reset()
	}
	n.app.view.send(viewEvent{Type: "gone", ID: l.id})
	n.cs.peerGone(l.id)
	if n.paste != nil && n.paste.from == l.id {
		n.endPaste() // the content will not come
	}
	logf("scollegato %s: %s", l.name, why)
	n.publish()
}

// forget ends a pairing, on both sides.
func (n *node) forget(id string) {
	if l := n.links[id]; l != nil {
		l.send([]byte{msgForget})
		n.dropLink(l, "abbinamento rimosso")
		l.close()
	}
	n.app.removePeer(id)
}

// maintain keeps a client connected to its main computer.
func (n *node) maintain() {
	if n.role != roleClient || len(n.links) > 0 || n.dialing || time.Since(n.lastDial) < 2*time.Second {
		return
	}
	for _, id := range n.app.peerIDs() {
		p, _ := n.app.peer(id)
		addr := p.Addr
		if n.disc != nil && (n.tries%2 == 0 || addr == "") {
			// Heard on the network. It may be the address of a card this
			// computer cannot reach: take turns with the last one that worked.
			if a, ok := n.disc.lookup(id); ok {
				addr = a
			}
		}
		n.tries++
		if addr == "" {
			continue
		}
		n.dialing, n.lastDial = true, time.Now()
		go n.dial(id, addr, "")
		return
	}
}

func (n *node) loop() {
	defer close(n.done)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	n.maintain()
	for {
		select {
		case <-n.stop:
			if n.target != nil {
				n.goHome("", 0, "Finestra chiusa")
			}
			n.release()
			for _, l := range n.links {
				l.send([]byte{msgBye})
				l.close()
				n.app.view.send(viewEvent{Type: "gone", ID: l.id})
			}
			return
		case f := <-n.calls:
			f()
		case l := <-n.newL:
			n.added(l)
		case l := <-n.gone:
			n.dropLink(l, "scollegato")
		case m := <-n.msgs:
			n.handleMsg(m.l, m.msg)
		case ev := <-n.events:
			n.handle(ev)
		case <-tick.C:
			for _, l := range n.links {
				if time.Since(time.Unix(0, l.seen.Load())) > peerTimeout {
					// Never keep the monitor, mouse and keyboard on a
					// computer that stopped answering.
					n.dropLink(l, "non risponde")
					l.close()
					continue
				}
				l.send([]byte{msgPing})
			}
			n.checkRefused()
			n.maintain()
			if n.paste != nil && time.Since(n.paste.at) > pasteTimeout {
				logf("il contenuto da incollare non è arrivato")
				n.endPaste()
			}
		}
	}
}

func (n *node) handleMsg(l *link, msg []byte) {
	if n.links[l.id] != l {
		return
	}
	r := &rbuf{b: msg[1:]}
	switch msg[0] {
	case msgFileWant:
		n.cs.poll()
		id := r.u32()
		if paths := n.cs.offeredFiles(id); r.err == nil && paths != nil && n.app.clipboardOn() {
			logf("%s incolla i file copiati qui: li invio", l.name)
			go sendFiles(paths, l.send)
		} else {
			l.send(wbuf{msgFileEnd}.u16(0)) // no longer on offer
		}
		return
	case msgTextWant:
		id := r.u32()
		if r.err != nil {
			return
		}
		n.cs.poll()
		text, ok := n.cs.textOfOffer(id)
		if !ok || !n.app.clipboardOn() {
			text = ""
		}
		l.send(wbuf{msgClipboard}.u32(id).u32(uint32(len(text))).raw(text))
		return
	case msgClipboard:
		id, size := r.u32(), r.u32()
		if r.err != nil || size > maxClipboard {
			return
		}
		if text := string(r.take(int(size))); r.err == nil {
			n.textArrived(l, id, text)
		}
		return
	case msgForget:
		n.dropLink(l, "abbinamento rimosso dall'altro computer")
		l.close()
		n.app.removePeer(l.id)
		return
	}
	// A client never obeys another client, nor the main computer a client's
	// attempt at controlling it.
	if n.role == roleMain {
		n.fromClient(l, msg[0], r)
	} else {
		n.fromMain(l, msg[0], r)
	}
}

// ---------- main computer ----------

// cursorNames are the pointer shapes a client may ask for.
var cursorNames = map[string]bool{
	"default": true, "text": true, "wait": true, "progress": true, "crosshair": true, "pointer": true,
	"move": true, "not-allowed": true, "help": true, "ns-resize": true, "ew-resize": true,
	"nwse-resize": true, "nesw-resize": true, "none": true,
}

func (n *node) fromClient(l *link, kind byte, r *rbuf) {
	switch kind {
	case msgVideoOffer:
		gen := r.u32()
		if r.err == nil && len(r.b) < 64<<10 {
			n.app.view.send(viewEvent{Type: "offer", ID: l.id, Name: l.name, Gen: gen, SDP: string(r.b)})
		}
	case msgScreen:
		if w, h := int(r.i32()), int(r.i32()); r.err == nil && w > 0 && h > 0 {
			l.w, l.h = w, h
			n.app.updatePeer(l.id, func(p *pairedPeer) { p.W, p.H = w, h })
			logf("%s: schermo ora %dx%d", l.name, w, h)
		}
	case msgCursor:
		if name := r.str(); cursorNames[name] {
			n.app.view.send(viewEvent{Type: "cursor", ID: l.id, Name: name})
		}
	case msgVideoStats:
		if json.Valid(r.b) {
			n.app.view.send(viewEvent{Type: "stats", ID: l.id, Stats: append(json.RawMessage{}, r.b...)})
		}
	case msgBlocked:
		why := r.str()
		if r.err == nil {
			l.refused = why != ""
			n.app.view.send(viewEvent{Type: "blocked", ID: l.id, Name: why})
			if why != "" {
				logf("%s non accetta l'input: %s", l.name, why)
			}
		}
	case msgTakeover:
		if n.target == l {
			n.goHome("", 0, "su "+l.name+" si usa il suo mouse")
			notify(l.name+" è in uso", "Qualcuno sta usando il mouse o la tastiera di "+l.name+".")
		}
	}
}

// fit is where a w×h screen is drawn inside v, as large as it fits.
func fit(v rect, w, h int) rect {
	if w <= 0 || h <= 0 {
		return v
	}
	if v.w*h > v.h*w { // bars on the sides
		fw := v.h * w / h
		return rect{v.x + (v.w-fw)/2, v.y, fw, v.h}
	}
	fh := v.w * h / w
	return rect{v.x, v.y + (v.h-fh)/2, v.w, fh}
}

// frac16 is where v sits between start and start+size, as 0..65535.
func frac16(v, start, size int) uint16 {
	return uint16(min(max((v-start)*65535/max(size-1, 1), 0), 65535))
}

// handle reacts to this computer's own mouse and keyboard.
func (n *node) handle(ev inputEvent) {
	if n.role == roleClient {
		n.ownInput(ev)
		return
	}
	t := n.target
	switch ev.kind {
	case evPaste:
		if t == nil {
			n.requestClipboard(true)
		}
	case evPos:
		x, y := int(ev.x), int(ev.y)
		if t == nil {
			if n.settled() && !n.heldLocally() {
				n.atEdge(n.cap.Bounds(), n.id, x, y)
			}
			return
		}
		c := fit(n.cap.View(), t.w, t.h)
		if mx, my := frac16(x, c.x, c.w), frac16(y, c.y, c.h); mx != n.mx || my != n.my {
			n.mx, n.my = mx, my
			t.send(encPos(msgMouse, mx, my))
		}
		if n.settled() && len(n.heldBtn) == 0 {
			n.atEdge(n.cap.View(), t.id, x, y)
		}
	case evButton:
		b, down := uint8(ev.code), ev.val != 0
		switch {
		case t != nil:
			setKey(n.heldBtn, b, down)
			t.send(encButton(b, down))
		case down:
			n.local[1000+ev.code] = time.Now()
		default:
			delete(n.local, 1000+ev.code)
		}
	case evWheel:
		if t != nil {
			t.send(encWheel(uint8(ev.code), int(ev.val)))
		}
	case evKey:
		if ev.code == keyScrollLock {
			// Act on release, so the key is never left pressed anywhere.
			if ev.val == 0 {
				n.next()
			}
			return
		}
		if t == nil {
			if ev.val == 0 {
				delete(n.local, ev.code)
			} else {
				n.local[ev.code] = time.Now()
			}
			return
		}
		if ev.code == keyEsc && ev.val == 1 && modsHeld(n.held) {
			n.goHome("", 0, "Ctrl+Alt+Esc") // the emergency way back
			return
		}
		setKey(n.held, ev.code, ev.val != 0)
		t.send(encKey(ev.code, uint8(ev.val)))
	}
}

func setKey[K comparable](m map[K]bool, k K, down bool) {
	if down {
		m[k] = true
	} else {
		delete(m, k)
	}
}

func modsHeld(keys map[uint16]bool) bool {
	return (keys[keyLeftCtrl] || keys[keyRightCtrl]) && (keys[keyLeftAlt] || keys[keyRightAlt])
}

func (n *node) heldLocally() bool {
	for k, t := range n.local {
		if time.Since(t) > 10*time.Second {
			delete(n.local, k) // a release we never saw
			continue
		}
		return true
	}
	return false
}

// switchGuard is how long after a switch the screen edge cannot switch
// again: without it a pointer pushed against the edge bounces back and forth.
var switchGuard = 300 * time.Millisecond

func (n *node) settled() bool { return time.Since(n.switched) >= switchGuard }

// atEdge moves over to the computer next to the edge of area the pointer
// reached, if there is one. from is the computer now on the monitor.
func (n *node) atEdge(area rect, from string, x, y int) {
	fx := float64(x-area.x) / float64(max(area.w, 1))
	fy := float64(y-area.y) / float64(max(area.h, 1))
	edges := []struct {
		dir string
		hit bool
		f   float64
	}{
		{"right", x >= area.x+area.w-1, fy}, {"left", x <= area.x, fy},
		{"bottom", y >= area.y+area.h-1, fx}, {"top", y <= area.y, fx},
	}
	hit := false
	for _, e := range edges {
		hit = hit || e.hit
	}
	if !hit {
		n.offEdge = true
		return
	}
	if !n.offEdge {
		return
	}
	for _, e := range edges {
		if !e.hit {
			continue
		}
		id, ok := n.activeLayout().neighbor(from, e.dir)
		if !ok {
			continue
		}
		if id == n.id {
			n.goHome(e.dir, e.f, "bordo dello schermo")
			return
		}
		if l := n.links[id]; l != nil {
			n.enter(l, e.dir, e.f, "bordo dello schermo")
			return
		}
	}
}

func (n *node) activeLayout() layout {
	online := map[string]bool{}
	for id := range n.links {
		online[id] = true
	}
	l := n.app.layoutCopy()
	return l.active(n.id, online)
}

// arrive is where the pointer appears in area after crossing an edge going
// in dir, at fraction f along it; dir "" is the middle.
func arrive(area rect, dir string, f float64) (int, int) {
	x := area.x + int(awayFromCorners(f*float64(area.w), float64(area.w)))
	y := area.y + int(awayFromCorners(f*float64(area.h), float64(area.h)))
	switch dir {
	case "right":
		x = area.x + 2
	case "left":
		x = area.x + area.w - 3
	case "bottom":
		y = area.y + 2
	case "top":
		y = area.y + area.h - 3
	default:
		return area.x + area.w/2, area.y + area.h/2
	}
	return x, y
}

// awayFromCorners keeps a coordinate along the shared edge a little inside
// the screen, so the pointer never lands in a corner, where it is hard to see.
func awayFromCorners(v, size float64) float64 {
	m := max(40, size*0.03)
	if size <= 2*m {
		return size / 2
	}
	return min(max(v, m), size-1-m)
}

// enter puts l on the monitor and hands it the mouse and keyboard.
func (n *node) enter(l *link, dir string, f float64, why string) {
	n.cs.poll() // offer a just-made copy before the client sees msgEnter
	n.letGo()
	n.target = l
	n.switched, n.offEdge = time.Now(), false
	view := n.cap.View()
	x, y := arrive(view, dir, f)
	c := fit(view, l.w, l.h)
	n.mx, n.my = frac16(x, c.x, c.w), frac16(y, c.y, c.h)
	l.send(encPos(msgEnter, n.mx, n.my))
	n.app.view.send(viewEvent{Type: "show", ID: l.id, Name: l.name})
	showViewer(true)
	n.cap.SetGrab(true)
	n.cap.Warp(x, y)
	clear(n.local)
	logf("-> passo a %s (%s)", l.name, why)
	n.publish()
}

// letGo releases the client on the monitor, with what was held on it.
func (n *node) letGo() {
	if t := n.target; t != nil {
		for k := range n.held {
			t.send(encKey(k, 0))
		}
		for b := range n.heldBtn {
			t.send(encButton(b, false))
		}
		t.send([]byte{msgLeave})
	}
	clear(n.held)
	clear(n.heldBtn)
	n.target = nil
}

func (n *node) goHome(dir string, f float64, why string) {
	n.letGo()
	n.leave(dir, f, why)
}

// leave gives monitor, mouse and keyboard back to this computer; the client
// was already let go.
func (n *node) leave(dir string, f float64, why string) {
	n.endPaste()
	n.switched, n.offEdge = time.Now(), false
	clear(n.held)
	clear(n.heldBtn)
	n.app.view.send(viewEvent{Type: "hide"})
	showViewer(false)
	n.cap.SetGrab(false)
	if dir != "" {
		n.cap.Warp(arrive(n.cap.Bounds(), dir, f))
	}
	logf("<- torno a questo computer (%s)", why)
	n.publish()
	n.requestClipboard(false)
}

// next is Scroll Lock: on to the next client of the map that is on, and back
// here after the last.
func (n *node) next() {
	l := n.app.layoutCopy()
	var ring []string
	cur, at := n.id, 0
	if n.target != nil {
		cur = n.target.id
	}
	for _, id := range l.order() {
		if id == n.id || n.links[id] != nil {
			if id == cur {
				at = len(ring)
			}
			ring = append(ring, id)
		}
	}
	if len(ring) < 2 {
		return
	}
	if id := ring[(at+1)%len(ring)]; id == n.id {
		n.goHome("", 0, "Bloc Scorr")
	} else {
		n.enter(n.links[id], "", 0, "Bloc Scorr")
	}
}

// open shows a client, from the window.
func (n *node) open(id string) {
	if l := n.links[id]; l != nil && n.role == roleMain && n.target != l {
		n.enter(l, "", 0, "dalla finestra")
	}
}

// viewerReady: the viewer page (re)loaded and knows nothing; every client
// starts its video connection over.
func (n *node) viewerReady() {
	for _, l := range n.links {
		if n.role == roleMain {
			l.send([]byte{msgVideoWant})
		}
	}
	if t := n.target; t != nil {
		n.app.view.send(viewEvent{Type: "show", ID: t.id, Name: t.name})
	}
}

func (n *node) videoAnswer(id string, gen uint32, sdp string) {
	if l := n.links[id]; l != nil && n.role == roleMain {
		host, _, _ := net.SplitHostPort(l.sc.c.LocalAddr().String())
		l.send(wbuf{msgVideoAnswer}.u32(gen).raw(unhideCandidates(sdp, host)))
	}
}

// ---------- client ----------

func (n *node) fromMain(l *link, kind byte, r *rbuf) {
	switch kind {
	case msgVideoWant:
		n.str.want()
		return
	case msgVideoAnswer:
		if gen := r.u32(); r.err == nil {
			n.str.answer(gen, string(r.b))
		}
		return
	case msgEnter:
		n.endPaste()
		n.by, n.refused, n.moves = l, "", nil
		n.inj.MouseAbs(r.u16(), r.u16())
		n.str.setActive(true)
		showControlled(l.name)
		logf("-> %s usa questo computer", l.name)
		n.publish()
		n.requestClipboard(false)
		return
	}
	if n.by != l {
		return
	}
	switch kind {
	case msgLeave:
		n.release()
		n.publish()
	case msgMouse:
		x, y := r.u16(), r.u16()
		if r.err == nil {
			n.inj.MouseAbs(x, y)
		}
		if time.Since(n.lastCheck) > 250*time.Millisecond {
			n.checkRefused()
		}
	case msgButton:
		b, down := r.u8(), r.u8() != 0
		if r.err == nil {
			setKey(n.injBtns, b, down)
			n.inj.Button(b, down)
		}
	case msgWheel:
		axis, delta := r.u8(), int(int16(r.u16()))
		if r.err == nil {
			n.inj.Wheel(axis, delta)
		}
	case msgKey:
		code, state := r.u16(), r.u8()
		if r.err != nil {
			return
		}
		if code == keyV && state != 0 && n.holdPaste(n.injKeys) {
			if state == 1 {
				n.requestClipboard(true)
			}
			return
		}
		setKey(n.injKeys, code, state != 0)
		n.inj.Key(code, state)
	}
}

// checkRefused tells the main computer when Windows refuses the replayed
// input (administrator prompt, lock screen, a program run as administrator in
// front), so the viewer says why nothing happens.
func (n *node) checkRefused() {
	if n.by == nil {
		return
	}
	n.lastCheck = time.Now()
	if why := n.inj.Refused(); why != n.refused {
		n.refused = why
		n.by.send(wbuf{msgBlocked}.str(why))
	}
}

// release ends the control of this client, letting go of what was held down.
func (n *node) release() {
	if n.by == nil {
		return
	}
	for k := range n.injKeys {
		n.inj.Key(k, 0)
	}
	for b := range n.injBtns {
		n.inj.Button(b, false)
	}
	clear(n.injKeys)
	clear(n.injBtns)
	n.str.setActive(false)
	showControlled("")
	logf("<- %s lascia questo computer", n.by.name)
	n.by = nil
}

// ownInput is the mouse or keyboard of a client: whoever sits there takes the
// computer back at once.
func (n *node) ownInput(ev inputEvent) {
	if ev.kind == evPaste && n.by == nil {
		n.requestClipboard(true)
		return
	}
	switch ev.kind {
	case evButton:
		setLocal(n.local, 1000+ev.code, ev.val != 0)
	case evKey:
		setLocal(n.local, ev.code, ev.val != 0)
	}
	if n.by == nil {
		return
	}
	own := false
	switch ev.kind {
	case evPos:
		// One motion may be the desk shaking, a few in a row are a hand.
		now := time.Now()
		recent := n.moves[:0]
		for _, t := range n.moves {
			if now.Sub(t) < 500*time.Millisecond {
				recent = append(recent, t)
			}
		}
		n.moves = append(recent, now)
		own = len(n.moves) >= 5
	case evButton, evKey:
		own = ev.val == 1
	case evWheel:
		own = true
	}
	if own {
		n.endPaste()
		n.by.send([]byte{msgTakeover})
		n.release()
		n.publish()
		n.requestClipboard(false)
	}
}

func setLocal(m map[uint16]time.Time, k uint16, down bool) {
	if down {
		m[k] = time.Now()
	} else {
		delete(m, k)
	}
}

// ---------- pasting content copied on another computer ----------

// holdPaste tells whether a V pressed with keys held is a Ctrl+V to hold
// back until the content copied on another computer arrives.
func (n *node) holdPaste(keys map[uint16]bool) bool {
	return (keys[keyLeftCtrl] || keys[keyRightCtrl]) && !keys[keyLeftAlt] && !keys[keyRightAlt] &&
		(n.cs.armed.Load() || n.paste != nil)
}

// requestClipboard asks for the content on offer: with paste, to paste it as
// soon as it arrives; without, only text, ready for any paste command.
func (n *node) requestClipboard(paste bool) {
	if n.paste != nil {
		if paste && n.paste.by == n.by {
			n.paste.paste = true
		}
		return // already on its way
	}
	n.cs.poll()
	offer, ok := n.cs.takeOffer(!paste)
	l := n.links[offer.from]
	if !ok || l == nil || !n.app.clipboardOn() {
		if paste {
			n.pasteKeys() // nothing to wait for: paste what is here
		}
		return
	}
	n.paste = &pasteWait{from: offer.from, id: offer.id, text: offer.text, revision: offer.revision, paste: paste, by: n.by, at: time.Now()}
	n.pasting.Store(true)
	if offer.text {
		l.send(wbuf{msgTextWant}.u32(offer.id))
	} else {
		logf("incolla: chiedo a %s i file copiati", l.name)
		l.send(wbuf{msgFileWant}.u32(offer.id))
	}
}

func (n *node) textArrived(l *link, id uint32, text string) {
	p := n.paste
	if p == nil || !p.text || p.from != l.id || p.id != id {
		return
	}
	n.endPaste()
	if n.by != p.by || n.target != nil {
		return
	}
	// A local copy made while waiting must not be overwritten by the reply.
	n.cs.poll()
	if text != "" && !n.cs.applyText(text, clipboardOffer{p.from, p.id, true, p.revision}) {
		logf("incolla: mantengo la nuova copia locale")
	}
	if text == "" {
		n.cs.unavailable(p.from, p.id)
	}
	if p.paste {
		n.pasteKeys()
	}
}

// filesArrived pastes the files asked for, now on the clipboard; when they
// cannot come, what is on the clipboard.
func (n *node) filesArrived(from string, ok bool) {
	p := n.paste
	if p == nil || p.text || p.from != from {
		return
	}
	n.endPaste()
	if !ok {
		logf("i file copiati non sono più disponibili")
	}
	if n.by != p.by || n.target != nil {
		return // the keyboard went elsewhere meanwhile
	}
	n.pasteKeys()
}

func (n *node) endPaste() {
	n.paste = nil
	n.pasting.Store(false)
}

// pasteKeys presses Ctrl+V here, adding Ctrl if it was let go meanwhile.
func (n *node) pasteKeys() {
	inj := n.inj
	if inj == nil {
		inj = makeInjector()
	}
	_, l := n.local[keyLeftCtrl]
	_, r := n.local[keyRightCtrl]
	ctrl := l || r || n.injKeys[keyLeftCtrl] || n.injKeys[keyRightCtrl]
	if !ctrl {
		inj.Key(keyLeftCtrl, 1)
	}
	inj.Key(keyV, 1)
	inj.Key(keyV, 0)
	if !ctrl {
		inj.Key(keyLeftCtrl, 0)
	}
}

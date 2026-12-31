package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	"net"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// App holds the state shown in the window and the running node.
type App struct {
	mu  sync.Mutex
	cfg *config

	errMsg    string
	errHelp   string
	setupErr  bool   // errMsg comes from starting: the node is not running
	code      string // pairing code on show, "" for none
	codeFails int
	codeUntil time.Time // when the code expires

	node   *node
	paused bool

	view    *viewHub    // events for the viewer page
	ponte   atomic.Bool // Ponte is running here: both would want the screen edges
	startMu sync.Mutex  // one start at a time
}

type peerView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	OS     string `json:"os"`
	Online bool   `json:"online"`
}

type status struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Version   string          `json:"version"`
	Role      string          `json:"role"`
	State     string          `json:"state"`  // choose, starting, ready, controlling, controlled, paused, error
	Target    string          `json:"target"` // controlling: the client's ID
	Code      string          `json:"code"`
	CodeLeft  int             `json:"codeLeft"` // seconds
	Error     string          `json:"error"`
	ErrorHelp string          `json:"errorHelp"`
	Found     []foundPeer     `json:"found"` // client: main computers on the network
	Peers     []peerView      `json:"peers"`
	Layout    map[string]cell `json:"layout"`
	Clipboard bool            `json:"clipboard"`
	ShowStats bool            `json:"showStats"`
	Ponte     bool            `json:"ponte"`
	Addrs     []string        `json:"addrs"` // main: where to reach it by hand
}

// version is set at build time (build.sh).
var version = "dev"

const codeLife = 5 * time.Minute

func newApp() *App {
	a := &App{cfg: loadConfig(), view: newViewHub()}
	a.cfg.save()
	return a
}

func (a *App) status() status {
	a.mu.Lock()
	n := a.node
	s := status{
		ID: a.cfg.id(), Name: a.cfg.Name, Version: version, Role: a.cfg.Role, State: "starting",
		Error: a.errMsg, ErrorHelp: a.errHelp,
		Found: []foundPeer{}, Peers: []peerView{}, Layout: a.cfg.Layout.clone().Pos,
		Clipboard: !a.cfg.NoClipboard, ShowStats: a.cfg.ShowStats, Ponte: a.ponte.Load(),
	}
	if a.codeValid() {
		s.Code, s.CodeLeft = a.code, int(time.Until(a.codeUntil).Seconds())
	}
	for id, p := range a.cfg.Peers {
		s.Peers = append(s.Peers, peerView{ID: id, Name: p.Name, OS: p.OS})
	}
	paused, setupErr := a.paused, a.setupErr
	a.mu.Unlock()
	sort.Slice(s.Peers, func(i, j int) bool { return s.Peers[i].Name < s.Peers[j].Name })
	switch {
	case s.Role == "":
		s.State = "choose"
		return s
	case paused:
		s.State = "paused"
		return s
	case n == nil:
		if setupErr {
			s.State = "error"
		}
		return s
	}
	v := n.snapshot()
	s.State, s.Target = "ready", v.target
	switch {
	case v.controlled:
		s.State = "controlled"
	case v.target != "":
		s.State = "controlling"
	}
	for i := range s.Peers {
		s.Peers[i].Online = v.online[s.Peers[i].ID]
	}
	if n.disc != nil {
		for _, f := range n.disc.list(s.ID) {
			if a.peerKey(f.ID) == nil {
				s.Found = append(s.Found, f)
			}
		}
	}
	if s.Role == roleMain {
		s.Addrs = localAddrs()
	}
	return s
}

// localAddrs lists this computer's IPv4 addresses, the one used to go out
// first.
func localAddrs() []string {
	var out []string
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil { // sends nothing
		out = append(out, c.LocalAddr().(*net.UDPAddr).IP.String())
		c.Close()
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && ipn.IP.IsPrivate() {
			if s := ipn.IP.String(); len(out) == 0 || s != out[0] {
				out = append(out, s)
			}
		}
	}
	return out
}

func (a *App) setError(msg, help string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.errMsg, a.errHelp, a.setupErr = msg, help, false
}

func (a *App) clearError() { a.setError("", "") }

// ---------- pairing code ----------

func newPairingCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

// showCode makes a new pairing code, good for one computer and a few
// minutes. on=false takes it back.
func (a *App) showCode(on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.code, a.codeFails = "", 0
	if on && a.cfg.Role == roleMain {
		a.code, a.codeUntil = newPairingCode(), time.Now().Add(codeLife)
	}
}

// codeValid needs a.mu held.
func (a *App) codeValid() bool { return a.code != "" && time.Now().Before(a.codeUntil) }

// lookupSecret authenticates a computer that connects: with the pairing
// code shown here, or with the key agreed when pairing.
func (a *App) lookupSecret(mode byte, clientID []byte) ([]byte, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if mode == authModeCode {
		// Counted before the answer: tries made at the same time count too.
		if !a.codeValid() || a.codeFails >= 5 {
			return nil, false
		}
		a.codeFails++
		return []byte(a.code), true
	}
	p, ok := a.cfg.Peers[hex.EncodeToString(clientID)]
	if !ok {
		return nil, false
	}
	return p.Key, true
}

// codeFailed takes the code back after too many wrong tries, so it cannot be
// guessed.
func (a *App) codeFailed() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.code != "" && a.codeFails >= 5 {
		a.code = ""
		a.errMsg = "Codice annullato: troppi tentativi sbagliati"
		a.errHelp = "Se non eri tu, qualcuno in rete ci sta provando. Altrimenti crea un nuovo codice."
	}
}

// ---------- paired computers ----------

// pairPeer stores a computer just paired with the code. A client has one
// main computer: the new one replaces the old.
func (a *App) pairPeer(id string, p pairedPeer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Role == roleClient {
		clear(a.cfg.Peers)
	}
	a.cfg.Peers[id] = &p
	a.cfg.Layout.place(id, a.cfg.id())
	a.code = "" // good for one computer only
	a.errMsg, a.errHelp = "", ""
	a.cfg.save()
}

func (a *App) updatePeer(id string, f func(p *pairedPeer)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.cfg.Peers[id]
	if !ok {
		return
	}
	old := *p
	f(p)
	if old.Name != p.Name || old.OS != p.OS || old.Addr != p.Addr || old.W != p.W || old.H != p.H {
		a.cfg.save()
	}
}

func (a *App) removePeer(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.cfg.Peers, id)
	delete(a.cfg.Layout.Pos, id)
	a.cfg.Layout = a.cfg.Layout.active(a.cfg.id(), a.peerSet())
	a.cfg.save()
}

// peerSet needs a.mu held.
func (a *App) peerSet() map[string]bool {
	out := map[string]bool{}
	for id := range a.cfg.Peers {
		out[id] = true
	}
	return out
}

func (a *App) peerIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return sortedKeys(a.cfg.Peers)
}

func (a *App) peerKey(id string) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p, ok := a.cfg.Peers[id]; ok {
		return p.Key
	}
	return nil
}

func (a *App) peer(id string) (pairedPeer, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p, ok := a.cfg.Peers[id]; ok {
		return *p, true
	}
	return pairedPeer{}, false
}

func (a *App) name() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Name
}

func (a *App) deviceID() []byte { return a.cfg.DeviceID } // never changes

// ---------- screen map ----------

func (a *App) layoutCopy() layout {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Layout.clone()
}

// moveScreen puts a client on another cell of the map.
func (a *App) moveScreen(id string, c cell) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if id == a.cfg.id() || !a.cfg.Layout.canMove(id, c) {
		return false
	}
	if at, used := a.cfg.Layout.at(c); used && at == a.cfg.id() {
		return false // the main computer stays put
	}
	a.cfg.Layout.move(id, c)
	a.cfg.save()
	return true
}

// ---------- settings ----------

// change edits the settings and saves them.
func (a *App) change(f func(c *config)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(a.cfg)
	a.cfg.save()
}

func (a *App) clipboardOn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.cfg.NoClipboard
}

func (a *App) setClipboard(on bool) {
	a.change(func(c *config) { c.NoClipboard = !on })
	if n := a.running(); !on && n != nil {
		n.call(func() { n.endPaste(); n.cs.resetOffers() })
	}
}

func (a *App) role() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Role
}

// setRole decides what this computer is. Changing it forgets the pairings:
// they were made the other way round.
func (a *App) setRole(role string) {
	if role != roleMain && role != roleClient && role != "" || role == a.role() {
		return
	}
	a.startMu.Lock()
	a.shutdown()
	a.startMu.Unlock()
	a.change(func(c *config) {
		c.Role = role
		c.Peers = map[string]*pairedPeer{}
		c.Layout = layout{Pos: map[string]cell{c.id(): {}}}
	})
	a.showCode(false)
	a.start()
}

// ---------- start and stop ----------

func (a *App) running() *node {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.node
}

// start starts (again) the node: the connections to the other computers and
// this computer's mouse and keyboard.
func (a *App) start() error {
	a.startMu.Lock()
	defer a.startMu.Unlock()
	a.shutdown()
	a.clearError()
	a.mu.Lock()
	a.paused = false
	role := a.cfg.Role
	a.mu.Unlock()
	if role == "" {
		return nil
	}
	n, err := startNode(a, role)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		logf("avvio: %v", err)
		a.errMsg, a.errHelp, a.setupErr = err.Error(), "", true
		if se, ok := err.(*setupError); ok {
			a.errHelp = se.help
		}
		return err
	}
	a.node = n
	logf("avviato come %s", role)
	return nil
}

// pause disconnects this computer until the next start.
func (a *App) pause() {
	a.startMu.Lock()
	defer a.startMu.Unlock()
	a.shutdown()
	a.clearError()
	a.mu.Lock()
	a.paused = true
	a.mu.Unlock()
	logf("in pausa")
}

func (a *App) isPaused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.paused
}

func (a *App) shutdown() {
	a.mu.Lock()
	n := a.node
	a.node = nil
	a.mu.Unlock()
	if n != nil {
		n.Stop()
	}
}

func (a *App) forget(id string) {
	if n := a.running(); n != nil {
		n.call(func() { n.forget(id) })
	} else {
		a.removePeer(id)
	}
}

// watchPonte notices a Ponte running on this computer: both apps would react
// to the same screen edges.
func (a *App) watchPonte() {
	for {
		c, err := net.DialTimeout("tcp", "127.0.0.1:24801", time.Second)
		if err == nil {
			c.Close()
		}
		if a.ponte.Swap(err == nil) != (err == nil) {
			logf("Ponte attivo su questo computer: %v", err == nil)
		}
		time.Sleep(5 * time.Second)
	}
}

func thisOS() string { return runtime.GOOS }

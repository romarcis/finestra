package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

// The streamer runs on a client: it sends the screen to the viewer page of
// the main computer as H.264 over WebRTC. The connection is kept open all the
// time; the screen is captured only while the main computer is looking.

// screenGrabber captures the main monitor.
type screenGrabber interface {
	// Grab waits up to wait for the screen to change and hands the image to
	// use, top-down BGRA; it returns false if nothing changed.
	Grab(wait time.Duration, use func(bgra []byte, stride, w, h int)) (bool, error)
	Name() string
	Close()
}

// videoEncoder turns NV12 images into H.264 (Annex B).
type videoEncoder interface {
	// Encode returns the frames that are ready, usually the one just given.
	Encode(nv12 []byte, at time.Duration, key bool) ([][]byte, error)
	SetBitrate(bps int)
	Name() string
	Hardware() bool
	Close()
}

const (
	startBitrate = 12_000_000
	minBitrate   = 800_000
	maxBitrate   = 25_000_000
)

type streamer struct {
	send func([]byte)

	mu     sync.Mutex
	gen    uint32
	pc     *webrtc.PeerConnection
	out    *videoOut
	active bool
	closed bool
	wake   chan struct{} // active or pc changed

	key     atomic.Bool // the viewer needs a whole image
	bitrate atomic.Int64
	rtt     atomic.Int64 // nanoseconds
}

// videoOut packs frames for one video connection: numbering and times must go
// on without gaps when the screen is captured again.
type videoOut struct {
	track *webrtc.TrackLocalStaticRTP
	pkt   rtp.Packetizer
	start time.Time
	last  uint32
}

func (o *videoOut) write(au []byte) error {
	ts := uint32(time.Since(o.start) * 90000 / time.Second)
	o.pkt.SkipSamples(ts - o.last)
	o.last = ts
	for _, p := range o.pkt.Packetize(au, 0) {
		if err := o.track.WriteRTP(p); err != nil {
			return err
		}
	}
	return nil
}

func newStreamer(send func([]byte)) *streamer {
	s := &streamer{send: send, wake: make(chan struct{}, 1)}
	s.bitrate.Store(startBitrate)
	go s.loop()
	return s
}

func (s *streamer) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// setActive starts or stops capturing the screen.
func (s *streamer) setActive(on bool) {
	s.mu.Lock()
	s.active = on
	s.mu.Unlock()
	s.key.Store(true)
	s.poke()
}

func (s *streamer) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.reset()
	s.poke()
}

// reset drops the video connection.
func (s *streamer) reset() {
	s.mu.Lock()
	pc := s.pc
	s.pc, s.out = nil, nil
	s.active = false
	s.gen++
	s.mu.Unlock()
	if pc != nil {
		go pc.Close()
	}
}

var h264 = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
	SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	RTCPFeedback: []webrtc.RTCPFeedback{{Type: "ccm", Parameter: "fir"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"}},
}

var newPeerConnection = sync.OnceValues(func() (func() (*webrtc.PeerConnection, error), error) {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: h264, PayloadType: 102}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeRTX, ClockRate: 90000, SDPFmtpLine: "apt=102"}, PayloadType: 103,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	reg := &interceptor.Registry{}
	if err := webrtc.ConfigureNack(m, reg); err != nil {
		return nil, err
	}
	if err := webrtc.ConfigureRTCPReports(reg); err != nil {
		return nil, err
	}
	set := webrtc.SettingEngine{}
	set.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	set.SetICETimeouts(3*time.Second, 8*time.Second, time.Second)
	api := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(reg), webrtc.WithSettingEngine(set))
	return func() (*webrtc.PeerConnection, error) { return api.NewPeerConnection(webrtc.Configuration{}) }, nil
})

// want starts the video connection over: the viewer asked for it.
func (s *streamer) want() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	old := s.pc
	s.gen++
	gen := s.gen
	s.pc, s.out = nil, nil
	s.mu.Unlock()
	go func() {
		if old != nil {
			old.Close()
		}
		if err := s.offer(gen); err != nil {
			logf("video: %v", err)
		}
	}()
}

func (s *streamer) offer(gen uint32) error {
	create, err := newPeerConnection()
	if err != nil {
		return err
	}
	pc, err := create()
	if err != nil {
		return err
	}
	track, err := webrtc.NewTrackLocalStaticRTP(h264, "video", "schermo")
	if err != nil {
		pc.Close()
		return err
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		pc.Close()
		return err
	}
	go s.readRTCP(sender)
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		logf("video: %s", st)
		switch st {
		case webrtc.PeerConnectionStateConnected:
			s.key.Store(true)
			s.poke()
		case webrtc.PeerConnectionStateFailed:
			s.mu.Lock()
			current := s.gen == gen
			s.mu.Unlock()
			if current {
				time.AfterFunc(time.Second, func() {
					s.mu.Lock()
					current := s.gen == gen
					s.mu.Unlock()
					if current {
						s.want()
					}
				})
			}
		}
	})
	o, err := pc.CreateOffer(nil)
	if err != nil {
		pc.Close()
		return err
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(o); err != nil {
		pc.Close()
		return err
	}
	select {
	case <-gathered:
	case <-time.After(3 * time.Second):
	}
	s.mu.Lock()
	if s.gen != gen {
		s.mu.Unlock()
		pc.Close()
		return nil // asked again meanwhile
	}
	s.pc, s.out = pc, &videoOut{
		track: track, start: time.Now(),
		pkt: rtp.NewPacketizerWithOptions(1200, &codecs.H264Payloader{}, rtp.NewRandomSequencer(), 90000),
	}
	s.mu.Unlock()
	s.poke()
	s.send(wbuf{msgVideoOffer}.u32(gen).raw(pc.LocalDescription().SDP))
	return nil
}

func (s *streamer) answer(gen uint32, sdp string) {
	s.mu.Lock()
	pc := s.pc
	if gen != s.gen {
		pc = nil
	}
	s.mu.Unlock()
	if pc == nil {
		return
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sdp}); err != nil {
		logf("video: risposta non valida: %v", err)
	}
}

// readRTCP follows what the viewer reports: images to send again whole, and
// losses, to fit the bitrate to the network.
func (s *streamer) readRTCP(sender *webrtc.RTPSender) {
	best := time.Duration(0)
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		for _, p := range pkts {
			switch p := p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				s.key.Store(true)
			case *rtcp.ReceiverReport:
				if len(p.Reports) == 0 {
					continue
				}
				rtt := s.pathRTT(sender)
				s.rtt.Store(int64(rtt))
				if rtt > 0 && (best == 0 || rtt < best) {
					best = rtt
				}
				lost := float64(p.Reports[0].FractionLost) / 256
				s.bitrate.Store(int64(nextBitrate(int(s.bitrate.Load()), lost, rtt, best)))
			}
		}
	}
}

func (s *streamer) pathRTT(sender *webrtc.RTPSender) time.Duration {
	t := sender.Transport()
	if t == nil || t.ICETransport() == nil {
		return 0
	}
	st, ok := t.ICETransport().GetSelectedCandidatePairStats()
	if !ok {
		return 0
	}
	return time.Duration(st.CurrentRoundTripTime * float64(time.Second))
}

// nextBitrate backs off when packets are lost or start queueing (the round
// trip gets much longer than the best one seen), and climbs back slowly.
func nextBitrate(now int, lost float64, rtt, best time.Duration) int {
	switch {
	case lost > 0.08 || (best > 0 && rtt > best+120*time.Millisecond):
		now = now * 7 / 10
	case lost < 0.02:
		now = now * 11 / 10
	}
	return min(max(now, minBitrate), maxBitrate)
}

func (s *streamer) ready() *videoOut {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active || s.pc == nil || s.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		return nil
	}
	return s.out
}

func (s *streamer) loop() {
	runtime.LockOSThread() // capture and encoder belong to one thread
	done := videoThread()
	defer done()
	for {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		if s.ready() == nil {
			select {
			case <-s.wake:
			case <-time.After(time.Second):
			}
			continue
		}
		if err := s.stream(); err != nil {
			logf("video interrotto: %v", err)
			time.Sleep(300 * time.Millisecond) // the desktop is switching: try again
		}
	}
}

// slowCapture is the name of the fallback capture.
const slowCapture = "GDI"

// videoStats is what the viewer shows next to its own measures.
type videoStats struct {
	Capture string  `json:"capture"`
	Encoder string  `json:"encoder"`
	W       int     `json:"w"`
	H       int     `json:"h"`
	FPS     int     `json:"fps"`
	GrabMs  float64 `json:"grabMs"`           // reading the screen, waiting for news included
	ReadMs  float64 `json:"readMs,omitempty"` // one reading, without waiting (Linux)
	ConvMs  float64 `json:"convMs"`           // copy and color conversion, per frame
	EncMs   float64 `json:"encMs"`
	Mbps    float64 `json:"mbps"`
	Target  float64 `json:"target"`
	RTTMs   float64 `json:"rttMs"`
}

func ms(d time.Duration, n int) float64 {
	return float64(d.Microseconds()/int64(max(n, 1))) / 1000
}

var errSize = errors.New("lo schermo ha cambiato dimensioni")

// stream captures and sends until the main computer stops looking.
func (s *streamer) stream() error {
	scr, err := openScreen()
	if err != nil {
		return err
	}
	defer func() { scr.Close() }()
	var (
		retried, retryIn           = time.Now(), 2 * time.Second
		enc                        videoEncoder
		img                        nv12
		sw, sh                     int // the screen as captured
		start                      = time.Now()
		lastSent, changed, lastLog time.Time
		rate                       int
		cursor                     string
		ps                         paramSets
		st                         videoStats
		conv, encode, grab         time.Duration
		grabbed                    int
		frames, sent               int
		statsAt                    = time.Now()
	)
	defer func() {
		if enc != nil {
			enc.Close()
		}
	}()
	s.key.Store(true)
	w, h := screenSize()
	s.send(wbuf{msgScreen}.i32(int32(w)).i32(int32(h)))
	for {
		video := s.ready()
		if video == nil {
			return nil
		}
		interval := time.Second / 30
		if f, ok := enc.(interface{ Fast() bool }); enc == nil || enc.Hardware() || ok && f.Fast() {
			interval = time.Second / 60
		}
		if d := interval - time.Since(lastSent); d > time.Millisecond && d <= interval {
			time.Sleep(d)
		}
		// Back to the fast capture as soon as Windows allows it. Trying takes
		// a moment: while the screen is still, and less and less often.
		if scr.Name() == slowCapture && time.Since(retried) > retryIn && time.Since(changed) > 150*time.Millisecond {
			if fast, err := reopenFast(); err == nil {
				scr.Close()
				scr = fast
				st.Capture = scr.Name()
				logf("video: di nuovo cattura %s", st.Capture)
			}
			retried, retryIn = time.Now(), min(retryIn*2, 15*time.Second)
		}
		t := time.Now()
		var took time.Duration
		fresh, err := scr.Grab(33*time.Millisecond, func(bgra []byte, stride, w, h int) {
			t0 := time.Now()
			sw, sh = w, h
			img.from(bgra, stride, w, h)
			took = time.Since(t0)
		})
		if err != nil {
			return err
		}
		conv += took
		if fresh {
			grab += time.Since(t) - took
			grabbed++
		}
		if c := cursorName(); c != cursor {
			cursor = c
			s.send(wbuf{msgCursor}.str(c))
		}
		if fresh {
			changed = t
		}
		if img.w == 0 {
			if time.Since(start) > 3*time.Second {
				return errors.New("nessuna immagine dallo schermo")
			}
			continue
		}
		if enc != nil && (st.W != img.w || st.H != img.h) {
			return errSize
		}
		if enc == nil {
			rate = int(s.bitrate.Load())
			if enc, err = openEncoder(img.w, img.h, rate); err != nil {
				return err
			}
			st.W, st.H, st.Capture, st.Encoder = img.w, img.h, scr.Name(), enc.Name()
			logf("video: %dx%d (schermo %dx%d), cattura %s, codifica %s", img.w, img.h, sw, sh, st.Capture, st.Encoder)
		}
		// A still screen is refined for a second, then sent now and then.
		still := time.Since(changed) < time.Second && time.Since(lastSent) > 60*time.Millisecond
		key := s.key.Swap(false)
		if !fresh && !key && !still && time.Since(lastSent) < time.Second {
			continue
		}
		if r := int(s.bitrate.Load()); r > rate*21/20 || r < rate*19/20 {
			rate = r
			enc.SetBitrate(r)
		}
		t0 := time.Now()
		out, err := enc.Encode(img.pix, time.Since(start), key)
		encode += time.Since(t0)
		if err != nil {
			encoderFailed(enc)
			return err
		}
		if key && len(out) == 0 {
			s.key.Store(true)
		}
		lastSent = t
		for _, au := range out {
			au = ps.complete(au)
			if err := video.write(au); err != nil {
				return err
			}
			frames++
			sent += len(au)
		}
		if d := time.Since(statsAt); d >= time.Second {
			st.FPS = int(float64(frames)/d.Seconds() + 0.5)
			st.GrabMs = ms(grab, grabbed)
			if r, ok := scr.(interface{ ReadMs() float64 }); ok {
				st.ReadMs = r.ReadMs()
			}
			st.ConvMs, st.EncMs = ms(conv, frames), ms(encode, frames)
			st.Mbps, st.Target = float64(sent*8)/d.Seconds()/1e6, float64(rate)/1e6
			st.RTTMs = ms(time.Duration(s.rtt.Load()), 1)
			b, _ := json.Marshal(st)
			s.send(append([]byte{msgVideoStats}, b...))
			if time.Since(lastLog) > 10*time.Second {
				lastLog = time.Now()
				logf("video: %s", b)
			}
			grab, grabbed = 0, 0
			conv, encode, frames, sent, statsAt = 0, 0, 0, 0, time.Now()
		}
	}
}

// ---------- H.264 ----------

// paramSets keeps the last SPS and PPS: some encoders send them only once,
// but a viewer needs them with every whole image.
type paramSets struct{ sps, pps []byte }

var startCode = []byte{0, 0, 0, 1}

// nalUnits splits an Annex B stream.
func nalUnits(b []byte) [][]byte {
	var out [][]byte
	from := -1
	for i := 0; i+3 <= len(b); {
		j := bytes.Index(b[i:], startCode[1:])
		if j < 0 {
			break
		}
		if from >= 0 {
			out = append(out, bytes.TrimRight(b[from:i+j], "\x00"))
		}
		from = i + j + 3
		i = from
	}
	if from >= 0 && from < len(b) {
		out = append(out, b[from:])
	}
	return out
}

func (p *paramSets) complete(au []byte) []byte {
	var idr, sps, pps bool
	for _, n := range nalUnits(au) {
		if len(n) == 0 {
			continue
		}
		switch n[0] & 0x1f {
		case 5:
			idr = true
		case 7:
			sps, p.sps = true, append([]byte{}, n...)
		case 8:
			pps, p.pps = true, append([]byte{}, n...)
		}
	}
	if !idr || (sps && pps) || p.sps == nil || p.pps == nil {
		return au
	}
	return bytes.Join([][]byte{nil, p.sps, p.pps, bytes.TrimPrefix(au, startCode)}, startCode)
}

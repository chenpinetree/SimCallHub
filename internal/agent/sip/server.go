package sip

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chenpinetree/SimCallHub/internal/agent/service"
)

// ExtensionConfig configures an individual SIP extension account and its hardware device binding.
type ExtensionConfig struct {
	ID       string `json:"id"`        // Unique internal ID, e.g. "ext_1001"
	Username string `json:"username"`  // SIP extension number, e.g. "1001"
	Password string `json:"password"`  // SIP extension password
	DeviceID string `json:"device_id"` // Bound 4G modem DeviceID (empty = all / default)
	Name     string `json:"name"`      // Optional friendly name, e.g. "主力卡 153", "eSIM Club"
}

// Config configures the embedded SIP PBX extension server.
type Config struct {
	Enabled      bool              `json:"enabled"`
	ListenAddr   string            `json:"listen"`       // e.g. "0.0.0.0:5060"
	PublicIP     string            `json:"public_ip"`    // IP reported in SDP (defaults to local LAN IP)
	Domain       string            `json:"domain"`       // SIP domain/realm (default "SimCallHub")
	Username     string            `json:"username"`     // Default extension username (e.g. "1001")
	Password     string            `json:"password"`     // Extension password
	RTPPortStart int               `json:"rtp_start"`    // Starting RTP port (e.g. 20000)
	RTPPortEnd   int               `json:"rtp_end"`      // Ending RTP port (e.g. 20100)
	RingTimeout  int               `json:"ring_timeout"` // Seconds to ring extensions before letting AI answer (default 20)
	Extensions   []ExtensionConfig `json:"extensions"`   // Multiple extension accounts
}

// DefaultConfig returns recommended SIP server settings.
func DefaultConfig() Config {
	return Config{
		Enabled:      true,
		ListenAddr:   "0.0.0.0:5060",
		Domain:       "SimCallHub",
		Username:     "1001",
		Password:     "12345678",
		RTPPortStart: 20000,
		RTPPortEnd:   20100,
		RingTimeout:  20,
	}
}

// Server provides the SIP VoIP extension gateway for SimCallHub.
type Server struct {
	cfg       Config
	devices   *service.Manager
	registrar *Registrar
	log       *slog.Logger

	conn     *net.UDPConn
	sessions map[string]*CallSession // Call-ID -> session
	sessMu   sync.Mutex

	nextRTPPort int
	usedRTP     map[int]bool
	rtpMu       sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
}

// NewServer creates a new SIP server instance.
func NewServer(cfg Config, devices *service.Manager, log *slog.Logger) *Server {
	if cfg.Domain == "" {
		cfg.Domain = "SimCallHub"
	}
	if cfg.RTPPortStart <= 0 {
		cfg.RTPPortStart = 20000
	}
	if cfg.RTPPortEnd <= cfg.RTPPortStart {
		cfg.RTPPortEnd = cfg.RTPPortStart + 100
	}
	if cfg.RingTimeout < -1 {
		cfg.RingTimeout = 20
	}

	reg := NewRegistrar(cfg.Domain, cfg.Username, cfg.Password)

	// If extensions are configured, register all of them with their device bindings
	if len(cfg.Extensions) > 0 {
		accounts := make(map[string]string)
		devs := make(map[string]string)
		for _, ext := range cfg.Extensions {
			if ext.Username != "" && ext.Password != "" {
				accounts[ext.Username] = ext.Password
				devs[ext.Username] = ext.DeviceID
			}
		}
		reg.SetAccounts(accounts, devs)
	} else if cfg.Username != "" && cfg.Password != "" {
		cfg.Extensions = []ExtensionConfig{
			{
				ID:       "default",
				Username: cfg.Username,
				Password: cfg.Password,
				DeviceID: "",
				Name:     "默认分机",
			},
		}
	}

	return &Server{
		cfg:         cfg,
		devices:     devices,
		registrar:   reg,
		log:         log,
		sessions:    make(map[string]*CallSession),
		nextRTPPort: cfg.RTPPortStart,
		usedRTP:     make(map[int]bool),
	}
}

// ServerStatus describes the runtime state of the SIP server.
type ServerStatus struct {
	Enabled     bool              `json:"enabled"`
	ListenAddr  string            `json:"listen_addr"`
	Domain      string            `json:"domain"`
	Username    string            `json:"username"`
	Password    string            `json:"password"`
	RingTimeout int               `json:"ring_timeout"`
	Extensions  []ExtensionConfig `json:"extensions"`
	Clients     []ClientStatus    `json:"clients"`
}

// configSnapshot returns a thread-safe copy of the server configuration.
func (s *Server) configSnapshot() Config {
	s.sessMu.Lock()
	cfg := s.cfg
	s.sessMu.Unlock()
	return cfg
}

// Status returns current server configuration and connected extensions.
func (s *Server) Status() ServerStatus {
	cfg := s.configSnapshot()

	return ServerStatus{
		Enabled:     cfg.Enabled,
		ListenAddr:  cfg.ListenAddr,
		Domain:      cfg.Domain,
		Username:    cfg.Username,
		Password:    cfg.Password,
		RingTimeout: cfg.RingTimeout,
		Extensions:  cfg.Extensions,
		Clients:     s.registrar.ListActive(),
	}
}

// UpdateConfig updates the username, password and ring timeout dynamically.
func (s *Server) UpdateConfig(username, password string, ringTimeout int) {
	s.sessMu.Lock()
	oldUser := s.cfg.Username
	s.cfg.Username = username
	s.cfg.Password = password
	s.cfg.RingTimeout = ringTimeout
	s.sessMu.Unlock()

	s.registrar.UpdateAccount(oldUser, username, password)
}

// UpdateExtensions updates all extension accounts, bindings and ring timeout dynamically.
func (s *Server) UpdateExtensions(exts []ExtensionConfig, ringTimeout int) {
	s.sessMu.Lock()
	s.cfg.RingTimeout = ringTimeout
	s.cfg.Extensions = exts
	if len(exts) > 0 {
		s.cfg.Username = exts[0].Username
		s.cfg.Password = exts[0].Password
	}
	s.sessMu.Unlock()

	accounts := make(map[string]string)
	devices := make(map[string]string)
	for _, ext := range exts {
		if ext.Username != "" && ext.Password != "" {
			accounts[ext.Username] = ext.Password
			devices[ext.Username] = ext.DeviceID
		}
	}
	s.registrar.SetAccounts(accounts, devices)
}

// Start begins listening on the SIP UDP socket and dispatches incoming messages.
func (s *Server) Start(ctx context.Context) error {
	if !s.cfg.Enabled {
		s.log.Info("sip server is disabled in configuration")
		return nil
	}

	addr, err := net.ResolveUDPAddr("udp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("resolve sip listen addr %s: %w", s.cfg.ListenAddr, err)
	}

	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return fmt.Errorf("listen sip udp on %s: %w", s.cfg.ListenAddr, err)
	}
	s.conn = conn

	s.ctx, s.cancel = context.WithCancel(ctx)

	s.log.Info("sip server started",
		"listen", conn.LocalAddr().String(),
		"extension", s.cfg.Username,
		"domain", s.cfg.Domain,
		"rtp_range", fmt.Sprintf("%d-%d", s.cfg.RTPPortStart, s.cfg.RTPPortEnd))

	go s.listenLoop()
	return nil
}

// Stop gracefully shuts down the SIP server.
func (s *Server) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.conn != nil {
		s.conn.Close()
	}

	s.sessMu.Lock()
	for _, sess := range s.sessions {
		sess.Close()
	}
	s.sessions = make(map[string]*CallSession)
	s.sessMu.Unlock()
}

func (s *Server) allocRTPPort() int {
	s.rtpMu.Lock()
	defer s.rtpMu.Unlock()
	span := (s.cfg.RTPPortEnd - s.cfg.RTPPortStart) / 2
	if span < 1 {
		span = 1
	}
	for i := 0; i < span; i++ {
		port := s.nextRTPPort
		s.nextRTPPort += 2
		if s.nextRTPPort >= s.cfg.RTPPortEnd {
			s.nextRTPPort = s.cfg.RTPPortStart
		}
		if !s.usedRTP[port] {
			s.usedRTP[port] = true
			return port
		}
	}
	port := s.nextRTPPort
	s.nextRTPPort += 2
	if s.nextRTPPort >= s.cfg.RTPPortEnd {
		s.nextRTPPort = s.cfg.RTPPortStart
	}
	return port
}

func (s *Server) releaseRTPPort(port int) {
	if port <= 0 {
		return
	}
	s.rtpMu.Lock()
	delete(s.usedRTP, port)
	s.rtpMu.Unlock()
}

func (s *Server) publicIP(remote net.IP) string {
	if s.cfg.PublicIP != "" {
		return s.cfg.PublicIP
	}
	// Try to find local interface IP routable to client
	if remote != nil && !remote.IsLoopback() {
		if conn, err := net.Dial("udp", remote.String()+":1234"); err == nil {
			defer conn.Close()
			if local, ok := conn.LocalAddr().(*net.UDPAddr); ok {
				return local.IP.String()
			}
		}
	}
	return "127.0.0.1"
}

func (s *Server) send(msg *SIPMessage, to *net.UDPAddr) error {
	raw := []byte(msg.String())
	_, err := s.conn.WriteToUDP(raw, to)
	return err
}

func (s *Server) listenLoop() {
	buf := make([]byte, 4096)
	for {
		select {
		case <-s.ctx.Done():
			return
		default:
			n, from, err := s.conn.ReadFromUDP(buf)
			if err != nil {
				if s.ctx.Err() != nil {
					return
				}
				continue
			}

			packet := make([]byte, n)
			copy(packet, buf[:n])
			go s.handlePacket(packet, from)
		}
	}
}

func (s *Server) handlePacket(data []byte, from *net.UDPAddr) {
	msg, err := ParseSIPMessage(data)
	if err != nil {
		return
	}

	if msg.IsResponse {
		s.handleResponse(msg, from)
	} else {
		s.handleRequest(msg, from)
	}
}

func (s *Server) handleRequest(msg *SIPMessage, from *net.UDPAddr) {
	switch msg.Method {
	case "REGISTER":
		s.handleRegister(msg, from)
	case "INVITE":
		s.handleInvite(msg, from)
	case "ACK":
		s.handleAck(msg, from)
	case "BYE":
		s.handleBye(msg, from)
	case "CANCEL":
		s.handleCancel(msg, from)
	case "OPTIONS":
		s.handleOptions(msg, from)
	default:
		s.replySimple(msg, from, 405, "Method Not Allowed")
	}
}

func (s *Server) replySimple(req *SIPMessage, from *net.UDPAddr, code int, reason string) {
	resp := &SIPMessage{
		IsResponse:   true,
		StatusCode:   code,
		ReasonPhrase: reason,
		Headers: map[string]string{
			"Via":     req.GetHeader("Via"),
			"From":    req.GetHeader("From"),
			"To":      req.GetHeader("To"),
			"Call-ID": req.GetHeader("Call-ID"),
			"CSeq":    req.GetHeader("CSeq"),
		},
	}
	_ = s.send(resp, from)
}

func (s *Server) handleOptions(req *SIPMessage, from *net.UDPAddr) {
	resp := &SIPMessage{
		IsResponse:   true,
		StatusCode:   200,
		ReasonPhrase: "OK",
		Headers: map[string]string{
			"Via":     req.GetHeader("Via"),
			"From":    req.GetHeader("From"),
			"To":      req.GetHeader("To"),
			"Call-ID": req.GetHeader("Call-ID"),
			"CSeq":    req.GetHeader("CSeq"),
			"Allow":   "INVITE, ACK, CANCEL, BYE, OPTIONS, REGISTER",
		},
	}
	_ = s.send(resp, from)
}

func (s *Server) handleRegister(req *SIPMessage, from *net.UDPAddr) {
	username, ok := s.registrar.Authenticate(req)
	if !ok {
		// Challenge with 401
		nonce := s.registrar.GenerateNonce()
		resp := &SIPMessage{
			IsResponse:   true,
			StatusCode:   401,
			ReasonPhrase: "Unauthorized",
			Headers: map[string]string{
				"Via":              req.GetHeader("Via"),
				"From":             req.GetHeader("From"),
				"To":               req.GetHeader("To"),
				"Call-ID":          req.GetHeader("Call-ID"),
				"CSeq":             req.GetHeader("CSeq"),
				"WWW-Authenticate": fmt.Sprintf(`Digest realm="%s", nonce="%s", algorithm=MD5`, s.registrar.Realm(), nonce),
			},
		}
		_ = s.send(resp, from)
		return
	}

	contact := req.GetHeader("Contact")
	expires := ParseExpires(req)
	callID := req.GetHeader("Call-ID")
	userAgent := req.GetHeader("User-Agent")

	s.registrar.Register(username, contact, from, expires, callID, userAgent)
	s.log.Info("sip extension registered", "extension", username, "client", from.String(), "user_agent", userAgent, "expires", expires)

	resp := &SIPMessage{
		IsResponse:   true,
		StatusCode:   200,
		ReasonPhrase: "OK",
		Headers: map[string]string{
			"Via":     req.GetHeader("Via"),
			"From":    req.GetHeader("From"),
			"To":      req.GetHeader("To"),
			"Call-ID": req.GetHeader("Call-ID"),
			"CSeq":    req.GetHeader("CSeq"),
			"Contact": contact,
			"Expires": strconv.Itoa(expires),
		},
	}
	_ = s.send(resp, from)
}

func (s *Server) handleInvite(req *SIPMessage, from *net.UDPAddr) {
	// Client is calling out through the cellular modem
	callerUser, ok := s.registrar.Authenticate(req)
	if !ok {
		nonce := s.registrar.GenerateNonce()
		resp := &SIPMessage{
			IsResponse:   true,
			StatusCode:   401,
			ReasonPhrase: "Unauthorized",
			Headers: map[string]string{
				"Via":              req.GetHeader("Via"),
				"From":             req.GetHeader("From"),
				"To":               req.GetHeader("To"),
				"Call-ID":          req.GetHeader("Call-ID"),
				"CSeq":             req.GetHeader("CSeq"),
				"WWW-Authenticate": fmt.Sprintf(`Digest realm="%s", nonce="%s", algorithm=MD5`, s.registrar.Realm(), nonce),
			},
		}
		_ = s.send(resp, from)
		return
	}

	callID := req.GetHeader("Call-ID")
	dialedNum := ExtractURIUsername(req.URI)

	// Send 100 Trying
	s.replySimple(req, from, 100, "Trying")

	// Find available modem (route to the modem bound to this SIP extension if configured)
	var modems []*service.Service
	if s.devices != nil {
		modems = s.devices.Services()
	}
	if len(modems) == 0 {
		s.replySimple(req, from, 503, "Service Unavailable (No 4G Modem)")
		return
	}

	var modem *service.Service
	boundDeviceID := s.registrar.GetDeviceBinding(callerUser)
	if boundDeviceID != "" {
		for _, m := range modems {
			if m.DeviceID() == boundDeviceID {
				modem = m
				break
			}
		}
		if modem == nil {
			s.log.Warn("bound modem for extension offline or not found, falling back to default", "extension", callerUser, "boundDeviceID", boundDeviceID)
		}
	}
	if modem == nil {
		modem = modems[0]
	}

	sdpInfo, err := ParseSDP(string(req.Body))
	if err != nil || net.ParseIP(sdpInfo.IP) == nil || sdpInfo.Port <= 0 {
		s.replySimple(req, from, 400, "Bad SDP")
		return
	}

	// Prepare RTP stream for this call
	rtpPort := s.allocRTPPort()
	rtpStream, err := NewRTPStream("0.0.0.0", rtpPort)
	if err != nil {
		s.releaseRTPPort(rtpPort)
		s.replySimple(req, from, 500, "Failed to allocate RTP port")
		return
	}

	sess := NewCallSession(callID, DirectionOutbound, modem, s.log)
	sess.CallerNum = ExtractURIUsername(req.GetHeader("From"))
	sess.CalleeNum = dialedNum
	sess.RemoteUser = callerUser
	sess.ClientAddr = from
	sess.RTPStream = rtpStream
	sess.onClose = func() { s.releaseRTPPort(rtpPort) }
	sess.FromHeader = req.GetHeader("From")
	sess.ToHeader = req.GetHeader("To")
	sess.ViaHeader = req.GetHeader("Via")
	sess.CSeq = req.GetHeader("CSeq")
	sess.SetCodec(sdpInfo.PayloadType)

	s.sessMu.Lock()
	s.sessions[callID] = sess
	s.sessMu.Unlock()

	// Send 180 Ringing
	ringing := &SIPMessage{
		IsResponse:   true,
		StatusCode:   180,
		ReasonPhrase: "Ringing",
		Headers: map[string]string{
			"Via":     req.GetHeader("Via"),
			"From":    req.GetHeader("From"),
			"To":      req.GetHeader("To"),
			"Call-ID": callID,
			"CSeq":    req.GetHeader("CSeq"),
		},
	}
	_ = s.send(ringing, from)

	// Dial cellular network in background
	go func() {
		dialCtx, dialCancel := context.WithTimeout(sess.ctx, 30*time.Second)
		defer dialCancel()

		s.log.Info("dialing out through 4G modem", "number", dialedNum, "call_id", callID)
		if err := modem.Dial(dialCtx, dialedNum); err != nil {
			s.log.Error("modem dial failed", "error", err)
			if !sess.IsClosed() {
				s.replySimple(req, from, 503, "Modem Dial Failed: "+err.Error())
			}
			sess.Close()
			s.sessMu.Lock()
			delete(s.sessions, callID)
			s.sessMu.Unlock()
			return
		}

		// If the SIP client sent CANCEL while dialing, do not send 200 OK or start audio.
		if sess.IsClosed() || sess.ctx.Err() != nil {
			return
		}

		cfg := s.configSnapshot()
		// Modem dialing succeeded -> send 200 OK with SDP
		localIP := s.publicIP(from.IP)
		sdpBody := GenerateSDP(localIP, rtpPort)
		toTag := ";tag=" + hex.EncodeToString(randomBytes(4))
		toHeader := req.GetHeader("To") + toTag
		sess.mu.Lock()
		sess.ToHeader = toHeader
		sess.mu.Unlock()

		okResp := &SIPMessage{
			IsResponse:   true,
			StatusCode:   200,
			ReasonPhrase: "OK",
			Headers: map[string]string{
				"Via":            req.GetHeader("Via"),
				"From":           req.GetHeader("From"),
				"To":             toHeader,
				"Call-ID":        callID,
				"CSeq":           req.GetHeader("CSeq"),
				"Contact":        fmt.Sprintf("<sip:%s@%s:%d>", cfg.Username, localIP, addrPort(s.conn.LocalAddr())),
				"Content-Type":   "application/sdp",
				"Content-Length": strconv.Itoa(len(sdpBody)),
			},
			Body: []byte(sdpBody),
		}
		_ = s.send(okResp, from)

		remoteRTP := &net.UDPAddr{IP: net.ParseIP(sdpInfo.IP), Port: sdpInfo.Port}
		sess.StartAudioBridge(rtpStream, remoteRTP)
	}()
}

func (s *Server) handleAck(req *SIPMessage, from *net.UDPAddr) {
	callID := req.GetHeader("Call-ID")
	s.sessMu.Lock()
	sess, ok := s.sessions[callID]
	s.sessMu.Unlock()
	if ok && sess != nil {
		s.log.Info("received ACK for call session", "call_id", callID)
	}
}

func (s *Server) handleBye(req *SIPMessage, from *net.UDPAddr) {
	callID := req.GetHeader("Call-ID")
	s.sessMu.Lock()
	sess, ok := s.sessions[callID]
	delete(s.sessions, callID)
	s.sessMu.Unlock()

	s.replySimple(req, from, 200, "OK")

	if ok && sess != nil {
		s.log.Info("call hung up by SIP client", "call_id", callID)
		sess.Close()
		if sess.ModemSvc != nil {
			go func() {
				hCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = sess.ModemSvc.Hangup(hCtx)
			}()
		}
	}
}

func (s *Server) handleCancel(req *SIPMessage, from *net.UDPAddr) {
	callID := req.GetHeader("Call-ID")
	s.sessMu.Lock()
	sess, ok := s.sessions[callID]
	delete(s.sessions, callID)
	s.sessMu.Unlock()

	s.replySimple(req, from, 200, "OK")
	s.replySimple(req, from, 487, "Request Terminated")

	if ok && sess != nil {
		sess.Close()
		if sess.ModemSvc != nil {
			go func() {
				hCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = sess.ModemSvc.Hangup(hCtx)
			}()
		}
	}
}

func (s *Server) localPort() int {
	if s.conn != nil {
		return addrPort(s.conn.LocalAddr())
	}
	return 5060
}

func (s *Server) cancelTargets(sess *CallSession, exceptAddr string) {
	cfg := s.configSnapshot()
	sess.mu.Lock()
	fromHdr := sess.FromHeader
	targets := append([]*InviteTarget(nil), sess.Targets...)
	sess.mu.Unlock()
	for _, t := range targets {
		if exceptAddr != "" && t.Addr.String() == exceptAddr {
			continue
		}
		sess.mu.Lock()
		rejected := t.Rejected
		sess.mu.Unlock()
		if rejected {
			continue
		}
		cancelMsg := &SIPMessage{
			IsResponse: false,
			Method:     "CANCEL",
			URI:        fmt.Sprintf("sip:%s@%s", t.Username, t.Addr.String()),
			Headers: map[string]string{
				"Via":     fmt.Sprintf("SIP/2.0/UDP %s:%d;branch=%s;rport", s.publicIP(t.Addr.IP), s.localPort(), t.Branch),
				"From":    fromHdr,
				"To":      fmt.Sprintf("<sip:%s@%s>", t.Username, cfg.Domain),
				"Call-ID": sess.CallID,
				"CSeq":    "100 CANCEL",
			},
		}
		_ = s.send(cancelMsg, t.Addr)
	}
}

func (s *Server) sendBye(sess *CallSession) {
	sess.mu.Lock()
	clientAddr := sess.ClientAddr
	user := sess.RemoteUser
	fromHdr, toHdr := sess.FromHeader, sess.ToHeader
	dir := sess.Direction
	sess.mu.Unlock()

	if clientAddr == nil {
		return
	}
	cfg := s.configSnapshot()
	localIP := s.publicIP(clientAddr.IP)
	if user == "" {
		user = cfg.Username
	}
	if dir == DirectionOutbound {
		// In outbound calls, server was the UAS (To), client was UAC (From).
		fromHdr, toHdr = toHdr, fromHdr
	}
	bye := &SIPMessage{
		IsResponse: false,
		Method:     "BYE",
		URI:        fmt.Sprintf("sip:%s@%s", user, clientAddr.String()),
		Headers: map[string]string{
			"Via":     fmt.Sprintf("SIP/2.0/UDP %s:%d;branch=z9hG4bK%s;rport", localIP, s.localPort(), hex.EncodeToString(randomBytes(6))),
			"From":    fromHdr,
			"To":      toHdr,
			"Call-ID": sess.CallID,
			"CSeq":    "200 BYE",
		},
	}
	_ = s.send(bye, sess.ClientAddr)
}

func (s *Server) handleResponse(resp *SIPMessage, from *net.UDPAddr) {
	callID := resp.GetHeader("Call-ID")
	s.sessMu.Lock()
	sess, ok := s.sessions[callID]
	s.sessMu.Unlock()

	if !ok || sess == nil {
		return
	}

	switch {
	case resp.StatusCode == 180:
		s.log.Info("sip extension ringing", "call_id", callID, "client", from.String())
	case resp.StatusCode == 200:
		if sess.IsActive() || sess.IsClosed() {
			return
		}
		cfg := s.configSnapshot()
		// SIP extension answered the incoming call!
		s.log.Info("sip extension answered incoming call!", "call_id", callID, "client", from.String())

		seqNum, _, _ := strings.Cut(strings.TrimSpace(resp.GetHeader("CSeq")), " ")
		if seqNum == "" {
			seqNum = "100"
		}
		remoteUser := ExtractURIUsername(resp.GetHeader("To"))
		if remoteUser == "" {
			remoteUser = cfg.Username
		}

		// Send ACK back to the client
		ack := &SIPMessage{
			IsResponse: false,
			Method:     "ACK",
			URI:        fmt.Sprintf("sip:%s@%s", remoteUser, from.String()),
			Headers: map[string]string{
				"Via":     fmt.Sprintf("SIP/2.0/UDP %s:%d;branch=z9hG4bK%s;rport", s.publicIP(from.IP), s.localPort(), hex.EncodeToString(randomBytes(6))),
				"From":    resp.GetHeader("From"),
				"To":      resp.GetHeader("To"),
				"Call-ID": callID,
				"CSeq":    seqNum + " ACK",
			},
		}
		_ = s.send(ack, from)

		// Cancel any other ringing extensions for this call.
		s.cancelTargets(sess, from.String())

		// Parse SDP answer from extension
		sdpInfo, err := ParseSDP(string(resp.Body))
		remoteIP := net.ParseIP(sdpInfo.IP)
		sess.mu.Lock()
		rtpStream := sess.RTPStream
		sess.mu.Unlock()
		if err == nil && remoteIP != nil && sdpInfo.Port > 0 && rtpStream != nil {
			sess.mu.Lock()
			sess.ClientAddr = from
			sess.RemoteUser = remoteUser
			sess.FromHeader = resp.GetHeader("From")
			sess.ToHeader = resp.GetHeader("To")
			sess.Codec = sdpInfo.PayloadType
			sess.mu.Unlock()
			remoteRTP := &net.UDPAddr{IP: remoteIP, Port: sdpInfo.Port}

			// Answer the cellular modem
			if sess.ModemSvc != nil {
				go func() {
					aCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = sess.ModemSvc.Answer(aCtx)
				}()
			}

			sess.StartAudioBridge(rtpStream, remoteRTP)
		}
	case resp.StatusCode >= 400:
		s.log.Info("sip extension rejected or failed call", "code", resp.StatusCode, "call_id", callID, "client", from.String())
		allRejected := true
		sess.mu.Lock()
		for _, t := range sess.Targets {
			if t.Addr.String() == from.String() {
				t.Rejected = true
			}
			if !t.Rejected {
				allRejected = false
			}
		}
		sess.mu.Unlock()
		if allRejected {
			sess.Close()
			s.sessMu.Lock()
			delete(s.sessions, callID)
			s.sessMu.Unlock()
		}
	}
}

// NotifyCallEvent is triggered when a cellular call state changes (e.g. Ringing, Missed, or Ended).
func (s *Server) NotifyCallEvent(event service.CallEvent) {
	if !s.configSnapshot().Enabled {
		return
	}

	switch event.Kind {
	case service.CallEventRinging:
		if event.Record.Direction == "in" && !event.Repeat {
			s.ringExtensions(event)
		}
	case service.CallEventMissed:
		// Cancel any active ringing sessions for this call
		s.sessMu.Lock()
		var toCancel []*CallSession
		for id, sess := range s.sessions {
			sameDev := sess.ModemSvc == nil || sess.ModemSvc.DeviceID() == event.Record.DeviceID
			sameCall := sess.RecordID == 0 || event.Record.ID == 0 || sess.RecordID == event.Record.ID
			if sess.Direction == DirectionInbound && !sess.IsActive() && sameDev && sameCall {
				toCancel = append(toCancel, sess)
				delete(s.sessions, id)
			}
		}
		s.sessMu.Unlock()
		for _, sess := range toCancel {
			s.cancelTargets(sess, "")
			sess.Close()
		}
	case service.CallEventEnded:
		// Cellular side hung up or rejected: send BYE to active SIP sessions for this call/device.
		s.sessMu.Lock()
		var toEnd []*CallSession
		for id, sess := range s.sessions {
			sameDev := sess.ModemSvc == nil || sess.ModemSvc.DeviceID() == event.Record.DeviceID
			sameCall := sess.RecordID == 0 || event.Record.ID == 0 || sess.RecordID == event.Record.ID
			if sameDev && sameCall {
				toEnd = append(toEnd, sess)
				delete(s.sessions, id)
			}
		}
		s.sessMu.Unlock()
		for _, sess := range toEnd {
			if sess.IsActive() {
				s.sendBye(sess)
			} else if sess.Direction == DirectionInbound {
				s.cancelTargets(sess, "")
			}
			sess.Close()
		}
	}
}

// ringExtensions sends an INVITE with SDP offer to all currently registered SIP clients.
func (s *Server) ringExtensions(event service.CallEvent) {
	cfg := s.configSnapshot()
	caller := event.Record.Number
	if caller == "" {
		caller = "Unknown"
	}

	var modem *service.Service
	if s.devices != nil {
		for _, m := range s.devices.Services() {
			if m.DeviceID() == event.Record.DeviceID {
				modem = m
				break
			}
		}
		if modem == nil && len(s.devices.Services()) > 0 {
			modem = s.devices.Services()[0]
		}
	}

	// 1. RingTimeout == 0: 立即自动切入 AI 接听助手 (分机不振铃)
	if cfg.RingTimeout == 0 {
		s.log.Info("SIP ring timeout is 0 (immediate AI takeover), triggering AI assistant without ringing SIP extensions", "call_id", event.Record.ID, "deviceID", event.Record.DeviceID)
		if modem != nil {
			go func() {
				time.Sleep(300 * time.Millisecond)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = modem.AnswerWithAssistant(ctx)
			}()
		}
		return
	}

	active := s.registrar.GetActiveExtensions()
	if len(active) == 0 {
		s.log.Info("incoming 4G call ringing, but no SIP extensions currently registered")
		return
	}

	callID := hex.EncodeToString(randomBytes(16)) + "@" + cfg.Domain
	rtpPort := s.allocRTPPort()
	rtpStream, err := NewRTPStream("0.0.0.0", rtpPort)
	if err != nil {
		s.releaseRTPPort(rtpPort)
		s.log.Error("failed to allocate RTP stream for inbound call", "error", err)
		return
	}

	sess := NewCallSession(callID, DirectionInbound, modem, s.log)
	sess.RecordID = event.Record.ID
	sess.CallerNum = caller
	sess.RTPStream = rtpStream
	sess.onClose = func() { s.releaseRTPPort(rtpPort) }
	sess.FromHeader = fmt.Sprintf(`"%s" <sip:%s@%s>;tag=%s`, caller, caller, cfg.Domain, hex.EncodeToString(randomBytes(4)))

	// Filter active extensions: only ring those that match this modem DeviceID or have no specific binding
	var targets []*Extension
	for _, ext := range active {
		binding := s.registrar.GetDeviceBinding(ext.Username)
		if binding == "" || binding == event.Record.DeviceID {
			targets = append(targets, ext)
		}
	}
	if len(targets) == 0 {
		targets = active
	}

	for _, ext := range targets {
		sess.Targets = append(sess.Targets, &InviteTarget{
			Username: ext.Username,
			Addr:     ext.Addr,
			Branch:   "z9hG4bK" + hex.EncodeToString(randomBytes(6)),
		})
	}

	s.sessMu.Lock()
	s.sessions[callID] = sess
	s.sessMu.Unlock()

	s.log.Info("ringing registered SIP extensions for incoming call", "caller", caller, "deviceID", event.Record.DeviceID, "targetExtensions", len(targets))

	// Suppress premature assistant pickup asynchronously to avoid deadlocking the Service actor loop!
	if modem != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = modem.SkipAssistant(ctx)
		}()
	}

	for _, t := range sess.Targets {
		localIP := s.publicIP(t.Addr.IP)
		sdpBody := GenerateSDP(localIP, rtpPort)

		invite := &SIPMessage{
			IsResponse: false,
			Method:     "INVITE",
			URI:        fmt.Sprintf("sip:%s@%s", t.Username, t.Addr.String()),
			Headers: map[string]string{
				"Via":            fmt.Sprintf("SIP/2.0/UDP %s:%d;branch=%s;rport", localIP, s.localPort(), t.Branch),
				"From":           sess.FromHeader,
				"To":             fmt.Sprintf("<sip:%s@%s>", t.Username, cfg.Domain),
				"Call-ID":        callID,
				"CSeq":           "100 INVITE",
				"Contact":        fmt.Sprintf("<sip:%s@%s:%d>", cfg.Username, localIP, s.localPort()),
				"Content-Type":   "application/sdp",
				"Content-Length": strconv.Itoa(len(sdpBody)),
			},
			Body: []byte(sdpBody),
		}
		_ = s.send(invite, t.Addr)
	}

	// Watchdog: cancel ringing INVITEs when event.Done closes (e.g. answered on Web/AI) or when RingTimeout expires.
	go func(timeoutSec int) {
		var timerCh <-chan time.Time
		if timeoutSec > 0 {
			timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
			defer timer.Stop()
			timerCh = timer.C
		}
		select {
		case <-timerCh:
			s.sessMu.Lock()
			sessRef, ok := s.sessions[callID]
			if ok && sessRef != nil && !sessRef.IsActive() {
				delete(s.sessions, callID)
			} else {
				ok = false
			}
			s.sessMu.Unlock()

			if ok {
				s.log.Info("SIP ring timeout exceeded, canceling extension invite for AI/voice fallback", "call_id", callID, "timeout_sec", timeoutSec)
				s.cancelTargets(sessRef, "")
				sessRef.Close()
				if modem != nil {
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
						defer cancel()
						_ = modem.AnswerWithAssistant(ctx)
					}()
				}
			}
		case <-event.Done:
			// Call stopped ringing (answered on Web UI / AI or ended); cancel unanswered SIP rings.
			s.sessMu.Lock()
			sessRef, ok := s.sessions[callID]
			if ok && sessRef != nil && !sessRef.IsActive() {
				delete(s.sessions, callID)
			} else {
				ok = false
			}
			s.sessMu.Unlock()
			if ok {
				s.cancelTargets(sessRef, "")
				sessRef.Close()
			}
		case <-sess.ctx.Done():
			return
		}
	}(cfg.RingTimeout)
	// Note: if RingTimeout < 0, timerCh is nil so extensions ring until answered, rejected, or event.Done closes.
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func addrPort(a net.Addr) int {
	if u, ok := a.(*net.UDPAddr); ok {
		return u.Port
	}
	return 5060
}

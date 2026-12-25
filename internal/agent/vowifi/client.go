package vowifi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chenpinetree/SimCallHub/internal/agent/modem"
)

// State describes the live lifecycle state of a device's always-on VoWiFi client.
type State string

const (
	StateDisabled   State = "disabled"
	StateConnecting State = "connecting"
	StateRegistered State = "registered"
	StateError      State = "error"
)

// Config controls the always-on VoWiFi client for one device.
type Config struct {
	Enabled      bool
	EPDG         string
	AKAPrime     bool
	AutoAirplane bool
	SMSC         string
}

// Status is exposed to the Web UI and /api/status for each device.
type Status struct {
	Enabled      bool       `json:"enabled"`
	State        State      `json:"state"`
	EPDGHost     string     `json:"epdgHost,omitempty"`
	EPDGIP       string     `json:"epdgIp,omitempty"`
	IMSIP        string     `json:"imsIp,omitempty"`
	PCSCF        string     `json:"pcscf,omitempty"`
	PhoneNumber  string     `json:"phoneNumber,omitempty"`
	RegisteredAt *time.Time `json:"registeredAt,omitempty"`
	LastError    string     `json:"lastError,omitempty"`
}

// ClientOptions wires the VoWiFi Client into a Service instance.
type ClientOptions struct {
	// WithAT runs a short AT sequence on the device's modem without holding the lock across network waits.
	WithAT func(ctx context.Context, fn func(context.Context, ATRunner) error) error
	// OnSMS is invoked when an incoming SMS-over-IP (RP-DATA) delivers a decoded hex PDU.
	OnSMS func(ctx context.Context, hexPDU string) error
	// OnCallChange is invoked whenever a VoWiFi call starts, rings, answers, or ends.
	OnCallChange func()
	// OnStatus is called whenever Status changes.
	OnStatus func(Status)
	// OnEvent records operational logs.
	OnEvent func(level, text string)
}

// Client maintains a persistent VoWiFi (IKEv2 + ESP + ipsec-3gpp + IMS) session for one SIM.
type Client struct {
	opts ClientOptions

	mu     sync.Mutex
	cfg    Config
	status Status
	cancel context.CancelFunc
	done   chan struct{}

	// Live session fields (protected by sessMu).
	sessMu        sync.RWMutex
	tun           *ESPTunnel
	innerSA       *IPsec3GPPSA
	pcscfIP       net.IP
	pcscfPortS    uint16
	portC         uint16
	portS         uint16
	imsID         IMSIdentity
	associatedURI string
	serviceRoutes []string
	callID        string
	fromTag       string
	cseq          atomic.Int32
	rpRef         atomic.Uint32
	epdgIdx       atomic.Uint32
	secClient     string
	secVerify     string

	// Pending SIP response waiters keyed by Call-ID.
	waitMu  sync.Mutex
	waiters map[string]chan *sipPacket

	// Active voice call state (protected by callMu).
	callMu sync.Mutex
	call   *activeCall
}

// NewClient creates a stopped VoWiFi client. Call ApplyConfig to start or update it.
func NewClient(opts ClientOptions) *Client {
	return &Client{
		opts:    opts,
		status:  Status{State: StateDisabled},
		waiters: make(map[string]chan *sipPacket),
	}
}

// Status returns a snapshot of the current VoWiFi status.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// IsRegistered reports whether IMS VoWiFi is currently registered and ready for SMS/calls.
func (c *Client) IsRegistered() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status.State == StateRegistered
}

// ApplyConfig starts, restarts, or stops the persistent VoWiFi loop to match cfg.
func (c *Client) ApplyConfig(cfg Config) {
	c.mu.Lock()
	same := c.cfg == cfg && (c.cancel != nil) == cfg.Enabled
	if same {
		c.mu.Unlock()
		return
	}
	prevCancel := c.cancel
	prevDone := c.done
	c.cfg = cfg
	c.cancel = nil
	c.done = nil
	if !cfg.Enabled {
		c.status = Status{Enabled: false, State: StateDisabled}
	}
	c.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
		if prevDone != nil {
			<-prevDone
		}
	}

	if !cfg.Enabled {
		c.emitStatus()
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	c.mu.Lock()
	c.cancel = cancel
	c.done = done
	c.status = Status{Enabled: true, State: StateConnecting}
	c.mu.Unlock()
	c.emitStatus()

	go func() {
		defer close(done)
		c.runLoop(ctx, cfg)
	}()
}

// Stop shuts down any active VoWiFi session cleanly.
func (c *Client) Stop() {
	c.ApplyConfig(Config{Enabled: false})
}

func (c *Client) setStatus(fn func(*Status)) {
	c.mu.Lock()
	fn(&c.status)
	st := c.status
	c.mu.Unlock()
	if c.opts.OnStatus != nil {
		c.opts.OnStatus(st)
	}
}

func (c *Client) emitStatus() {
	if c.opts.OnStatus != nil {
		c.opts.OnStatus(c.Status())
	}
}

func (c *Client) event(level, text string) {
	if c.opts.OnEvent != nil {
		c.opts.OnEvent(level, text)
	}
}

var errPlannedRefresh = errors.New("到达 IMS 续期周期，刷新注册")

// runLoop connects, stays registered, refreshes, and reconnects with exponential backoff on failure.
func (c *Client) runLoop(ctx context.Context, cfg Config) {
	backoff := 10 * time.Second
	for ctx.Err() == nil {
		c.setStatus(func(s *Status) {
			s.Enabled = true
			s.State = StateConnecting
		})
		err := c.runOnce(ctx, cfg)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errPlannedRefresh) {
			// Seamless periodic refresh: reconnect immediately without backoff gap or warning.
			backoff = 10 * time.Second
			continue
		}
		errMsg := "连接断开"
		if err != nil {
			errMsg = err.Error()
		}
		c.setStatus(func(s *Status) {
			s.State = StateError
			s.LastError = errMsg
		})
		c.event("warn", "VoWiFi 连接中断，将在 "+backoff.String()+" 后重连："+errMsg)

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, 60*time.Second)
	}
}

// shortSIMBackend executes each USIM/ISIM Authenticate inside a short WithAT burst,
// so the modem is never locked while VoWiFi is waiting on the network.
type shortSIMBackend struct {
	withAT func(context.Context, func(context.Context, ATRunner) error) error
	useISIM bool
}

func (b shortSIMBackend) Authenticate(ctx context.Context, randVal, autn []byte) (AuthResult, error) {
	var res AuthResult
	err := b.withAT(ctx, func(ctx context.Context, at ATRunner) error {
		var ch *USIMAuthenticator
		var err error
		if b.useISIM {
			ch, err = OpenISIM(ctx, at)
		}
		if ch == nil {
			ch, err = OpenUSIM(ctx, at)
		}
		if err != nil {
			return err
		}
		defer ch.Close(ctx)
		res, err = ch.Authenticate(ctx, randVal, autn)
		return err
	})
	return res, err
}

func (c *Client) runOnce(ctx context.Context, cfg Config) error {
	// 1. Read SIM & IMS identities in a short AT burst.
	var simID SIMIdentity
	var imsID IMSIdentity
	err := c.opts.WithAT(ctx, func(ctx context.Context, at ATRunner) error {
		var err error
		simID, err = ReadSIMIdentity(ctx, at)
		if err != nil {
			return err
		}
		imsID = ReadIMSIdentity(ctx, at, simID)
		return nil
	})
	if err != nil {
		return fmt.Errorf("读取 SIM 身份失败: %w", err)
	}

	host := simID.EPDGHost
	if strings.TrimSpace(cfg.EPDG) != "" {
		host = strings.TrimSpace(cfg.EPDG)
	}
	var epdgIP net.IP
	if parsed := net.ParseIP(host); parsed != nil {
		epdgIP = parsed
	} else {
		ips, err := ResolveEPDG(ctx, host)
		if err != nil {
			return err
		}
		idx := int(c.epdgIdx.Add(1)-1) % len(ips)
		epdgIP = ips[idx]
	}

	c.setStatus(func(s *Status) {
		s.EPDGHost = host
		s.EPDGIP = epdgIP.String()
	})

	// 2. Establish IKEv2 + Child SA ESP tunnel.
	sa, err := EstablishTunnel(ctx, ProbeConfig{
		EPDGIP:   epdgIP,
		Identity: simID,
		SIM:      shortSIMBackend{withAT: c.opts.WithAT, useISIM: false},
		UsePrime: cfg.AKAPrime,
		Timeout:  25 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("ePDG 建链失败: %w", err)
	}

	tun, err := NewESPTunnel(sa, func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		// Ignore periodic Router Advertisement ICMPv6 noise.
		if strings.Contains(msg, "ICMPv6 type=134") {
			return
		}
		if strings.HasPrefix(msg, "TCP ") {
			c.event("info", "[VoWiFi] "+msg)
			return
		}
		c.event("warn", "[VoWiFi ESP] "+msg)
	})
	if err != nil {
		_ = sa.Close()
		return err
	}
	defer func() {
		c.clearSession()
		_ = tun.Close()
	}()

	// 3. Complete initial IMS SIP REGISTER (401 + ipsec-3gpp -> 200 OK).
	imsAuth := shortSIMBackend{withAT: c.opts.WithAT, useISIM: imsID.Source == "isim"}
	regCtx, regCancel := context.WithTimeout(ctx, 20*time.Second)
	imsRes, regErr := ProbeIMSRegister(regCtx, tun, imsID, imsAuth, nil)
	regCancel()
	if regErr != nil {
		return fmt.Errorf("IMS 注册失败: %w", regErr)
	}

	// Pick P-CSCF IP & negotiated inner SA from tunnel.
	pcscfIP := pickPCSCF(sa.Result, tun.LocalIP())
	tun.mu.Lock()
	innerSA := tun.inner
	tun.mu.Unlock()
	if innerSA == nil {
		return errors.New("IMS 注册成功但缺少内层 ipsec-3gpp SA")
	}

	phone := extractPhoneNumber(imsRes.AssociatedURIs)
	now := time.Now()

	// Store live session for SendSMS and inbound dispatch.
	c.sessMu.Lock()
	c.tun = tun
	c.innerSA = innerSA
	c.pcscfIP = pcscfIP
	c.pcscfPortS = innerSA.ServerPortS
	c.portC = innerSA.PortC
	c.portS = innerSA.PortS
	c.imsID = imsID
	c.associatedURI = pickPreferredURI(imsRes.AssociatedURIs, imsID.IMPU)
	c.serviceRoutes = imsRes.ServiceRoutes
	c.callID = randomHex(8)
	c.fromTag = randomHex(4)
	c.cseq.Store(10)
	c.secClient = buildSecurityClientHeader(innerSA.ClientSPIC, innerSA.ClientSPIS, innerSA.PortC, innerSA.PortS)
	c.secVerify = imsRes.SecurityServer
	c.sessMu.Unlock()

	c.setStatus(func(s *Status) {
		s.State = StateRegistered
		s.IMSIP = tun.LocalIP().String()
		s.PCSCF = imsRes.PCSCF
		s.PhoneNumber = phone
		s.RegisteredAt = &now
		s.LastError = ""
	})
	c.event("info", fmt.Sprintf("VoWiFi 已注册上线：%s (IMS=%s, 号码=%s)", host, tun.LocalIP(), phone))

	// 4. Maintain NAT-T keepalive, inbound SIP dispatch, and periodic re-registration.
	refreshInterval := 15 * time.Minute
	if imsRes.Expires > 120 {
		half := time.Duration(imsRes.Expires/2) * time.Second
		if half < refreshInterval {
			refreshInterval = half
		}
		if refreshInterval < 3*time.Minute {
			refreshInterval = 3 * time.Minute
		}
	}
	keepaliveTicker := time.NewTicker(20 * time.Second)
	defer keepaliveTicker.Stop()
	refreshTimer := time.NewTimer(refreshInterval)
	defer refreshTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tun.done:
			return errors.New("ESP 隧道已关闭")
		case <-keepaliveTicker.C:
			// RFC 3948 NAT-T keepalive: single 0xFF byte to UDP 4500.
			_, _ = sa.Conn.WriteToUDP([]byte{0xFF}, sa.RemoteAddr)
		case <-refreshTimer.C:
			// Re-run session refresh cleanly without backoff gap.
			return errPlannedRefresh
		case dg := <-tun.udpIn:
			var udpReply func([]byte) error
			if dg.srcPort != 0 && dg.dstPort == innerSA.PortS {
				srcIP, dstPort, srcPort := dg.srcIP, dg.srcPort, dg.dstPort
				udpReply = func(b []byte) error {
					return c.sendRawProtected(tun, innerSA, srcIP, dstPort, srcPort, b)
				}
			}
			c.handleInboundSIP(ctx, dg.payload, udpReply)
		case tm := <-tun.sipTCPIn:
			c.handleInboundSIP(ctx, tm.payload, tm.reply)
		}
	}
}

func (c *Client) clearSession() {
	c.endCallLocked()
	c.sessMu.Lock()
	c.tun = nil
	c.innerSA = nil
	c.sessMu.Unlock()
}

// SendSMS sends one or more SMS-over-IP (3GPP RP-DATA) segments over the live VoWiFi IMS tunnel.
func (c *Client) SendSMS(ctx context.Context, to, text string) error {
	c.sessMu.RLock()
	tun := c.tun
	inner := c.innerSA
	pcscfIP := c.pcscfIP
	pcscfPortS := c.pcscfPortS
	portC := c.portC
	imsID := c.imsID
	prefURI := c.associatedURI
	routes := append([]string(nil), c.serviceRoutes...)
	secVerify := c.secVerify
	c.sessMu.RUnlock()

	if tun == nil || inner == nil {
		return errors.New("VoWiFi 尚未注册，无法发送短信")
	}
	c.mu.Lock()
	smsc := c.cfg.SMSC
	c.mu.Unlock()

	pdus, err := modem.EncodeSubmit(to, text)
	if err != nil {
		return err
	}
	for _, p := range pdus {
		mr := byte(c.rpRef.Add(1))
		rpBody, err := EncodeRPDataMS2Net(mr, smsc, p.Hex)
		if err != nil {
			return err
		}
		callID := randomHex(8)
		tag := randomHex(4)
		cseq := int(c.cseq.Add(1))
		msg := buildSIPMessage(tun.LocalIP(), portC, "sip:"+imsID.Domain, prefURI, routes, secVerify, callID, tag, cseq, "", rpBody)

		waitCh := c.registerWaiter(callID)
		err = c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, msg)
		if err != nil {
			c.unregisterWaiter(callID)
			return fmt.Errorf("发送 VoWiFi SIP MESSAGE 失败: %w", err)
		}

		// Wait for 202 Accepted or 200 OK.
		timer := time.NewTimer(10 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			c.unregisterWaiter(callID)
			return ctx.Err()
		case <-timer.C:
			c.unregisterWaiter(callID)
			return errors.New("等待 VoWiFi 短信回执超时")
		case resp := <-waitCh:
			timer.Stop()
			c.unregisterWaiter(callID)
			if resp.statusCode < 200 || resp.statusCode >= 300 {
				return fmt.Errorf("VoWiFi 短信发送被拒: SIP %d %s", resp.statusCode, resp.statusText)
			}
		}
	}
	return nil
}

type sipPacket struct {
	isResponse bool
	method     string
	statusCode int
	statusText string
	headers    map[string][]string
	body       []byte
	replyFn    func([]byte) error
}

func parseSIPPacket(raw []byte) (*sipPacket, error) {
	s := string(raw)
	head, bodyStr, _ := strings.Cut(s, "\r\n\r\n")
	lines := strings.Split(head, "\r\n")
	if len(lines) == 0 {
		return nil, errors.New("empty SIP packet")
	}
	p := &sipPacket{headers: map[string][]string{}, body: []byte(bodyStr)}
	first := lines[0]
	if strings.HasPrefix(first, "SIP/2.0 ") {
		parts := strings.SplitN(first, " ", 3)
		if len(parts) < 2 {
			return nil, errors.New("malformed SIP response")
		}
		code, err := strconv.Atoi(parts[1])
		if err != nil {
			return nil, err
		}
		p.isResponse = true
		p.statusCode = code
		if len(parts) >= 3 {
			p.statusText = parts[2]
		}
	} else {
		parts := strings.SplitN(first, " ", 3)
		if len(parts) < 2 {
			return nil, errors.New("malformed SIP request")
		}
		p.method = strings.ToUpper(parts[0])
	}
	for _, line := range lines[1:] {
		if k, v, ok := strings.Cut(line, ":"); ok {
			lk := normalizeSIPHeader(strings.ToLower(strings.TrimSpace(k)))
			p.headers[lk] = append(p.headers[lk], strings.TrimSpace(v))
		}
	}
	if clStr := p.first("content-length"); clStr != "" {
		if cl, err := strconv.Atoi(clStr); err == nil && cl >= 0 && cl <= len(p.body) {
			p.body = p.body[:cl]
		}
	}
	return p, nil
}

func (p *sipPacket) first(k string) string {
	vals := p.headers[strings.ToLower(k)]
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func (c *Client) registerWaiter(callID string) chan *sipPacket {
	ch := make(chan *sipPacket, 2)
	c.waitMu.Lock()
	c.waiters[callID] = ch
	c.waitMu.Unlock()
	return ch
}

func (c *Client) unregisterWaiter(callID string) {
	c.waitMu.Lock()
	delete(c.waiters, callID)
	c.waitMu.Unlock()
}

func (c *Client) handleInboundSIP(ctx context.Context, raw []byte, replyFn func([]byte) error) {
	pkt, err := parseSIPPacket(raw)
	if err != nil {
		c.event("warn", fmt.Sprintf("VoWiFi 收到无法解析的 SIP 包 (%dB): %v", len(raw), err))
		return
	}
	pkt.replyFn = replyFn
	if pkt.isResponse {
		callID := pkt.first("call-id")
		c.waitMu.Lock()
		ch := c.waiters[callID]
		c.waitMu.Unlock()
		if ch != nil {
			select {
			case ch <- pkt:
			default:
			}
		} else if pkt.statusCode != 200 && pkt.statusCode != 481 {
			c.event("info", fmt.Sprintf("VoWiFi 收到未匹配会话的 SIP 响应: %d %s", pkt.statusCode, pkt.statusText))
		}
		return
	}

	// Inbound SIP Request from P-CSCF.
	c.sessMu.RLock()
	tun := c.tun
	inner := c.innerSA
	pcscfIP := c.pcscfIP
	pcscfPortS := c.pcscfPortS
	portC := c.portC
	portS := c.portS
	imsID := c.imsID
	prefURI := c.associatedURI
	routes := append([]string(nil), c.serviceRoutes...)
	secVerify := c.secVerify
	c.sessMu.RUnlock()
	if tun == nil || inner == nil {
		return
	}

	switch pkt.method {
	case "INVITE", "BYE", "CANCEL", "ACK", "PRACK", "UPDATE":
		c.handleInboundCallSIP(tun, inner, pcscfIP, pcscfPortS, portC, portS, imsID, pkt)

	case "OPTIONS", "NOTIFY":
		reply := buildSIPReply(200, "OK", pkt)
		_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, reply)

	case "MESSAGE":
		// 1. Immediately acknowledge SIP MESSAGE with 200 OK.
		reply := buildSIPReply(200, "OK", pkt)
		_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, reply)

		// 2. Decode 3GPP SMS-over-IP body if present.
		ct := strings.ToLower(pkt.first("content-type"))
		if !strings.Contains(ct, "application/vnd.3gpp.sms") || len(pkt.body) == 0 {
			c.event("info", fmt.Sprintf("VoWiFi 收到非 3GPP 短信 SIP MESSAGE (ct=%q, %dB, from=%s)", pkt.first("content-type"), len(pkt.body), pkt.first("from")))
			return
		}
		rp, err := DecodeRPMessage(pkt.body)
		if err != nil {
			c.event("warn", "VoWiFi 收到无法解析的 RP-SMS："+err.Error())
			return
		}
		if rp.MTI == rpMTIDataNet2MS {
			c.event("info", fmt.Sprintf("VoWiFi 收到入站 SIP MESSAGE (RP-DATA ref=%d, %dB, from=%s)", rp.Ref, len(pkt.body), pkt.first("from")))
			// Deliver to SimCallHub SMS store & classifier.
			if c.opts.OnSMS != nil {
				if err := c.opts.OnSMS(ctx, rp.HexPDU); err != nil {
					c.event("warn", "VoWiFi 短信入库失败："+err.Error())
				}
			}
			// 3GPP TS 24.341 §5.3.2.4: send RP-ACK back to the IP-SM-GW URI from
			// P-Asserted-Identity (or From) with In-Reply-To set to the RP-DATA Call-ID.
			ackTarget := extractSIPURI(pkt.first("p-asserted-identity"))
			if ackTarget == "" {
				ackTarget = extractSIPURI(pkt.first("from"))
			}
			if ackTarget == "" {
				ackTarget = "sip:" + imsID.Domain
			}
			origCallID := pkt.first("call-id")
			ackCallID := randomHex(8)
			ackBody := EncodeRPAckMS2Net(rp.Ref)
			ackMsg := buildSIPMessage(tun.LocalIP(), portC, ackTarget, prefURI, routes, secVerify, ackCallID, randomHex(4), int(c.cseq.Add(1)), origCallID, ackBody)
			ackWait := c.registerWaiter(ackCallID)
			if err := c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, ackMsg); err != nil {
				c.unregisterWaiter(ackCallID)
				c.event("warn", fmt.Sprintf("VoWiFi 发送 RP-ACK (ref=%d) 失败：%v", rp.Ref, err))
			} else {
				go c.watchRPAckResponse(ackCallID, rp.Ref, ackTarget, ackWait)
			}
		} else if rp.MTI == rpMTIErrorNet2MS {
			c.event("warn", fmt.Sprintf("VoWiFi 收到运营商 RP-ERROR (ref=%d, cause=%d)", rp.Ref, rp.Cause))
		}

	default:
		c.event("info", fmt.Sprintf("VoWiFi 收到未处理的 SIP 请求: %s (%dB)", pkt.method, len(raw)))
	}
}

func (c *Client) sendSIPPacketReply(tun *ESPTunnel, inner *IPsec3GPPSA, dstIP net.IP, dstPort, srcPort uint16, replyFn func([]byte) error, payload []byte) error {
	if replyFn != nil {
		return replyFn(payload)
	}
	return c.sendRawProtected(tun, inner, dstIP, dstPort, srcPort, payload)
}

func (c *Client) sendRawProtected(tun *ESPTunnel, inner *IPsec3GPPSA, dstIP net.IP, dstPort, srcPort uint16, payload []byte) error {
	ipPkt, nextHdr, err := buildTransportESPIPPacket(tun.LocalIP(), srcPort, dstIP, dstPort, inner, inner.nextOutboundSeq(srcPort), payload)
	if err != nil {
		return err
	}
	espPkt, err := EncryptESP(tun.sa.ESPConfig, tun.seqOut.Add(1), nextHdr, ipPkt)
	if err != nil {
		return err
	}
	_, err = tun.sa.Conn.WriteToUDP(espPkt, tun.sa.RemoteAddr)
	return err
}

func buildSIPReply(code int, reason string, req *sipPacket) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "SIP/2.0 %d %s\r\n", code, reason)
	for _, v := range req.headers["via"] {
		fmt.Fprintf(&b, "Via: %s\r\n", v)
	}
	if from := req.first("from"); from != "" {
		fmt.Fprintf(&b, "From: %s\r\n", from)
	}
	if to := req.first("to"); to != "" {
		if !strings.Contains(strings.ToLower(to), ";tag=") {
			to += ";tag=" + randomHex(4)
		}
		fmt.Fprintf(&b, "To: %s\r\n", to)
	}
	if cid := req.first("call-id"); cid != "" {
		fmt.Fprintf(&b, "Call-ID: %s\r\n", cid)
	}
	if cseq := req.first("cseq"); cseq != "" {
		fmt.Fprintf(&b, "CSeq: %s\r\n", cseq)
	}
	fmt.Fprintf(&b, "Content-Length: 0\r\n\r\n")
	return []byte(b.String())
}

func (c *Client) watchRPAckResponse(callID string, ref byte, target string, ch chan *sipPacket) {
	defer c.unregisterWaiter(callID)
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	select {
	case resp := <-ch:
		if resp.statusCode >= 200 && resp.statusCode < 300 {
			c.event("info", fmt.Sprintf("VoWiFi RP-ACK 已确认 (ref=%d, SIP %d %s)", ref, resp.statusCode, resp.statusText))
		} else {
			c.event("warn", fmt.Sprintf("VoWiFi RP-ACK 被拒 (ref=%d, target=%s): SIP %d %s", ref, target, resp.statusCode, resp.statusText))
		}
	case <-timer.C:
		c.event("warn", fmt.Sprintf("VoWiFi 等待 RP-ACK 响应超时 (ref=%d, target=%s)", ref, target))
	}
}

func normalizeSIPHeader(name string) string {
	switch name {
	case "c":
		return "content-type"
	case "l":
		return "content-length"
	case "f":
		return "from"
	case "t":
		return "to"
	case "i":
		return "call-id"
	case "v":
		return "via"
	case "m":
		return "contact"
	default:
		return name
	}
}

func extractSIPURI(header string) string {
	header = strings.TrimSpace(header)
	if header == "" {
		return ""
	}
	if s := strings.IndexByte(header, '<'); s >= 0 {
		if e := strings.IndexByte(header[s+1:], '>'); e >= 0 {
			return strings.TrimSpace(header[s+1 : s+1+e])
		}
	}
	return strings.TrimSpace(strings.SplitN(header, ";", 2)[0])
}

func buildSIPMessage(localIP net.IP, portC uint16, reqURI, prefURI string, serviceRoutes []string, secVerify string, callID, fromTag string, cseq int, inReplyTo string, body []byte) []byte {
	host := formatSIPHost(localIP)
	branch := "z9hG4bK" + randomHex(8)
	var b strings.Builder
	fmt.Fprintf(&b, "MESSAGE %s SIP/2.0\r\n", reqURI)
	fmt.Fprintf(&b, "Via: SIP/2.0/UDP %s:%d;branch=%s\r\n", host, portC, branch)
	fmt.Fprintf(&b, "Max-Forwards: 70\r\n")
	for _, r := range serviceRoutes {
		fmt.Fprintf(&b, "Route: %s\r\n", r)
	}
	fmt.Fprintf(&b, "From: <%s>;tag=%s\r\n", prefURI, fromTag)
	fmt.Fprintf(&b, "To: <%s>\r\n", reqURI)
	fmt.Fprintf(&b, "P-Preferred-Identity: <%s>\r\n", prefURI)
	if inReplyTo != "" {
		fmt.Fprintf(&b, "In-Reply-To: %s\r\n", inReplyTo)
	}
	fmt.Fprintf(&b, "Request-Disposition: no-fork\r\n")
	if secVerify != "" {
		fmt.Fprintf(&b, "Require: sec-agree\r\n")
		fmt.Fprintf(&b, "Proxy-Require: sec-agree\r\n")
		fmt.Fprintf(&b, "Security-Verify: %s\r\n", secVerify)
	}
	fmt.Fprintf(&b, "P-Access-Network-Info: IEEE-802.11\r\n")
	fmt.Fprintf(&b, "Call-ID: %s\r\n", callID)
	fmt.Fprintf(&b, "CSeq: %d MESSAGE\r\n", cseq)
	fmt.Fprintf(&b, "Content-Type: application/vnd.3gpp.sms\r\n")
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(body))
	out := append([]byte(b.String()), body...)
	return out
}

func pickPCSCF(res *TunnelResult, localIP net.IP) net.IP {
	if localIP.To4() == nil && len(res.PCSCFv6) > 0 {
		return res.PCSCFv6[0]
	}
	if len(res.PCSCFv4) > 0 {
		return res.PCSCFv4[0]
	}
	if len(res.PCSCFv6) > 0 {
		return res.PCSCFv6[0]
	}
	return nil
}

var e164Re = regexp.MustCompile(`\+[0-9]{7,15}`)

func extractPhoneNumber(uris []string) string {
	for _, u := range uris {
		if m := e164Re.FindString(u); m != "" {
			return m
		}
	}
	return ""
}

func pickPreferredURI(uris []string, fallback string) string {
	for _, u := range uris {
		u = strings.TrimSpace(u)
		u = strings.TrimPrefix(u, "<")
		u = strings.TrimSuffix(u, ">")
		if strings.HasPrefix(u, "sip:+") {
			return u
		}
	}
	if len(uris) > 0 {
		u := strings.TrimSpace(uris[0])
		return strings.Trim(u, "<>")
	}
	return fallback
}

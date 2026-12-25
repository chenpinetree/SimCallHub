package vowifi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/chenpinetree/SimCallHub/internal/agent/modem"
)

// VoWiFiCallID is the reserved call slot ID used when reporting a VoWiFi call to Service.
const VoWiFiCallID = 99

type activeCall struct {
	incoming     bool
	state        modem.CallState
	number       string
	callID       string
	localTag     string
	remoteTag    string
	remoteURI    string // Request-URI / Contact for in-dialog ACK/BYE
	fromHdr      string
	toHdr        string
	inviteVia    []string
	inviteCSeq   string
	recordRoutes []string
	localRTPPort uint16
	sdpInfo      SDPInfo
	audio        *RTPAudioPort
	replyFn      func([]byte) error
}

// ActiveCall returns the current VoWiFi call as a modem.Call, or nil if idle.
func (c *Client) ActiveCall() *modem.Call {
	c.callMu.Lock()
	defer c.callMu.Unlock()
	if c.call == nil {
		return nil
	}
	return &modem.Call{
		ID:       VoWiFiCallID,
		Incoming: c.call.incoming,
		State:    c.call.state,
		Number:   c.call.number,
	}
}

// HasRingingCall reports whether an incoming VoWiFi call is currently ringing.
func (c *Client) HasRingingCall() bool {
	c.callMu.Lock()
	defer c.callMu.Unlock()
	return c.call != nil && c.call.incoming && c.call.state == modem.CallIncoming
}

// HasCall reports whether any VoWiFi call is active, dialing, or ringing.
func (c *Client) HasCall() bool {
	c.callMu.Lock()
	defer c.callMu.Unlock()
	return c.call != nil
}

// OpenAudio returns the active VoWiFi call's RTP <-> 8kHz PCM audio bridge.
func (c *Client) OpenAudio() (io.ReadWriteCloser, error) {
	c.callMu.Lock()
	defer c.callMu.Unlock()
	if c.call == nil || c.call.audio == nil {
		return nil, errors.New("VoWiFi 通话音频通道未就绪")
	}
	return c.call.audio, nil
}

// SendDTMF sends an RFC 2833 DTMF digit on the active VoWiFi call.
func (c *Client) SendDTMF(key string) error {
	c.callMu.Lock()
	audio := (*RTPAudioPort)(nil)
	if c.call != nil {
		audio = c.call.audio
	}
	c.callMu.Unlock()
	if audio == nil {
		return errors.New("当前没有进行中的 VoWiFi 通话")
	}
	return audio.SendDTMF(key)
}

func (c *Client) notifyCallChange() {
	if c.opts.OnCallChange != nil {
		c.opts.OnCallChange()
	}
}

// Dial places an outgoing VoWiFi call over the live IMS session.
func (c *Client) Dial(ctx context.Context, number string) error {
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
		return errors.New("VoWiFi 尚未注册，无法拨打电话")
	}

	c.callMu.Lock()
	if c.call != nil {
		c.callMu.Unlock()
		return errors.New("已经有一通 VoWiFi 电话在进行中")
	}
	callID := randomHex(8)
	localTag := randomHex(4)
	rtpPort := portS + 10
	targetURI := fmt.Sprintf("sip:%s@%s;user=phone", number, imsID.Domain)
	ac := &activeCall{
		incoming:     false,
		state:        modem.CallDialing,
		number:       number,
		callID:       callID,
		localTag:     localTag,
		remoteURI:    targetURI,
		fromHdr:      fmt.Sprintf("<%s>;tag=%s", prefURI, localTag),
		toHdr:        fmt.Sprintf("<%s>", targetURI),
		localRTPPort: rtpPort,
		audio:        newRTPAudioPort(tun, rtpPort, SDPInfo{PayloadPT: rtpPayloadPCMU, DTMFPT: rtpPayloadDTMF}),
	}
	c.call = ac
	c.callMu.Unlock()

	sdp := buildSDP(tun.LocalIP(), rtpPort, []byte{rtpPayloadPCMU, rtpPayloadPCMA, rtpPayloadDTMF})
	cseq := int(c.cseq.Add(1))
	inv := buildSIPInvite(tun.LocalIP(), portC, portS, targetURI, prefURI, routes, secVerify, callID, localTag, cseq, sdp)

	waitCh := c.registerWaiter(callID)
	if err := c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, inv); err != nil {
		c.unregisterWaiter(callID)
		c.endCallLocked()
		return fmt.Errorf("发送 VoWiFi INVITE 失败: %w", err)
	}
	c.event("info", fmt.Sprintf("VoWiFi 已发送呼叫 INVITE (%dB) -> %s", len(inv), number))
	c.notifyCallChange()

	// Process provisional (100/180/183) and final (200/4xx/5xx/6xx) responses asynchronously with T1 retransmits.
	go c.watchOutgoingInvite(tun, inner, pcscfIP, pcscfPortS, portC, portS, imsID, prefURI, secVerify, ac, cseq, inv, waitCh)
	return nil
}

func (c *Client) watchOutgoingInvite(
	tun *ESPTunnel, inner *IPsec3GPPSA, pcscfIP net.IP, pcscfPortS, portC, portS uint16,
	imsID IMSIdentity, prefURI, secVerify string, ac *activeCall, invCSeq int, invBytes []byte, waitCh chan *sipPacket,
) {
	defer c.unregisterWaiter(ac.callID)
	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	retransmit := time.NewTimer(800 * time.Millisecond)
	defer retransmit.Stop()
	retries := 0
	gotAnyResp := false

	for {
		select {
		case <-tun.done:
			c.endCallLocked()
			return
		case <-retransmit.C:
			if !gotAnyResp && retries < 3 {
				retries++
				c.callMu.Lock()
				stillSame := c.call == ac
				c.callMu.Unlock()
				if !stillSame {
					return
				}
				_ = c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, invBytes)
				retransmit.Reset(time.Duration(1<<retries) * 800 * time.Millisecond)
			}
		case <-timer.C:
			c.event("warn", fmt.Sprintf("VoWiFi 呼叫超时未收到运营商响应（%s，已重发 %d 次）", ac.number, retries))
			_ = c.Hangup(context.Background())
			return
		case resp := <-waitCh:
			gotAnyResp = true
			retransmit.Stop()
			c.callMu.Lock()
			if c.call != ac {
				c.callMu.Unlock()
				return
			}
			if to := resp.first("to"); to != "" {
				ac.toHdr = to
				if _, tag, ok := strings.Cut(to, ";tag="); ok {
					ac.remoteTag = strings.SplitN(tag, ";", 2)[0]
				}
			}
			if ct := extractContactURI(resp.first("contact")); ct != "" {
				ac.remoteURI = ct
			}
			if rrs := resp.headers["record-route"]; len(rrs) > 0 {
				ac.recordRoutes = reverseStrings(rrs)
			}

			switch {
			case resp.statusCode == 100:
				c.callMu.Unlock()

			case resp.statusCode == 180 || resp.statusCode == 183:
				ac.state = modem.CallAlerting
				if len(resp.body) > 0 {
					if sdp, err := parseSDP(string(resp.body)); err == nil && ac.audio != nil {
						ac.sdpInfo = sdp
						ac.audio.UpdateRemote(sdp)
					}
				}
				c.callMu.Unlock()
				c.event("info", fmt.Sprintf("VoWiFi 呼叫进度（%s）：SIP %d %s", ac.number, resp.statusCode, resp.statusText))
				// Send PRACK if carrier requires 100rel.
				if strings.Contains(strings.ToLower(resp.first("require")), "100rel") {
					if rseq := resp.first("rseq"); rseq != "" {
						prack := buildInDialogRequest("PRACK", tun.LocalIP(), portC, ac.remoteURI, ac.fromHdr, ac.toHdr, ac.recordRoutes, secVerify, ac.callID, int(c.cseq.Add(1)), "RAck: "+rseq+" "+resp.first("cseq")+"\r\n")
						_ = c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, prack)
					}
				}
				c.notifyCallChange()

			case resp.statusCode >= 200 && resp.statusCode < 300:
				if len(resp.body) > 0 {
					if sdp, err := parseSDP(string(resp.body)); err == nil && ac.audio != nil {
						ac.sdpInfo = sdp
						ac.audio.UpdateRemote(sdp)
					}
				}
				ac.state = modem.CallActive
				c.callMu.Unlock()
				ack := buildInDialogRequest("ACK", tun.LocalIP(), portC, ac.remoteURI, ac.fromHdr, ac.toHdr, ac.recordRoutes, secVerify, ac.callID, invCSeq, "")
				_ = c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, ack)
				c.event("info", "VoWiFi 通话已接通："+ac.number)
				c.notifyCallChange()
				return

			default:
				// 3xx/4xx/5xx/6xx failure
				c.callMu.Unlock()
				ack := buildInDialogRequest("ACK", tun.LocalIP(), portC, ac.remoteURI, ac.fromHdr, ac.toHdr, ac.recordRoutes, secVerify, ac.callID, invCSeq, "")
				_ = c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, ack)
				c.event("warn", fmt.Sprintf("VoWiFi 拨号失败（%s）：SIP %d %s", ac.number, resp.statusCode, resp.statusText))
				c.endCallLocked()
				return
			}
		}
	}
}

// Answer accepts a ringing incoming VoWiFi call and sends 200 OK with SDP.
func (c *Client) Answer(ctx context.Context) error {
	c.sessMu.RLock()
	tun := c.tun
	inner := c.innerSA
	pcscfIP := c.pcscfIP
	pcscfPortS := c.pcscfPortS
	portC := c.portC
	portS := c.portS
	imsUser := strings.SplitN(c.imsID.IMPI, "@", 2)[0]
	c.sessMu.RUnlock()
	if tun == nil || inner == nil {
		return errors.New("VoWiFi 未连接")
	}

	c.callMu.Lock()
	ac := c.call
	if ac == nil || !ac.incoming || ac.state != modem.CallIncoming {
		c.callMu.Unlock()
		return errors.New("没有正在响铃的 VoWiFi 来电")
	}
	ac.state = modem.CallActive
	if ac.audio == nil {
		ac.audio = newRTPAudioPort(tun, ac.localRTPPort, ac.sdpInfo)
	}
	sdp := buildSDPAnswer(tun.LocalIP(), ac.localRTPPort, []byte{ac.sdpInfo.PayloadPT, rtpPayloadDTMF}, ac.sdpInfo)
	reply := buildInvite200OK(tun.LocalIP(), imsUser, portS, ac, sdp)
	replyFn := ac.replyFn
	c.callMu.Unlock()

	if err := c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, replyFn, reply); err != nil {
		return err
	}
	c.notifyCallChange()
	return nil
}

// Hangup terminates an active/dialing VoWiFi call or rejects a ringing incoming call.
func (c *Client) Hangup(ctx context.Context) error {
	c.sessMu.RLock()
	tun := c.tun
	inner := c.innerSA
	pcscfIP := c.pcscfIP
	pcscfPortS := c.pcscfPortS
	portC := c.portC
	secVerify := c.secVerify
	c.sessMu.RUnlock()

	c.callMu.Lock()
	ac := c.call
	c.callMu.Unlock()
	if ac == nil {
		return nil
	}

	if tun != nil && inner != nil {
		switch {
		case ac.incoming && ac.state == modem.CallIncoming:
			// Reject incoming call with 603 Decline.
			rej := buildInviteReply(603, "Decline", ac)
			_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, ac.replyFn, rej)
		case !ac.incoming && (ac.state == modem.CallDialing || ac.state == modem.CallAlerting):
			// Cancel outgoing call.
			cseqNum, _ := strconv.Atoi(strings.Fields(ac.inviteCSeq)[0])
			if cseqNum == 0 {
				cseqNum = int(c.cseq.Load())
			}
			cancelReq := buildInDialogRequest("CANCEL", tun.LocalIP(), portC, ac.remoteURI, ac.fromHdr, ac.toHdr, nil, secVerify, ac.callID, cseqNum, "")
			_ = c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, cancelReq)
		default:
			// Active call -> send BYE.
			from, to := ac.fromHdr, ac.toHdr
			if ac.incoming {
				from, to = ac.toHdr, ac.fromHdr
			}
			bye := buildInDialogRequest("BYE", tun.LocalIP(), portC, ac.remoteURI, from, to, ac.recordRoutes, secVerify, ac.callID, int(c.cseq.Add(1)), "")
			_ = c.sendRawProtected(tun, inner, pcscfIP, pcscfPortS, portC, bye)
		}
	}
	c.endCallLocked()
	return nil
}

func (c *Client) endCallLocked() {
	c.callMu.Lock()
	ac := c.call
	c.call = nil
	c.callMu.Unlock()
	if ac != nil && ac.audio != nil {
		_ = ac.audio.Close()
	}
	c.notifyCallChange()
}

// handleInboundCallSIP handles INVITE, ACK, BYE, CANCEL, PRACK, UPDATE arriving from P-CSCF.
func (c *Client) handleInboundCallSIP(tun *ESPTunnel, inner *IPsec3GPPSA, pcscfIP net.IP, pcscfPortS, portC, portS uint16, imsID IMSIdentity, pkt *sipPacket) {
	imsUser := strings.SplitN(imsID.IMPI, "@", 2)[0]
	switch pkt.method {
	case "INVITE":
		c.callMu.Lock()
		if c.call != nil {
			c.callMu.Unlock()
			_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, buildSIPReply(486, "Busy Here", pkt))
			return
		}
		sdpInfo, err := parseSDP(string(pkt.body))
		if err != nil {
			c.callMu.Unlock()
			c.event("warn", fmt.Sprintf("VoWiFi 来电 SDP 协商失败：%v（对方提供：%s）", err, extractSDPRtpMaps(string(pkt.body))))
			_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, buildSIPReply(488, "Not Acceptable Here", pkt))
			return
		}
		localTag := randomHex(4)
		toHdr := pkt.first("to")
		if !strings.Contains(strings.ToLower(toHdr), ";tag=") {
			toHdr += ";tag=" + localTag
		}
		caller := extractCallerNumber(pkt.first("p-asserted-identity"), pkt.first("from"))
		rtpPort := portS + 10
		ac := &activeCall{
			incoming:     true,
			state:        modem.CallIncoming,
			number:       caller,
			callID:       pkt.first("call-id"),
			localTag:     localTag,
			remoteURI:    extractContactURI(pkt.first("contact")),
			fromHdr:      pkt.first("from"),
			toHdr:        toHdr,
			inviteVia:    append([]string(nil), pkt.headers["via"]...),
			inviteCSeq:   pkt.first("cseq"),
			recordRoutes: append([]string(nil), pkt.headers["record-route"]...),
			localRTPPort: rtpPort,
			sdpInfo:      sdpInfo,
			audio:        newRTPAudioPort(tun, rtpPort, sdpInfo),
			replyFn:      pkt.replyFn,
		}
		c.call = ac
		c.callMu.Unlock()

		_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, buildInviteReply(100, "Trying", ac))
		require100rel := strings.Contains(strings.ToLower(pkt.first("require")), "100rel")
		_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, buildInviteRinging(tun.LocalIP(), imsUser, portS, ac, require100rel))
		c.event("info", "VoWiFi 来电："+caller)
		c.notifyCallChange()

	case "PRACK":
		_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, buildSIPReply(200, "OK", pkt))

	case "UPDATE":
		var reply []byte
		if len(pkt.body) > 0 {
			if sdpInfo, err := parseSDP(string(pkt.body)); err == nil {
				c.callMu.Lock()
				ac := c.call
				if ac != nil && ac.callID == pkt.first("call-id") {
					ac.sdpInfo = sdpInfo
					if ac.audio != nil {
						ac.audio.UpdateRemote(sdpInfo)
					}
					sdp := buildSDPAnswer(tun.LocalIP(), ac.localRTPPort, []byte{sdpInfo.PayloadPT, rtpPayloadDTMF}, sdpInfo)
					reply = buildSIPReplyWithSDP(200, "OK", pkt, tun.LocalIP(), imsUser, portS, sdp)
				}
				c.callMu.Unlock()
			}
		}
		if reply == nil {
			reply = buildSIPReply(200, "OK", pkt)
		}
		_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, reply)

	case "BYE":
		_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, buildSIPReply(200, "OK", pkt))
		c.callMu.Lock()
		match := c.call != nil && c.call.callID == pkt.first("call-id")
		c.callMu.Unlock()
		if match {
			c.endCallLocked()
		}

	case "CANCEL":
		_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, pkt.replyFn, buildSIPReply(200, "OK", pkt))
		c.callMu.Lock()
		ac := c.call
		match := ac != nil && ac.callID == pkt.first("call-id")
		c.callMu.Unlock()
		if match {
			_ = c.sendSIPPacketReply(tun, inner, pcscfIP, pcscfPortS, portC, ac.replyFn, buildInviteReply(487, "Request Terminated", ac))
			c.endCallLocked()
		}

	case "ACK":
		// Confirmed dialog; nothing to send.
	}
}

func buildSIPInvite(localIP net.IP, portC, portS uint16, targetURI, prefURI string, serviceRoutes []string, secVerify, callID, fromTag string, cseq int, sdp string) []byte {
	host := formatSIPHost(localIP)
	branch := "z9hG4bK" + randomHex(8)
	user := strings.TrimPrefix(strings.SplitN(prefURI, "@", 2)[0], "sip:")
	var b strings.Builder
	fmt.Fprintf(&b, "INVITE %s SIP/2.0\r\n", targetURI)
	fmt.Fprintf(&b, "Via: SIP/2.0/UDP %s:%d;branch=%s\r\n", host, portC, branch)
	fmt.Fprintf(&b, "Max-Forwards: 70\r\n")
	for _, r := range serviceRoutes {
		fmt.Fprintf(&b, "Route: %s\r\n", r)
	}
	fmt.Fprintf(&b, "From: <%s>;tag=%s\r\n", prefURI, fromTag)
	fmt.Fprintf(&b, "To: <%s>\r\n", targetURI)
	fmt.Fprintf(&b, "Contact: <sip:%s@%s:%d>\r\n", user, host, portS)
	fmt.Fprintf(&b, "P-Preferred-Identity: <%s>\r\n", prefURI)
	if secVerify != "" {
		fmt.Fprintf(&b, "Require: sec-agree\r\n")
		fmt.Fprintf(&b, "Proxy-Require: sec-agree\r\n")
		fmt.Fprintf(&b, "Security-Verify: %s\r\n", secVerify)
	}
	fmt.Fprintf(&b, "P-Access-Network-Info: IEEE-802.11;i-wlan-node-id=000000000000\r\n")
	fmt.Fprintf(&b, "Call-ID: %s\r\n", callID)
	fmt.Fprintf(&b, "CSeq: %d INVITE\r\n", cseq)
	fmt.Fprintf(&b, "Content-Type: application/sdp\r\n")
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(sdp))
	b.WriteString(sdp)
	return []byte(b.String())
}

func buildInDialogRequest(method string, localIP net.IP, portC uint16, targetURI, fromHdr, toHdr string, routes []string, secVerify, callID string, cseq int, extraHdrs string) []byte {
	host := formatSIPHost(localIP)
	branch := "z9hG4bK" + randomHex(8)
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s SIP/2.0\r\n", method, targetURI)
	fmt.Fprintf(&b, "Via: SIP/2.0/UDP %s:%d;branch=%s\r\n", host, portC, branch)
	fmt.Fprintf(&b, "Max-Forwards: 70\r\n")
	for _, r := range routes {
		fmt.Fprintf(&b, "Route: %s\r\n", r)
	}
	fmt.Fprintf(&b, "From: %s\r\n", fromHdr)
	fmt.Fprintf(&b, "To: %s\r\n", toHdr)
	if secVerify != "" && method != "ACK" {
		fmt.Fprintf(&b, "Require: sec-agree\r\n")
		fmt.Fprintf(&b, "Proxy-Require: sec-agree\r\n")
		fmt.Fprintf(&b, "Security-Verify: %s\r\n", secVerify)
	}
	fmt.Fprintf(&b, "Call-ID: %s\r\n", callID)
	fmt.Fprintf(&b, "CSeq: %d %s\r\n", cseq, method)
	if extraHdrs != "" {
		b.WriteString(extraHdrs)
	}
	fmt.Fprintf(&b, "Content-Length: 0\r\n\r\n")
	return []byte(b.String())
}

func buildInviteReply(code int, reason string, ac *activeCall) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "SIP/2.0 %d %s\r\n", code, reason)
	for _, v := range ac.inviteVia {
		fmt.Fprintf(&b, "Via: %s\r\n", v)
	}
	fmt.Fprintf(&b, "From: %s\r\n", ac.fromHdr)
	fmt.Fprintf(&b, "To: %s\r\n", ac.toHdr)
	fmt.Fprintf(&b, "Call-ID: %s\r\n", ac.callID)
	fmt.Fprintf(&b, "CSeq: %s\r\n", ac.inviteCSeq)
	fmt.Fprintf(&b, "Content-Length: 0\r\n\r\n")
	return []byte(b.String())
}

func formatContactURI(user string, localIP net.IP, port uint16) string {
	host := formatSIPHost(localIP)
	if user != "" {
		return fmt.Sprintf("sip:%s@%s:%d", user, host, port)
	}
	return fmt.Sprintf("sip:%s:%d", host, port)
}

func buildInvite200OK(localIP net.IP, user string, portS uint16, ac *activeCall, sdp string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "SIP/2.0 200 OK\r\n")
	for _, v := range ac.inviteVia {
		fmt.Fprintf(&b, "Via: %s\r\n", v)
	}
	for _, rr := range ac.recordRoutes {
		fmt.Fprintf(&b, "Record-Route: %s\r\n", rr)
	}
	fmt.Fprintf(&b, "From: %s\r\n", ac.fromHdr)
	fmt.Fprintf(&b, "To: %s\r\n", ac.toHdr)
	fmt.Fprintf(&b, "Contact: <%s>;audio;+g.3gpp.icsi-ref=\"urn%%3Aurn-7%%3A3gpp-service.ims.icsi.mmtel\"\r\n", formatContactURI(user, localIP, portS))
	fmt.Fprintf(&b, "Call-ID: %s\r\n", ac.callID)
	fmt.Fprintf(&b, "CSeq: %s\r\n", ac.inviteCSeq)
	fmt.Fprintf(&b, "Content-Type: application/sdp\r\n")
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(sdp))
	b.WriteString(sdp)
	return []byte(b.String())
}

func buildInviteRinging(localIP net.IP, user string, portS uint16, ac *activeCall, require100rel bool) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "SIP/2.0 180 Ringing\r\n")
	for _, v := range ac.inviteVia {
		fmt.Fprintf(&b, "Via: %s\r\n", v)
	}
	for _, rr := range ac.recordRoutes {
		fmt.Fprintf(&b, "Record-Route: %s\r\n", rr)
	}
	fmt.Fprintf(&b, "From: %s\r\n", ac.fromHdr)
	fmt.Fprintf(&b, "To: %s\r\n", ac.toHdr)
	fmt.Fprintf(&b, "Contact: <%s>;audio;+g.3gpp.icsi-ref=\"urn%%3Aurn-7%%3A3gpp-service.ims.icsi.mmtel\"\r\n", formatContactURI(user, localIP, portS))
	if require100rel {
		fmt.Fprintf(&b, "Require: 100rel\r\n")
		fmt.Fprintf(&b, "RSeq: 1\r\n")
	}
	fmt.Fprintf(&b, "Call-ID: %s\r\n", ac.callID)
	fmt.Fprintf(&b, "CSeq: %s\r\n", ac.inviteCSeq)
	fmt.Fprintf(&b, "Content-Length: 0\r\n\r\n")
	return []byte(b.String())
}

func buildSIPReplyWithSDP(code int, reason string, req *sipPacket, localIP net.IP, user string, portS uint16, sdp string) []byte {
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
	fmt.Fprintf(&b, "Contact: <%s>;audio;+g.3gpp.icsi-ref=\"urn%%3Aurn-7%%3A3gpp-service.ims.icsi.mmtel\"\r\n", formatContactURI(user, localIP, portS))
	if cid := req.first("call-id"); cid != "" {
		fmt.Fprintf(&b, "Call-ID: %s\r\n", cid)
	}
	if cseq := req.first("cseq"); cseq != "" {
		fmt.Fprintf(&b, "CSeq: %s\r\n", cseq)
	}
	fmt.Fprintf(&b, "Content-Type: application/sdp\r\n")
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(sdp))
	b.WriteString(sdp)
	return []byte(b.String())
}

func extractSDPRtpMaps(sdp string) string {
	var codecs []string
	for _, line := range strings.Split(strings.ReplaceAll(sdp, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "a=rtpmap:") {
			codecs = append(codecs, strings.TrimPrefix(line, "a=rtpmap:"))
		}
	}
	if len(codecs) == 0 {
		return "无 rtpmap"
	}
	return strings.Join(codecs, ", ")
}

var sipUserRe = regexp.MustCompile(`(?i)(?:sip|tel):([^@;>]+)`)

func extractCallerNumber(pai, from string) string {
	for _, h := range []string{pai, from} {
		if m := sipUserRe.FindStringSubmatch(h); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func extractContactURI(contact string) string {
	if s := strings.IndexByte(contact, '<'); s >= 0 {
		if e := strings.IndexByte(contact[s+1:], '>'); e >= 0 {
			return strings.TrimSpace(contact[s+1 : s+1+e])
		}
	}
	return strings.TrimSpace(strings.SplitN(contact, ";", 2)[0])
}

func reverseStrings(in []string) []string {
	out := make([]string, len(in))
	for i := range in {
		out[i] = in[len(in)-1-i]
	}
	return out
}

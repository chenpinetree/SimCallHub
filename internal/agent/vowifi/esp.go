package vowifi

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ipProtoIPv4     = 4
	ipProtoTCP      = 6
	ipProtoUDP      = 17
	ipProtoIPv6     = 41
	ipProtoIPv6Frag = 44
	ipProtoESP      = 50
)

// IPsec3GPPSA holds the inner transport-mode ESP parameters negotiated via SIP sec-agree (3GPP TS 33.203).
type IPsec3GPPSA struct {
	ClientSPIC  uint32
	ClientSPIS  uint32
	ServerSPIC  uint32
	ServerSPIS  uint32
	PortC       uint16
	PortS       uint16
	ServerPortC uint16
	ServerPortS uint16
	Alg         string // "hmac-sha-1-96" or "hmac-md5-96"
	EAlg        string // "null" or "aes-cbc"
	IK          []byte
	CK          []byte
	seqOut      atomic.Uint32 // SA1 (UE port-c -> P-CSCF port-s, ServerSPIS)
	seqOutC     atomic.Uint32 // SA4 (UE port-s -> P-CSCF port-c, ServerSPIC)
}

// outboundSPI returns the 3GPP TS 33.203 outbound SPI for traffic originating from srcPort:
// SA4 (ServerSPIC) for UE server port (port-s), SA1 (ServerSPIS) for UE client port (port-c).
func (sa *IPsec3GPPSA) outboundSPI(srcPort uint16) uint32 {
	if srcPort == sa.PortS && sa.PortS != 0 && sa.ServerSPIC != 0 {
		return sa.ServerSPIC
	}
	return sa.ServerSPIS
}

// nextOutboundSeq returns the next independent ESP sequence number for the SA chosen by srcPort.
func (sa *IPsec3GPPSA) nextOutboundSeq(srcPort uint16) uint32 {
	if srcPort == sa.PortS && sa.PortS != 0 && sa.ServerSPIC != 0 {
		return sa.seqOutC.Add(1)
	}
	return sa.seqOut.Add(1)
}

// ESPTunnel provides a pure-Go user-space RFC 4303 ESP tunnel with built-in IPv6/IPv4 UDP framing,
// requiring zero host kernel XFRM/TUN/IPv6 support.
type ESPTunnel struct {
	sa        *EstablishedSA
	localIP   net.IP
	localPort uint16
	seqOut    atomic.Uint32
	logf      func(string, ...any)

	mu       sync.Mutex
	closed   bool
	inner    *IPsec3GPPSA
	udpPorts map[uint16]chan udpDatagram
	udpIn    chan udpDatagram
	sipTCPIn chan tcpMsg
	tcpMgr   *sipTCPManager
	done     chan struct{}
	frag     *ipv6FragReassembler
}

type udpDatagram struct {
	srcIP   net.IP
	srcPort uint16
	dstPort uint16
	payload []byte
}

// NewESPTunnel wraps a live EstablishedSA and starts its inbound ESP/IKEv2 demux loop.
func NewESPTunnel(sa *EstablishedSA, logf func(string, ...any)) (*ESPTunnel, error) {
	if sa == nil || sa.Result == nil {
		return nil, errors.New("nil EstablishedSA")
	}
	var localIP net.IP
	if len(sa.Result.IMSIPv6) > 0 {
		localIP = sa.Result.IMSIPv6[0]
	} else if len(sa.Result.IMSIPv4) > 0 {
		localIP = sa.Result.IMSIPv4[0]
	} else {
		return nil, errors.New("ePDG did not assign an IMS IPv4 or IPv6 address")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var p [2]byte
	_, _ = rand.Read(p[:])
	localPort := uint16(30000) + (binary.BigEndian.Uint16(p[:]) % 20000)

	t := &ESPTunnel{
		sa:        sa,
		localIP:   localIP,
		localPort: localPort,
		logf:      logf,
		udpPorts:  make(map[uint16]chan udpDatagram),
		udpIn:     make(chan udpDatagram, 32),
		sipTCPIn:  make(chan tcpMsg, 32),
		done:      make(chan struct{}),
		frag:      newIPv6FragReassembler(),
	}
	t.tcpMgr = newSIPTCPManager(t.SendTransportTCP, func(msg tcpMsg) {
		select {
		case t.sipTCPIn <- msg:
		default:
		}
	}, logf)
	go t.readLoop()
	return t, nil
}

// LocalIP returns the carrier-assigned IMS IP (IPv6 or IPv4).
func (t *ESPTunnel) LocalIP() net.IP { return t.localIP }

// LocalPort returns the ephemeral local UDP port used inside the ESP tunnel.
func (t *ESPTunnel) LocalPort() uint16 { return t.localPort }

// Close stops the read loop and closes the underlying IKEv2 SA.
func (t *ESPTunnel) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	close(t.done)
	t.mu.Unlock()
	return t.sa.Close()
}

// RegisterUDPPort routes inbound UDP datagrams targeting port (e.g. RTP) to a dedicated channel.
func (t *ESPTunnel) RegisterUDPPort(port uint16) (<-chan udpDatagram, func()) {
	ch := make(chan udpDatagram, 64)
	t.mu.Lock()
	t.udpPorts[port] = ch
	t.mu.Unlock()
	return ch, func() {
		t.mu.Lock()
		if t.udpPorts[port] == ch {
			delete(t.udpPorts, port)
		}
		t.mu.Unlock()
	}
}

// SendRawUDP sends a UDP packet from a specific local port (e.g. RTP) over the outer ESP tunnel.
func (t *ESPTunnel) SendRawUDP(dstIP net.IP, srcPort, dstPort uint16, payload []byte) error {
	ipPkt, nextHdr, err := buildUDPIPPacket(t.localIP, srcPort, dstIP, dstPort, payload)
	if err != nil {
		return err
	}
	espPkt, err := EncryptESP(t.sa.ESPConfig, t.seqOut.Add(1), nextHdr, ipPkt)
	if err != nil {
		return err
	}
	_, err = t.sa.Conn.WriteToUDP(espPkt, t.sa.RemoteAddr)
	return err
}

// SendUDP encapsulates a UDP payload in an IPv6/IPv4 packet, encrypts it with ESP, and sends it to the ePDG.
func (t *ESPTunnel) SendUDP(dstIP net.IP, dstPort uint16, payload []byte) error {
	ipPkt, nextHdr, err := buildUDPIPPacket(t.localIP, t.localPort, dstIP, dstPort, payload)
	if err != nil {
		return err
	}
	seq := t.seqOut.Add(1)
	espPkt, err := EncryptESP(t.sa.ESPConfig, seq, nextHdr, ipPkt)
	if err != nil {
		return err
	}
	_, err = t.sa.Conn.WriteToUDP(espPkt, t.sa.RemoteAddr)
	return err
}

// SendRecvUDP sends a UDP datagram over the ESP tunnel and waits for a UDP reply from dstIP (retransmitting on timeout).
func (t *ESPTunnel) SendRecvUDP(ctx context.Context, dstIP net.IP, dstPort uint16, payload []byte) ([]byte, error) {
	for retry := 0; retry < 3; retry++ {
		if err := t.SendUDP(dstIP, dstPort, payload); err != nil {
			return nil, err
		}
		timer := time.NewTimer(3 * time.Second)
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-t.done:
				timer.Stop()
				return nil, errors.New("ESP tunnel closed")
			case <-timer.C:
				goto nextRetry
			case dg := <-t.udpIn:
				if dg.dstPort == t.localPort && len(dg.payload) > 0 {
					timer.Stop()
					return dg.payload, nil
				}
			}
		}
	nextRetry:
	}
	return nil, fmt.Errorf("timed out waiting for UDP reply from %s:%d over ESP tunnel", dstIP, dstPort)
}

// SetInnerIPsec3GPP installs an inner transport-mode ipsec-3gpp SA for protected IMS SIP traffic.
func (t *ESPTunnel) SetInnerIPsec3GPP(sa *IPsec3GPPSA) {
	t.mu.Lock()
	t.inner = sa
	t.mu.Unlock()
}

// SendRecvIPsec3GPPUDP sends a UDP datagram wrapped in inner transport-mode ESP (ipsec-3gpp)
// inside the outer ePDG ESP tunnel and waits for the reply on portC or portS.
func (t *ESPTunnel) SendRecvIPsec3GPPUDP(ctx context.Context, dstIP net.IP, dstPort uint16, srcPort uint16, payload []byte) ([]byte, error) {
	t.mu.Lock()
	inner := t.inner
	t.mu.Unlock()
	if inner == nil {
		return nil, errors.New("no inner ipsec-3gpp SA installed")
	}
	for retry := 0; retry < 3; retry++ {
		ipPkt, nextHdr, err := buildTransportESPIPPacket(t.localIP, srcPort, dstIP, dstPort, inner, inner.seqOut.Add(1), payload)
		if err != nil {
			return nil, err
		}
		outerSeq := t.seqOut.Add(1)
		espPkt, err := EncryptESP(t.sa.ESPConfig, outerSeq, nextHdr, ipPkt)
		if err != nil {
			return nil, err
		}
		if _, err := t.sa.Conn.WriteToUDP(espPkt, t.sa.RemoteAddr); err != nil {
			return nil, err
		}
		timer := time.NewTimer(3 * time.Second)
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-t.done:
				timer.Stop()
				return nil, errors.New("ESP tunnel closed")
			case <-timer.C:
				goto nextRetry
			case dg := <-t.udpIn:
				if (dg.dstPort == srcPort || dg.dstPort == inner.PortC || dg.dstPort == inner.PortS) && len(dg.payload) > 0 {
					timer.Stop()
					return dg.payload, nil
				}
			}
		}
	nextRetry:
	}
	return nil, fmt.Errorf("timed out waiting for ipsec-3gpp UDP reply from %s:%d", dstIP, dstPort)
}

func (t *ESPTunnel) readLoop() {
	buf := make([]byte, 65535)
	for {
		select {
		case <-t.done:
			return
		default:
		}
		_ = t.sa.Conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := t.sa.Conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		if n < 4 {
			continue
		}
		pkt := append([]byte(nil), buf[:n]...)
		// Non-ESP marker (0x00000000) -> IKEv2 control packet (e.g. DPD INFORMATIONAL).
		if pkt[0] == 0 && pkt[1] == 0 && pkt[2] == 0 && pkt[3] == 0 {
			t.handleIKEControl(pkt[4:])
			continue
		}
		nextHdr, innerIP, err := DecryptESP(t.sa.ESPConfig, pkt)
		if err != nil {
			t.logf("ESP decrypt skipped: %v", err)
			continue
		}
		t.mu.Lock()
		innerSA := t.inner
		t.mu.Unlock()
		dg, ok := parseUDPIPPacketWithTCP(nextHdr, innerIP, innerSA, t.frag, t.tcpMgr, t.logf)
		if !ok {
			continue
		}
		t.mu.Lock()
		portCh := t.udpPorts[dg.dstPort]
		t.mu.Unlock()
		if portCh != nil {
			select {
			case portCh <- dg:
			default:
			}
			continue
		}
		// Only deliver UDP datagrams destined for SIP ports (localPort / PortC / PortS);
		// silently drop trailing RTP/RTCP packets after a call closes.
		isSIPPort := dg.dstPort == t.localPort || (innerSA != nil && (dg.dstPort == innerSA.PortC || dg.dstPort == innerSA.PortS))
		if !isSIPPort {
			continue
		}
		select {
		case t.udpIn <- dg:
		default:
		}
	}
}

func (t *ESPTunnel) handleIKEControl(raw []byte) {
	if len(raw) < 28 {
		return
	}
	exch := raw[18]
	flags := raw[19]
	msgID := binary.BigEndian.Uint32(raw[20:24])
	// Reply to responder-initiated DPD INFORMATIONAL requests.
	if exch == ikeExchInformational && (flags&ikeFlagResponse) == 0 {
		resp, err := marshalEncryptedIKE(t.sa.SPIi, t.sa.SPIr, ikeExchInformational, ikeFlagInitiator|ikeFlagResponse, msgID, t.sa.Suite, t.sa.Keys.skEi, t.sa.Keys.skAi, nil)
		if err == nil {
			_ = sendIKE(t.sa.Conn, t.sa.RemoteAddr, t.sa.UseNATT, resp)
		}
	}
}

// --- RFC 4303 ESP Encrypt / Decrypt ---

func espHash(integID uint16) (func() hash.Hash, int) {
	if integID == integHMACSHA196 {
		return sha1.New, 12
	}
	return sha256.New, 16
}

// EncryptESP builds an RFC 4303 ESP packet (SPI + Seq + IV + AES-CBC + ICV).
func EncryptESP(keys ESPKeys, seq uint32, nextHeader byte, innerIP []byte) ([]byte, error) {
	block, err := aes.NewCipher(keys.EncrOut)
	if err != nil {
		return nil, err
	}
	padLen := aes.BlockSize - ((len(innerIP) + 2) % aes.BlockSize)
	if padLen == aes.BlockSize {
		padLen = 0
	}
	plain := make([]byte, len(innerIP)+padLen+2)
	copy(plain, innerIP)
	// RFC 4303 default sequential padding 1, 2, 3, ...
	for i := 0; i < padLen; i++ {
		plain[len(innerIP)+i] = byte(i + 1)
	}
	plain[len(plain)-2] = byte(padLen)
	plain[len(plain)-1] = nextHeader

	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	ct := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, plain)

	hFn, icvLen := espHash(keys.IntegID)
	out := make([]byte, 8+len(iv)+len(ct)+icvLen)
	binary.BigEndian.PutUint32(out[0:4], keys.RemoteSPI)
	binary.BigEndian.PutUint32(out[4:8], seq)
	copy(out[8:8+len(iv)], iv)
	copy(out[8+len(iv):8+len(iv)+len(ct)], ct)

	mac := hmac.New(hFn, keys.IntegOut)
	mac.Write(out[:len(out)-icvLen])
	copy(out[len(out)-icvLen:], mac.Sum(nil)[:icvLen])
	return out, nil
}

// DecryptESP verifies SPI and ICV, decrypts AES-CBC, and returns (nextHeader, innerIP).
func DecryptESP(keys ESPKeys, pkt []byte) (byte, []byte, error) {
	hFn, icvLen := espHash(keys.IntegID)
	if len(pkt) < 8+aes.BlockSize+aes.BlockSize+icvLen {
		return 0, nil, errors.New("ESP packet too short")
	}
	spi := binary.BigEndian.Uint32(pkt[0:4])
	if spi != keys.LocalSPI {
		return 0, nil, fmt.Errorf("ESP SPI mismatch: got 0x%08x, want 0x%08x", spi, keys.LocalSPI)
	}
	mac := hmac.New(hFn, keys.IntegIn)
	mac.Write(pkt[:len(pkt)-icvLen])
	if !hmac.Equal(mac.Sum(nil)[:icvLen], pkt[len(pkt)-icvLen:]) {
		return 0, nil, errors.New("ESP ICV verification failed")
	}
	iv := pkt[8 : 8+aes.BlockSize]
	ct := pkt[8+aes.BlockSize : len(pkt)-icvLen]
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return 0, nil, errors.New("invalid ESP ciphertext length")
	}
	block, err := aes.NewCipher(keys.EncrIn)
	if err != nil {
		return 0, nil, err
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ct)
	padLen := int(pt[len(pt)-2])
	nextHdr := pt[len(pt)-1]
	if padLen+2 > len(pt) {
		return 0, nil, fmt.Errorf("invalid ESP pad length %d", padLen)
	}
	return nextHdr, pt[:len(pt)-padLen-2], nil
}

// --- Pure-Go IPv6 / IPv4 + UDP Framing ---

func buildUDPIPPacket(srcIP net.IP, srcPort uint16, dstIP net.IP, dstPort uint16, payload []byte) ([]byte, byte, error) {
	udpLen := 8 + len(payload)
	udp := make([]byte, udpLen)
	binary.BigEndian.PutUint16(udp[0:2], srcPort)
	binary.BigEndian.PutUint16(udp[2:4], dstPort)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpLen))
	copy(udp[8:], payload)

	if src4, dst4 := srcIP.To4(), dstIP.To4(); src4 != nil && dst4 != nil {
		// IPv4 (20 bytes)
		totalLen := 20 + udpLen
		ip := make([]byte, totalLen)
		ip[0] = 0x45
		binary.BigEndian.PutUint16(ip[2:4], uint16(totalLen))
		ip[8] = 64 // TTL
		ip[9] = ipProtoUDP
		copy(ip[12:16], src4)
		copy(ip[16:20], dst4)
		binary.BigEndian.PutUint16(ip[10:12], ipChecksum(ip[:20]))
		// UDP checksum (IPv4 pseudo-header)
		cs := udpChecksumV4(src4, dst4, udp)
		binary.BigEndian.PutUint16(udp[6:8], cs)
		copy(ip[20:], udp)
		return ip, ipProtoIPv4, nil
	}

	src16 := srcIP.To16()
	dst16 := dstIP.To16()
	if src16 == nil || dst16 == nil {
		return nil, 0, fmt.Errorf("incompatible src=%v dst=%v IPs", srcIP, dstIP)
	}
	// IPv6 (40 bytes)
	ip := make([]byte, 40+udpLen)
	ip[0] = 0x60 // Version 6
	binary.BigEndian.PutUint16(ip[4:6], uint16(udpLen))
	ip[6] = ipProtoUDP
	ip[7] = 64 // Hop Limit
	copy(ip[8:24], src16)
	copy(ip[24:40], dst16)
	cs := udpChecksumV6(src16, dst16, udp)
	binary.BigEndian.PutUint16(udp[6:8], cs)
	copy(ip[40:], udp)
	return ip, ipProtoIPv6, nil
}

func parseUDPIPPacket(nextHdr byte, ip []byte) (udpDatagram, bool) {
	return parseUDPIPPacketWithInner(nextHdr, ip, nil)
}

func parseUDPIPPacketWithInner(nextHdr byte, ip []byte, inner *IPsec3GPPSA) (udpDatagram, bool) {
	return parseUDPIPPacketWithInnerLog(nextHdr, ip, inner, nil)
}

func parseUDPIPPacketWithInnerLog(nextHdr byte, ip []byte, inner *IPsec3GPPSA, logf func(string, ...any)) (udpDatagram, bool) {
	return parseUDPIPPacketWithFragLog(nextHdr, ip, inner, nil, logf)
}

func parseUDPIPPacketWithFragLog(nextHdr byte, ip []byte, inner *IPsec3GPPSA, frag *ipv6FragReassembler, logf func(string, ...any)) (udpDatagram, bool) {
	return parseUDPIPPacketWithTCP(nextHdr, ip, inner, frag, nil, logf)
}

func parseUDPIPPacketWithTCP(nextHdr byte, ip []byte, inner *IPsec3GPPSA, frag *ipv6FragReassembler, tcpMgr *sipTCPManager, logf func(string, ...any)) (udpDatagram, bool) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	switch nextHdr {
	case ipProtoIPv6:
		if len(ip) < 48 || (ip[0]>>4) != 6 {
			return udpDatagram{}, false
		}
		srcIP := net.IP(append([]byte(nil), ip[8:24]...))
		proto := ip[6]
		body := ip[40:]
		if proto == ipProtoIPv6Frag {
			if frag == nil || len(body) < 8 {
				return udpDatagram{}, false
			}
			reasmProto, reasmBody, complete := frag.add(srcIP, body)
			if !complete {
				return udpDatagram{}, false
			}
			proto = reasmProto
			body = reasmBody
		}
		if proto == ipProtoESP {
			if inner == nil {
				logf("received inner ESP packet (%dB) before SA installed", len(body))
				return udpDatagram{}, false
			}
			var gotSPI uint32
			if len(body) >= 4 {
				gotSPI = binary.BigEndian.Uint32(body[0:4])
			}
			decProto, decBody, err := decryptTransportESP(inner, body)
			if err != nil {
				logf("inner ESP decrypt failed (spi=0x%08x, want 0x%08x/0x%08x): %v", gotSPI, inner.ClientSPIC, inner.ClientSPIS, err)
				return udpDatagram{}, false
			}
			proto = decProto
			body = decBody
		}
		if proto == ipProtoTCP && tcpMgr != nil {
			tcpMgr.handlePacket(srcIP, body)
			return udpDatagram{}, false
		}
		if proto != ipProtoUDP || len(body) < 8 {
			if proto == 58 && len(body) >= 4 {
				logf("inbound ICMPv6 type=%d code=%d (%dB) from %s", body[0], body[1], len(body), srcIP)
			} else {
				logf("ignoring inbound IPv6 proto=%d (%dB) from %s", proto, len(body), srcIP)
			}
			return udpDatagram{}, false
		}
		srcPort := binary.BigEndian.Uint16(body[0:2])
		dstPort := binary.BigEndian.Uint16(body[2:4])
		uLen := int(binary.BigEndian.Uint16(body[4:6]))
		if uLen < 8 || uLen > len(body) {
			return udpDatagram{}, false
		}
		return udpDatagram{srcIP: srcIP, srcPort: srcPort, dstPort: dstPort, payload: append([]byte(nil), body[8:uLen]...)}, true
	case ipProtoIPv4:
		if len(ip) < 28 || (ip[0]>>4) != 4 {
			return udpDatagram{}, false
		}
		ihl := int(ip[0]&0x0F) * 4
		if ihl < 20 || len(ip) < ihl+8 {
			return udpDatagram{}, false
		}
		srcIP := net.IP(append([]byte(nil), ip[12:16]...))
		proto := ip[9]
		body := ip[ihl:]
		if proto == ipProtoESP && inner != nil {
			decProto, decBody, err := decryptTransportESP(inner, body)
			if err != nil {
				logf("inner IPv4 ESP decrypt failed: %v", err)
				return udpDatagram{}, false
			}
			proto = decProto
			body = decBody
		}
		if proto == ipProtoTCP && tcpMgr != nil {
			tcpMgr.handlePacket(srcIP, body)
			return udpDatagram{}, false
		}
		if proto != ipProtoUDP || len(body) < 8 {
			return udpDatagram{}, false
		}
		srcPort := binary.BigEndian.Uint16(body[0:2])
		dstPort := binary.BigEndian.Uint16(body[2:4])
		uLen := int(binary.BigEndian.Uint16(body[4:6]))
		if uLen < 8 || uLen > len(body) {
			return udpDatagram{}, false
		}
		return udpDatagram{srcIP: srcIP, srcPort: srcPort, dstPort: dstPort, payload: append([]byte(nil), body[8:uLen]...)}, true
	default:
		return udpDatagram{}, false
	}
}

// SendTransportTCP wraps a TCP segment (with checksum computed) in inner ipsec-3gpp ESP and outer ePDG ESP.
func (t *ESPTunnel) SendTransportTCP(dstIP net.IP, srcPort, dstPort uint16, tcpSegment []byte) error {
	t.mu.Lock()
	inner := t.inner
	t.mu.Unlock()
	if inner == nil {
		return errors.New("no inner ipsec-3gpp SA for TCP")
	}
	seg := append([]byte(nil), tcpSegment...)
	seg[16], seg[17] = 0, 0
	isV4 := t.localIP.To4() != nil && dstIP.To4() != nil
	if isV4 {
		binary.BigEndian.PutUint16(seg[16:18], tcpChecksumV4(t.localIP.To4(), dstIP.To4(), seg))
	} else {
		binary.BigEndian.PutUint16(seg[16:18], tcpChecksumV6(t.localIP.To16(), dstIP.To16(), seg))
	}
	spi := inner.outboundSPI(srcPort)
	seq := inner.nextOutboundSeq(srcPort)
	ipPkt, nextHdr, err := buildTransportESPPacket(t.localIP, dstIP, inner, spi, seq, ipProtoTCP, seg)
	if err != nil {
		return err
	}
	espPkt, err := EncryptESP(t.sa.ESPConfig, t.seqOut.Add(1), nextHdr, ipPkt)
	if err != nil {
		return err
	}
	_, err = t.sa.Conn.WriteToUDP(espPkt, t.sa.RemoteAddr)
	return err
}

func tcpChecksumV4(src4, dst4, tcp []byte) uint16 {
	pseudo := make([]byte, 12+len(tcp))
	copy(pseudo[0:4], src4)
	copy(pseudo[4:8], dst4)
	pseudo[9] = ipProtoTCP
	binary.BigEndian.PutUint16(pseudo[10:12], uint16(len(tcp)))
	copy(pseudo[12:], tcp)
	return ipChecksum(pseudo)
}

func tcpChecksumV6(src16, dst16, tcp []byte) uint16 {
	pseudo := make([]byte, 40+len(tcp))
	copy(pseudo[0:16], src16)
	copy(pseudo[16:32], dst16)
	binary.BigEndian.PutUint32(pseudo[32:36], uint32(len(tcp)))
	pseudo[39] = ipProtoTCP
	copy(pseudo[40:], tcp)
	return ipChecksum(pseudo)
}

// buildTransportESPIPPacket wraps a UDP segment in 3GPP TS 33.203 transport-mode ESP inside IPv6 or IPv4.
func buildTransportESPIPPacket(srcIP net.IP, srcPort uint16, dstIP net.IP, dstPort uint16, sa *IPsec3GPPSA, seq uint32, payload []byte) ([]byte, byte, error) {
	udpLen := 8 + len(payload)
	udp := make([]byte, udpLen)
	binary.BigEndian.PutUint16(udp[0:2], srcPort)
	binary.BigEndian.PutUint16(udp[2:4], dstPort)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpLen))
	copy(udp[8:], payload)

	if srcIP.To4() != nil && dstIP.To4() != nil {
		binary.BigEndian.PutUint16(udp[6:8], udpChecksumV4(srcIP.To4(), dstIP.To4(), udp))
	} else {
		binary.BigEndian.PutUint16(udp[6:8], udpChecksumV6(srcIP.To16(), dstIP.To16(), udp))
	}
	return buildTransportESPPacket(srcIP, dstIP, sa, sa.outboundSPI(srcPort), seq, ipProtoUDP, udp)
}

func buildTransportESPPacket(srcIP, dstIP net.IP, sa *IPsec3GPPSA, spi, seq uint32, proto byte, transport []byte) ([]byte, byte, error) {
	espBody, err := encryptTransportESPWithSPI(sa, spi, seq, proto, transport)
	if err != nil {
		return nil, 0, err
	}
	if srcIP.To4() != nil && dstIP.To4() != nil {
		totalLen := 20 + len(espBody)
		ip := make([]byte, totalLen)
		ip[0] = 0x45
		binary.BigEndian.PutUint16(ip[2:4], uint16(totalLen))
		ip[8] = 64
		ip[9] = ipProtoESP
		copy(ip[12:16], srcIP.To4())
		copy(ip[16:20], dstIP.To4())
		binary.BigEndian.PutUint16(ip[10:12], ipChecksum(ip[:20]))
		copy(ip[20:], espBody)
		return ip, ipProtoIPv4, nil
	}
	ip := make([]byte, 40+len(espBody))
	ip[0] = 0x60
	binary.BigEndian.PutUint16(ip[4:6], uint16(len(espBody)))
	ip[6] = ipProtoESP
	ip[7] = 64
	copy(ip[8:24], srcIP.To16())
	copy(ip[24:40], dstIP.To16())
	copy(ip[40:], espBody)
	return ip, ipProtoIPv6, nil
}

func ipsec3gppMAC(alg string, ik []byte) (func() hash.Hash, []byte, int) {
	if strings.EqualFold(alg, "hmac-md5-96") {
		key := make([]byte, 16)
		copy(key, ik)
		return md5.New, key, 12
	}
	// 3GPP TS 33.203 Annex H: hmac-sha-1-96 pads 128-bit IK with 32 zero bits to 160 bits.
	key := make([]byte, 20)
	copy(key, ik)
	return sha1.New, key, 12
}

func encryptTransportESP(sa *IPsec3GPPSA, seq uint32, nextHdr byte, inner []byte) ([]byte, error) {
	return encryptTransportESPWithSPI(sa, sa.ServerSPIS, seq, nextHdr, inner)
}

func encryptTransportESPWithSPI(sa *IPsec3GPPSA, spi, seq uint32, nextHdr byte, inner []byte) ([]byte, error) {
	hFn, authKey, icvLen := ipsec3gppMAC(sa.Alg, sa.IK)
	if strings.EqualFold(sa.EAlg, "aes-cbc") {
		block, err := aes.NewCipher(sa.CK)
		if err != nil {
			return nil, err
		}
		padLen := aes.BlockSize - ((len(inner) + 2) % aes.BlockSize)
		if padLen == aes.BlockSize {
			padLen = 0
		}
		plain := make([]byte, len(inner)+padLen+2)
		copy(plain, inner)
		for i := 0; i < padLen; i++ {
			plain[len(inner)+i] = byte(i + 1)
		}
		plain[len(plain)-2] = byte(padLen)
		plain[len(plain)-1] = nextHdr
		iv := make([]byte, aes.BlockSize)
		_, _ = rand.Read(iv)
		ct := make([]byte, len(plain))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, plain)
		out := make([]byte, 8+len(iv)+len(ct)+icvLen)
		binary.BigEndian.PutUint32(out[0:4], spi)
		binary.BigEndian.PutUint32(out[4:8], seq)
		copy(out[8:8+len(iv)], iv)
		copy(out[8+len(iv):8+len(iv)+len(ct)], ct)
		m := hmac.New(hFn, authKey)
		m.Write(out[:len(out)-icvLen])
		copy(out[len(out)-icvLen:], m.Sum(nil)[:icvLen])
		return out, nil
	}

	// ealg=null: 4-byte alignment + 12-byte ICV
	padLen := (4 - ((len(inner) + 2) % 4)) % 4
	out := make([]byte, 8+len(inner)+padLen+2+icvLen)
	binary.BigEndian.PutUint32(out[0:4], spi)
	binary.BigEndian.PutUint32(out[4:8], seq)
	copy(out[8:], inner)
	for i := 0; i < padLen; i++ {
		out[8+len(inner)+i] = byte(i + 1)
	}
	out[8+len(inner)+padLen] = byte(padLen)
	out[8+len(inner)+padLen+1] = nextHdr
	m := hmac.New(hFn, authKey)
	m.Write(out[:len(out)-icvLen])
	copy(out[len(out)-icvLen:], m.Sum(nil)[:icvLen])
	return out, nil
}

func decryptTransportESP(sa *IPsec3GPPSA, pkt []byte) (byte, []byte, error) {
	hFn, authKey, icvLen := ipsec3gppMAC(sa.Alg, sa.IK)
	if len(pkt) < 8+2+icvLen {
		return 0, nil, errors.New("inner ESP too short")
	}
	spi := binary.BigEndian.Uint32(pkt[0:4])
	if spi != sa.ClientSPIC && spi != sa.ClientSPIS {
		return 0, nil, fmt.Errorf("inner ESP SPI 0x%08x mismatch", spi)
	}
	m := hmac.New(hFn, authKey)
	m.Write(pkt[:len(pkt)-icvLen])
	if !hmac.Equal(m.Sum(nil)[:icvLen], pkt[len(pkt)-icvLen:]) {
		return 0, nil, errors.New("inner ESP ICV failed")
	}
	if strings.EqualFold(sa.EAlg, "aes-cbc") {
		if len(pkt) < 8+aes.BlockSize+aes.BlockSize+icvLen {
			return 0, nil, errors.New("inner AES ESP too short")
		}
		block, err := aes.NewCipher(sa.CK)
		if err != nil {
			return 0, nil, err
		}
		iv := pkt[8 : 8+aes.BlockSize]
		ct := pkt[8+aes.BlockSize : len(pkt)-icvLen]
		if len(ct)%aes.BlockSize != 0 {
			return 0, nil, errors.New("invalid inner AES ciphertext length")
		}
		pt := make([]byte, len(ct))
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ct)
		padLen := int(pt[len(pt)-2])
		nextHdr := pt[len(pt)-1]
		if padLen+2 > len(pt) {
			return 0, nil, errors.New("invalid inner AES pad")
		}
		return nextHdr, pt[:len(pt)-padLen-2], nil
	}
	plain := pkt[8 : len(pkt)-icvLen]
	padLen := int(plain[len(plain)-2])
	nextHdr := plain[len(plain)-1]
	if padLen+2 > len(plain) {
		return 0, nil, errors.New("invalid inner NULL pad")
	}
	return nextHdr, plain[:len(plain)-padLen-2], nil
}

func ipChecksum(data []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(data); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(data[i : i+2]))
	}
	if len(data)%2 == 1 {
		sum += uint32(data[len(data)-1]) << 8
	}
	for sum > 0xFFFF {
		sum = (sum & 0xFFFF) + (sum >> 16)
	}
	return ^uint16(sum)
}

func udpChecksumV4(src4, dst4, udp []byte) uint16 {
	pseudo := make([]byte, 12+len(udp))
	copy(pseudo[0:4], src4)
	copy(pseudo[4:8], dst4)
	pseudo[9] = ipProtoUDP
	binary.BigEndian.PutUint16(pseudo[10:12], uint16(len(udp)))
	copy(pseudo[12:], udp)
	cs := ipChecksum(pseudo)
	if cs == 0 {
		return 0xFFFF
	}
	return cs
}

func udpChecksumV6(src16, dst16, udp []byte) uint16 {
	pseudo := make([]byte, 40+len(udp))
	copy(pseudo[0:16], src16)
	copy(pseudo[16:32], dst16)
	binary.BigEndian.PutUint32(pseudo[32:36], uint32(len(udp)))
	pseudo[39] = ipProtoUDP
	copy(pseudo[40:], udp)
	cs := ipChecksum(pseudo)
	if cs == 0 {
		return 0xFFFF
	}
	return cs
}

type ipv6FragKey struct {
	src [16]byte
	id  uint32
}

type ipv6FragEntry struct {
	nextHdr  byte
	totalLen int
	created  time.Time
	chunks   map[int][]byte
}

type ipv6FragReassembler struct {
	mu      sync.Mutex
	entries map[ipv6FragKey]*ipv6FragEntry
}

func newIPv6FragReassembler() *ipv6FragReassembler {
	return &ipv6FragReassembler{entries: make(map[ipv6FragKey]*ipv6FragEntry)}
}

func (r *ipv6FragReassembler) add(srcIP net.IP, fragHdrAndPayload []byte) (byte, []byte, bool) {
	if len(fragHdrAndPayload) < 8 {
		return 0, nil, false
	}
	nextHdr := fragHdrAndPayload[0]
	offFlags := binary.BigEndian.Uint16(fragHdrAndPayload[2:4])
	offset := int(offFlags&0xFFF8) // 8-octet units * 8
	more := (offFlags & 0x0001) != 0
	fragID := binary.BigEndian.Uint32(fragHdrAndPayload[4:8])
	data := fragHdrAndPayload[8:]
	if len(data) == 0 && more {
		return 0, nil, false
	}

	var k ipv6FragKey
	copy(k.src[:], srcIP.To16())
	k.id = fragID

	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for ek, ev := range r.entries {
		if now.Sub(ev.created) > 10*time.Second {
			delete(r.entries, ek)
		}
	}
	if len(r.entries) > 16 {
		for ek := range r.entries {
			delete(r.entries, ek)
			break
		}
	}
	e := r.entries[k]
	if e == nil {
		e = &ipv6FragEntry{created: now, chunks: make(map[int][]byte)}
		r.entries[k] = e
	}
	if offset == 0 {
		e.nextHdr = nextHdr
	}
	e.chunks[offset] = append([]byte(nil), data...)
	if !more {
		e.totalLen = offset + len(data)
	}
	if e.totalLen <= 0 {
		return 0, nil, false
	}
	out := make([]byte, e.totalLen)
	covered := make([]bool, e.totalLen)
	for off, ch := range e.chunks {
		if off >= e.totalLen {
			continue
		}
		end := off + len(ch)
		if end > e.totalLen {
			end = e.totalLen
		}
		copy(out[off:end], ch[:end-off])
		for i := off; i < end; i++ {
			covered[i] = true
		}
	}
	for _, ok := range covered {
		if !ok {
			return 0, nil, false
		}
	}
	nh := e.nextHdr
	delete(r.entries, k)
	return nh, out, true
}

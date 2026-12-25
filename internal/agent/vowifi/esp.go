package vowifi

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ipProtoIPv4 = 4
	ipProtoTCP  = 6
	ipProtoUDP  = 17
	ipProtoIPv6 = 41
)

// ESPTunnel provides a pure-Go user-space RFC 4303 ESP tunnel with built-in IPv6/IPv4 UDP framing,
// requiring zero host kernel XFRM/TUN/IPv6 support.
type ESPTunnel struct {
	sa        *EstablishedSA
	localIP   net.IP
	localPort uint16
	seqOut    atomic.Uint32
	logf      func(string, ...any)

	mu     sync.Mutex
	closed bool
	udpIn  chan udpDatagram
	done   chan struct{}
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
		udpIn:     make(chan udpDatagram, 32),
		done:      make(chan struct{}),
	}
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
		dg, ok := parseUDPIPPacket(nextHdr, innerIP)
		if !ok {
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
	switch nextHdr {
	case ipProtoIPv6:
		if len(ip) < 48 || (ip[0]>>4) != 6 || ip[6] != ipProtoUDP {
			return udpDatagram{}, false
		}
		srcIP := net.IP(append([]byte(nil), ip[8:24]...))
		udp := ip[40:]
		srcPort := binary.BigEndian.Uint16(udp[0:2])
		dstPort := binary.BigEndian.Uint16(udp[2:4])
		uLen := int(binary.BigEndian.Uint16(udp[4:6]))
		if uLen < 8 || uLen > len(udp) {
			return udpDatagram{}, false
		}
		return udpDatagram{srcIP: srcIP, srcPort: srcPort, dstPort: dstPort, payload: append([]byte(nil), udp[8:uLen]...)}, true
	case ipProtoIPv4:
		if len(ip) < 28 || (ip[0]>>4) != 4 || ip[9] != ipProtoUDP {
			return udpDatagram{}, false
		}
		ihl := int(ip[0]&0x0F) * 4
		if ihl < 20 || len(ip) < ihl+8 {
			return udpDatagram{}, false
		}
		srcIP := net.IP(append([]byte(nil), ip[12:16]...))
		udp := ip[ihl:]
		srcPort := binary.BigEndian.Uint16(udp[0:2])
		dstPort := binary.BigEndian.Uint16(udp[2:4])
		uLen := int(binary.BigEndian.Uint16(udp[4:6]))
		if uLen < 8 || uLen > len(udp) {
			return udpDatagram{}, false
		}
		return udpDatagram{srcIP: srcIP, srcPort: srcPort, dstPort: dstPort, payload: append([]byte(nil), udp[8:uLen]...)}, true
	default:
		return udpDatagram{}, false
	}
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

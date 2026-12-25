package vowifi

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	rtpPayloadPCMU = 0
	rtpPayloadPCMA = 8
	rtpPayloadDTMF = 101
)

// SDPInfo holds the parsed remote RTP endpoint and negotiated audio codec.
type SDPInfo struct {
	RemoteIP   net.IP
	RemotePort uint16
	Proto      string // "RTP/AVP" or "RTP/AVPF"
	PayloadPT  byte   // 0 (PCMU) or 8 (PCMA)
	DTMFPT     byte   // 101 if telephone-event supported, 0 otherwise
	HasQoS     bool   // true if remote offer included 3GPP QoS preconditions (a=curr:qos)
}

// buildSDP generates an IMS audio SDP Offer for G.711 PCMU/PCMA + RFC 2833 DTMF.
func buildSDP(localIP net.IP, rtpPort uint16, codecs []byte) string {
	return buildSDPAnswer(localIP, rtpPort, codecs, SDPInfo{Proto: "RTP/AVP"})
}

// buildSDPAnswer generates an IMS audio SDP Answer matching the remote offer's transport profile and QoS attributes.
func buildSDPAnswer(localIP net.IP, rtpPort uint16, codecs []byte, remote SDPInfo) string {
	addrType := "IP6"
	if localIP.To4() != nil {
		addrType = "IP4"
	}
	proto := remote.Proto
	if proto == "" {
		proto = "RTP/AVP"
	}
	if len(codecs) == 0 {
		codecs = []byte{rtpPayloadPCMU, rtpPayloadPCMA, rtpPayloadDTMF}
	}
	ptStrs := make([]string, len(codecs))
	for i, c := range codecs {
		ptStrs[i] = strconv.Itoa(int(c))
	}
	sessID := time.Now().Unix()
	var b strings.Builder
	fmt.Fprintf(&b, "v=0\r\n")
	fmt.Fprintf(&b, "o=- %d %d IN %s %s\r\n", sessID, sessID, addrType, localIP.String())
	fmt.Fprintf(&b, "s=-\r\n")
	fmt.Fprintf(&b, "c=IN %s %s\r\n", addrType, localIP.String())
	fmt.Fprintf(&b, "t=0 0\r\n")
	fmt.Fprintf(&b, "m=audio %d %s %s\r\n", rtpPort, proto, strings.Join(ptStrs, " "))
	for _, c := range codecs {
		switch c {
		case rtpPayloadPCMU:
			fmt.Fprintf(&b, "a=rtpmap:0 PCMU/8000\r\n")
		case rtpPayloadPCMA:
			fmt.Fprintf(&b, "a=rtpmap:8 PCMA/8000\r\n")
		case rtpPayloadDTMF:
			fmt.Fprintf(&b, "a=rtpmap:101 telephone-event/8000\r\n")
			fmt.Fprintf(&b, "a=fmtp:101 0-15\r\n")
		}
	}
	if remote.HasQoS {
		fmt.Fprintf(&b, "a=curr:qos local sendrecv\r\n")
		fmt.Fprintf(&b, "a=curr:qos remote sendrecv\r\n")
		fmt.Fprintf(&b, "a=des:qos mandatory local sendrecv\r\n")
		fmt.Fprintf(&b, "a=des:qos none remote sendrecv\r\n")
	}
	fmt.Fprintf(&b, "a=ptime:20\r\n")
	fmt.Fprintf(&b, "a=sendrecv\r\n")
	return b.String()
}

// parseSDP extracts remote IP, audio port, and best G.711 payload type from an SDP body.
func parseSDP(sdp string) (SDPInfo, error) {
	var info SDPInfo
	var audioPTs []byte
	inAudio := false
	for _, line := range strings.Split(strings.ReplaceAll(sdp, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "c=IN "):
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				ipStr := strings.SplitN(fields[2], "/", 2)[0]
				if ip := net.ParseIP(ipStr); ip != nil && (info.RemoteIP == nil || inAudio) {
					info.RemoteIP = ip
				}
			}
		case strings.HasPrefix(line, "m="):
			inAudio = strings.HasPrefix(line, "m=audio ")
			if inAudio {
				fields := strings.Fields(line)
				if len(fields) >= 4 {
					if p, err := strconv.Atoi(fields[1]); err == nil && p > 0 {
						info.RemotePort = uint16(p)
					}
					info.Proto = fields[2]
					for _, f := range fields[3:] {
						if pt, err := strconv.Atoi(f); err == nil && pt >= 0 && pt <= 127 {
							audioPTs = append(audioPTs, byte(pt))
						}
					}
				}
			}
		case inAudio && strings.HasPrefix(line, "a=curr:qos"):
			info.HasQoS = true
		case inAudio && strings.HasPrefix(line, "a=rtpmap:"):
			rest := strings.TrimPrefix(line, "a=rtpmap:")
			ptStr, codec, ok := strings.Cut(rest, " ")
			if ok && strings.HasPrefix(strings.ToLower(codec), "telephone-event/8000") {
				if pt, err := strconv.Atoi(ptStr); err == nil {
					info.DTMFPT = byte(pt)
				}
			}
		}
	}
	if info.RemoteIP == nil || info.RemotePort == 0 {
		return info, errors.New("SDP missing remote audio IP or port")
	}
	hasPCMU, hasPCMA := false, false
	for _, pt := range audioPTs {
		if pt == rtpPayloadPCMU {
			hasPCMU = true
		} else if pt == rtpPayloadPCMA {
			hasPCMA = true
		}
	}
	switch {
	case hasPCMU:
		info.PayloadPT = rtpPayloadPCMU
	case hasPCMA:
		info.PayloadPT = rtpPayloadPCMA
	default:
		return info, fmt.Errorf("remote SDP does not offer PCMU(0) or PCMA(8) (offered: %v)", audioPTs)
	}
	return info, nil
}

// RTPAudioPort implements io.ReadWriteCloser (8 kHz 16-bit LE mono PCM, 320B/20ms)
// over an outer ESPTunnel UDP port.
type RTPAudioPort struct {
	tun       *ESPTunnel
	localPort uint16
	inCh      <-chan udpDatagram
	unreg     func()
	rtcpUnreg func()

	mu         sync.RWMutex
	remoteIP   net.IP
	remotePort uint16
	pt         byte
	dtmfPT     byte

	ssrc    uint32
	seq     atomic.Uint32
	ts      atomic.Uint32
	rxBuf   []byte
	closed  atomic.Bool
	done    chan struct{}
	closeMu sync.Mutex
}

func newRTPAudioPort(tun *ESPTunnel, localPort uint16, info SDPInfo) *RTPAudioPort {
	inCh, unreg := tun.RegisterUDPPort(localPort)
	// Absorb RTCP on localPort+1 so 52B RTCP reports do not hit the SIP parser.
	rtcpCh, rtcpUnreg := tun.RegisterUDPPort(localPort + 1)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-rtcpCh:
			}
		}
	}()
	var b [4]byte
	_, _ = rand.Read(b[:])
	return &RTPAudioPort{
		tun:        tun,
		localPort:  localPort,
		inCh:       inCh,
		unreg:      unreg,
		rtcpUnreg:  rtcpUnreg,
		remoteIP:   info.RemoteIP,
		remotePort: info.RemotePort,
		pt:         info.PayloadPT,
		dtmfPT:     info.DTMFPT,
		ssrc:       binary.BigEndian.Uint32(b[:]),
		done:       done,
	}
}

// UpdateRemote updates the remote RTP destination/codec (e.g. when 200 OK updates 183 SDP).
func (p *RTPAudioPort) UpdateRemote(info SDPInfo) {
	p.mu.Lock()
	if info.RemoteIP != nil {
		p.remoteIP = info.RemoteIP
	}
	if info.RemotePort != 0 {
		p.remotePort = info.RemotePort
	}
	p.pt = info.PayloadPT
	if info.DTMFPT != 0 {
		p.dtmfPT = info.DTMFPT
	}
	p.mu.Unlock()
}

// Read returns decoded 8 kHz 16-bit LE mono PCM audio from inbound RTP packets.
func (p *RTPAudioPort) Read(dst []byte) (int, error) {
	for len(p.rxBuf) == 0 {
		select {
		case <-p.done:
			return 0, io.EOF
		case dg := <-p.inCh:
			pcm := decodeRTPToPCM(dg.payload)
			if len(pcm) > 0 {
				p.rxBuf = append(p.rxBuf, pcm...)
			}
		}
	}
	n := copy(dst, p.rxBuf)
	p.rxBuf = p.rxBuf[n:]
	return n, nil
}

// Write encodes 8 kHz 16-bit LE mono PCM into G.711 RTP and sends it through the ESP tunnel.
func (p *RTPAudioPort) Write(pcm []byte) (int, error) {
	if p.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	p.mu.RLock()
	rip, rport, pt := p.remoteIP, p.remotePort, p.pt
	p.mu.RUnlock()
	if rip == nil || rport == 0 {
		return len(pcm), nil
	}
	samples := len(pcm) / 2
	if samples == 0 {
		return len(pcm), nil
	}
	payload := make([]byte, samples)
	for i := 0; i < samples; i++ {
		s := int16(binary.LittleEndian.Uint16(pcm[i*2 : i*2+2]))
		if pt == rtpPayloadPCMA {
			payload[i] = linearToALaw(s)
		} else {
			payload[i] = linearToMuLaw(s)
		}
	}
	pkt := make([]byte, 12+len(payload))
	pkt[0] = 0x80 // V=2
	pkt[1] = pt & 0x7F
	binary.BigEndian.PutUint16(pkt[2:4], uint16(p.seq.Add(1)))
	binary.BigEndian.PutUint32(pkt[4:8], p.ts.Add(uint32(samples)))
	binary.BigEndian.PutUint32(pkt[8:12], p.ssrc)
	copy(pkt[12:], payload)
	if err := p.tun.SendRawUDP(rip, p.localPort, rport, pkt); err != nil {
		return 0, err
	}
	return len(pcm), nil
}

// SendDTMF sends RFC 2833 telephone-event RTP packets for key ('0'-'9', '*', '#', 'A'-'D').
func (p *RTPAudioPort) SendDTMF(key string) error {
	code, ok := dtmfCode(key)
	if !ok {
		return fmt.Errorf("unsupported DTMF key %q", key)
	}
	p.mu.RLock()
	rip, rport, pt := p.remoteIP, p.remotePort, p.dtmfPT
	p.mu.RUnlock()
	if rip == nil || rport == 0 {
		return errors.New("RTP media not ready")
	}
	if pt == 0 {
		pt = rtpPayloadDTMF
	}
	ts := p.ts.Load()
	for i := 0; i < 6; i++ {
		end := i >= 3
		pkt := make([]byte, 16)
		pkt[0] = 0x80
		pkt[1] = pt & 0x7F
		if i == 0 {
			pkt[1] |= 0x80 // Marker bit on start
		}
		binary.BigEndian.PutUint16(pkt[2:4], uint16(p.seq.Add(1)))
		binary.BigEndian.PutUint32(pkt[4:8], ts)
		binary.BigEndian.PutUint32(pkt[8:12], p.ssrc)
		pkt[12] = code
		pkt[13] = 10 // volume -10 dBm0
		if end {
			pkt[13] |= 0x80 // E bit
		}
		binary.BigEndian.PutUint16(pkt[14:16], uint16((i+1)*160))
		_ = p.tun.SendRawUDP(rip, p.localPort, rport, pkt)
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

func (p *RTPAudioPort) Close() error {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	if p.closed.Swap(true) {
		return nil
	}
	close(p.done)
	if p.unreg != nil {
		p.unreg()
	}
	if p.rtcpUnreg != nil {
		p.rtcpUnreg()
	}
	return nil
}

func decodeRTPToPCM(pkt []byte) []byte {
	if len(pkt) < 12 || (pkt[0]>>6) != 2 {
		return nil
	}
	cc := int(pkt[0] & 0x0F)
	ext := (pkt[0] & 0x10) != 0
	pad := (pkt[0] & 0x20) != 0
	pt := pkt[1] & 0x7F
	off := 12 + cc*4
	if off > len(pkt) {
		return nil
	}
	if ext {
		if off+4 > len(pkt) {
			return nil
		}
		extWords := int(binary.BigEndian.Uint16(pkt[off+2 : off+4]))
		off += 4 + extWords*4
	}
	end := len(pkt)
	if pad && end > off {
		end -= int(pkt[end-1])
	}
	if off >= end {
		return nil
	}
	if pt != rtpPayloadPCMU && pt != rtpPayloadPCMA {
		return nil
	}
	payload := pkt[off:end]
	pcm := make([]byte, len(payload)*2)
	for i, b := range payload {
		var s int16
		if pt == rtpPayloadPCMA {
			s = alawToLinear(b)
		} else {
			s = mulawToLinear(b)
		}
		binary.LittleEndian.PutUint16(pcm[i*2:i*2+2], uint16(s))
	}
	return pcm
}

func dtmfCode(k string) (byte, bool) {
	if len(k) != 1 {
		return 0, false
	}
	c := k[0]
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c == '*':
		return 10, true
	case c == '#':
		return 11, true
	case c >= 'A' && c <= 'D':
		return 12 + (c - 'A'), true
	default:
		return 0, false
	}
}

// --- ITU-T G.711 u-law / A-law ---

func linearToMuLaw(sample int16) byte {
	const bias = 0x84
	const clip = 32635
	sign := byte(0)
	s := int(sample)
	if s < 0 {
		sign = 0x80
		s = -s
	}
	if s > clip {
		s = clip
	}
	s += bias
	exp := byte(7)
	for expMask := 0x4000; exp > 0 && (s&expMask) == 0; exp-- {
		expMask >>= 1
	}
	mantissa := byte((s >> (exp + 3)) & 0x0F)
	return ^(sign | (exp << 4) | mantissa)
}

func mulawToLinear(u byte) int16 {
	u = ^u
	t := ((int(u&0x0F) << 3) + 0x84) << (uint(u&0x70) >> 4)
	if (u & 0x80) != 0 {
		return int16(0x84 - t)
	}
	return int16(t - 0x84)
}

func linearToALaw(sample int16) byte {
	s := int(sample)
	sign := byte(0)
	if s < 0 {
		s = -s
		if s > 32767 {
			s = 32767
		}
	} else {
		sign = 0x80
	}
	var comp byte
	if s >= 256 {
		exp := byte(7)
		for expMask := 0x4000; exp > 1 && (s&expMask) == 0; exp-- {
			expMask >>= 1
		}
		mant := byte((s >> (exp + 3)) & 0x0F)
		comp = (exp << 4) | mant
	} else {
		comp = byte(s >> 4)
	}
	return (comp | sign) ^ 0x55
}

func alawToLinear(a byte) int16 {
	a ^= 0x55
	t := int(a&0x0F) << 4
	seg := (a & 0x70) >> 4
	switch seg {
	case 0:
		t += 8
	case 1:
		t += 0x108
	default:
		t += 0x108
		t <<= (seg - 1)
	}
	if (a & 0x80) != 0 {
		return int16(t)
	}
	return int16(-t)
}

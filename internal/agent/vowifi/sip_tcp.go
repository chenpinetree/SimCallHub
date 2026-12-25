package vowifi

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	tcpFIN = 0x01
	tcpSYN = 0x02
	tcpRST = 0x04
	tcpPSH = 0x08
	tcpACK = 0x10

	sipTCPMSS = 1080 // Keeps double-ESP + IPv6 + IPv4 well below 1492B PPPoE MTU
)

type tcpConnKey struct {
	remoteIP   [16]byte
	remotePort uint16
	localPort  uint16
}

type tcpMsg struct {
	srcIP   net.IP
	srcPort uint16
	dstPort uint16
	payload []byte
	reply   func([]byte) error
}

type sipTCPConn struct {
	mgr        *sipTCPManager
	key        tcpConnKey
	remoteIP   net.IP
	remotePort uint16
	localPort  uint16

	mu          sync.Mutex
	established bool
	closed      bool
	iss         uint32
	localSeq    uint32
	peerNextSeq uint32
	rxBuf       []byte
	ooo         map[uint32][]byte
	lastActive  time.Time
}

type sipTCPManager struct {
	sendSegment func(dstIP net.IP, srcPort, dstPort uint16, tcpSegment []byte) error
	onSIP       func(msg tcpMsg)
	logf        func(string, ...any)

	mu    sync.Mutex
	conns map[tcpConnKey]*sipTCPConn
}

func newSIPTCPManager(
	sendSegment func(dstIP net.IP, srcPort, dstPort uint16, tcpSegment []byte) error,
	onSIP func(msg tcpMsg),
	logf func(string, ...any),
) *sipTCPManager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &sipTCPManager{
		sendSegment: sendSegment,
		onSIP:       onSIP,
		logf:        logf,
		conns:       make(map[tcpConnKey]*sipTCPConn),
	}
}

func (m *sipTCPManager) handlePacket(srcIP net.IP, seg []byte) {
	if len(seg) < 20 {
		return
	}
	srcPort := binary.BigEndian.Uint16(seg[0:2])
	dstPort := binary.BigEndian.Uint16(seg[2:4])
	seq := binary.BigEndian.Uint32(seg[4:8])
	ack := binary.BigEndian.Uint32(seg[8:12])
	dataOff := int(seg[12]>>4) * 4
	flags := seg[13]
	if dataOff < 20 || dataOff > len(seg) {
		return
	}
	data := seg[dataOff:]

	var k tcpConnKey
	copy(k.remoteIP[:], srcIP.To16())
	k.remotePort = srcPort
	k.localPort = dstPort

	now := time.Now()
	m.mu.Lock()
	for ck, c := range m.conns {
		c.mu.Lock()
		expired := c.closed || now.Sub(c.lastActive) > 10*time.Minute
		c.mu.Unlock()
		if expired {
			delete(m.conns, ck)
		}
	}
	conn := m.conns[k]
	if (flags&tcpSYN) != 0 && (flags&tcpACK) == 0 {
		var iss uint32
		if conn != nil {
			conn.mu.Lock()
			sameDup := !conn.closed && !conn.established && conn.peerNextSeq == seq+1
			if sameDup {
				iss = conn.iss
				conn.lastActive = now
			}
			conn.mu.Unlock()
			if sameDup {
				m.mu.Unlock()
				synAck := buildTCPSegment(dstPort, srcPort, iss, seq+1, tcpSYN|tcpACK, true, nil)
				_ = m.sendSegment(srcIP, dstPort, srcPort, synAck)
				return
			}
		}
		var seqBuf [4]byte
		_, _ = rand.Read(seqBuf[:])
		iss = binary.BigEndian.Uint32(seqBuf[:])
		conn = &sipTCPConn{
			mgr:         m,
			key:         k,
			remoteIP:    append(net.IP(nil), srcIP...),
			remotePort:  srcPort,
			localPort:   dstPort,
			iss:         iss,
			localSeq:    iss + 1, // SYN consumes 1 seq
			peerNextSeq: seq + 1,
			ooo:         make(map[uint32][]byte),
			lastActive:  now,
		}
		m.conns[k] = conn
		m.mu.Unlock()
		synAck := buildTCPSegment(dstPort, srcPort, iss, seq+1, tcpSYN|tcpACK, true, nil)
		if err := m.sendSegment(srcIP, dstPort, srcPort, synAck); err != nil {
			m.logf("SIP-TCP SYN+ACK send failed: %v", err)
		} else {
			m.logf("TCP 收到入站 SYN ([%s]:%d -> :%d)，已回复 SYN+ACK (MSS=%d)", srcIP, srcPort, dstPort, sipTCPMSS)
		}
		return
	}
	m.mu.Unlock()

	if conn == nil {
		return
	}
	if (flags & tcpRST) != 0 {
		conn.mu.Lock()
		conn.closed = true
		conn.mu.Unlock()
		m.mu.Lock()
		delete(m.conns, k)
		m.mu.Unlock()
		m.logf("TCP 连接被远端重置 (RST, [%s]:%d)", srcIP, srcPort)
		return
	}

	var frames [][]byte
	var ackToSend bool
	var finToSend bool
	var ackNum, seqNum uint32

	conn.mu.Lock()
	if conn.closed {
		conn.mu.Unlock()
		return
	}
	conn.lastActive = now
	if (flags & tcpACK) != 0 {
		conn.established = true
		_ = ack
	}
	if len(data) > 0 {
		conn.acceptDataLocked(seq, data)
		for {
			frame, ok := extractSIPFrame(&conn.rxBuf)
			if !ok {
				break
			}
			frames = append(frames, frame)
		}
		ackToSend = true
		ackNum = conn.peerNextSeq
		seqNum = conn.localSeq
	}
	if (flags & tcpFIN) != 0 {
		finSeq := seq + uint32(len(data))
		if finSeq == conn.peerNextSeq {
			conn.peerNextSeq++
		}
		conn.closed = true
		finToSend = true
		ackToSend = false
		ackNum = conn.peerNextSeq
		seqNum = conn.localSeq
		conn.localSeq++
	}
	conn.mu.Unlock()

	if ackToSend {
		ackSeg := buildTCPSegment(dstPort, srcPort, seqNum, ackNum, tcpACK, false, nil)
		_ = m.sendSegment(srcIP, dstPort, srcPort, ackSeg)
	}
	if finToSend {
		finAckSeg := buildTCPSegment(dstPort, srcPort, seqNum, ackNum, tcpFIN|tcpACK, false, nil)
		_ = m.sendSegment(srcIP, dstPort, srcPort, finAckSeg)
		m.mu.Lock()
		delete(m.conns, k)
		m.mu.Unlock()
	}

	for _, frame := range frames {
		firstLine, _, _ := strings.Cut(string(frame), "\r\n")
		m.logf("TCP 收到完整入站 SIP (%dB): %s", len(frame), firstLine)
		cRef := conn
		m.onSIP(tcpMsg{
			srcIP:   srcIP,
			srcPort: srcPort,
			dstPort: dstPort,
			payload: frame,
			reply: func(b []byte) error {
				return cRef.Send(b)
			},
		})
	}
}

func (c *sipTCPConn) acceptDataLocked(seq uint32, data []byte) {
	end := seq + uint32(len(data))
	// Already acknowledged completely
	if int32(end-c.peerNextSeq) <= 0 {
		return
	}
	// Trim overlapping prefix
	if int32(c.peerNextSeq-seq) > 0 {
		trim := int(c.peerNextSeq - seq)
		data = data[trim:]
		seq = c.peerNextSeq
	}
	if seq == c.peerNextSeq {
		c.rxBuf = append(c.rxBuf, data...)
		c.peerNextSeq += uint32(len(data))
		// Drain contiguous out-of-order segments
		for {
			next, ok := c.ooo[c.peerNextSeq]
			if !ok {
				break
			}
			delete(c.ooo, c.peerNextSeq)
			c.rxBuf = append(c.rxBuf, next...)
			c.peerNextSeq += uint32(len(next))
		}
		return
	}
	if len(c.ooo) < 32 {
		c.ooo[seq] = append([]byte(nil), data...)
	}
}

// Send writes a SIP message back over this established TCP connection, segmenting by MSS.
func (c *sipTCPConn) Send(payload []byte) error {
	if len(payload) == 0 {
		return nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("SIP TCP connection closed")
	}
	c.lastActive = time.Now()
	chunks := make([][]byte, 0, (len(payload)+sipTCPMSS-1)/sipTCPMSS)
	seqs := make([]uint32, 0, cap(chunks))
	for off := 0; off < len(payload); off += sipTCPMSS {
		end := off + sipTCPMSS
		if end > len(payload) {
			end = len(payload)
		}
		chunks = append(chunks, payload[off:end])
		seqs = append(seqs, c.localSeq)
		c.localSeq += uint32(end - off)
	}
	ackNum := c.peerNextSeq
	c.mu.Unlock()

	for i, chunk := range chunks {
		var flags byte = tcpACK
		if i == len(chunks)-1 {
			flags |= tcpPSH
		}
		seg := buildTCPSegment(c.localPort, c.remotePort, seqs[i], ackNum, flags, false, chunk)
		if err := c.mgr.sendSegment(c.remoteIP, c.localPort, c.remotePort, seg); err != nil {
			return err
		}
	}
	return nil
}

func buildTCPSegment(srcPort, dstPort uint16, seq, ack uint32, flags byte, includeMSS bool, payload []byte) []byte {
	hdrLen := 20
	if includeMSS {
		hdrLen = 24
	}
	seg := make([]byte, hdrLen+len(payload))
	binary.BigEndian.PutUint16(seg[0:2], srcPort)
	binary.BigEndian.PutUint16(seg[2:4], dstPort)
	binary.BigEndian.PutUint32(seg[4:8], seq)
	binary.BigEndian.PutUint32(seg[8:12], ack)
	seg[12] = byte((hdrLen / 4) << 4)
	seg[13] = flags
	binary.BigEndian.PutUint16(seg[14:16], 65535) // Window size
	if includeMSS {
		seg[20] = 2 // Kind: MSS
		seg[21] = 4 // Length: 4
		binary.BigEndian.PutUint16(seg[22:24], sipTCPMSS)
	}
	copy(seg[hdrLen:], payload)
	return seg
}

// extractSIPFrame extracts one complete SIP message (headers + Content-Length body) from a TCP stream buffer.
func extractSIPFrame(buf *[]byte) ([]byte, bool) {
	// Skip leading CRLF keepalives.
	for len(*buf) >= 2 && (*buf)[0] == '\r' && (*buf)[1] == '\n' {
		*buf = (*buf)[2:]
	}
	if len(*buf) == 0 {
		return nil, false
	}
	idx := bytes.Index(*buf, []byte("\r\n\r\n"))
	if idx < 0 {
		return nil, false
	}
	head := string((*buf)[:idx])
	contentLen := 0
	for _, line := range strings.Split(head, "\r\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "content-length" || lk == "l" {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
				contentLen = n
			}
		}
	}
	total := idx + 4 + contentLen
	if len(*buf) < total {
		return nil, false
	}
	frame := append([]byte(nil), (*buf)[:total]...)
	*buf = (*buf)[total:]
	return frame, true
}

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
	"math/big"
	"net"
	"time"
)

// IKEv2 constants (RFC 7296, RFC 7383, 3GPP TS 24.302).
const (
	ikeVersion20 = 0x20

	ikeExchSAInit        = 34
	ikeExchAuth          = 35
	ikeExchInformational = 37

	ikeFlagInitiator = 0x08
	ikeFlagResponse  = 0x20

	// Payload types.
	plNone   = 0
	plSA     = 33
	plKE     = 34
	plIDi    = 35
	plIDr    = 36
	plCERT   = 37
	plAUTH   = 39
	plNonce  = 40
	plNotify = 41
	plDelete = 42
	plTSi    = 44
	plTSr    = 45
	plSK     = 46
	plCP     = 47
	plEAP    = 48
	plSKF    = 53

	// Protocol IDs.
	protoIKE = 1
	protoESP = 3

	// Transform types.
	trTypeEncr  = 1
	trTypePRF   = 2
	trTypeInteg = 3
	trTypeDH    = 4
	trTypeESN   = 5

	// Transform IDs.
	encrAESCBC = 12

	prfHMACSHA1   = 2
	prfHMACSHA256 = 5

	integHMACSHA196    = 2
	integHMACSHA256128 = 12

	dhGroup2  = 2  // MODP-1024
	dhGroup14 = 14 // MODP-2048

	// Identification types.
	idFQDN       = 2
	idRFC822Addr = 3

	// AUTH method.
	authSharedKeyMIC = 2

	// Notify message types.
	notifyInvalidKEPayload    = 17
	notifyAuthenticationFail  = 24
	notifyCookie              = 16390
	notifyNATDetectionSrcIP   = 16388
	notifyNATDetectionDstIP   = 16389
	notifyInitialContact      = 16384
	notifyMOBIKESupported     = 16396
	notifyIKEv2FragSupported  = 16430

	// Configuration Payload types & attributes (RFC 7296 + 3GPP TS 24.302).
	cfgTypeRequest = 1
	cfgTypeReply   = 2

	cfgAttrInternalIP4Addr = 1
	cfgAttrInternalIP4DNS  = 3
	cfgAttrInternalIP6Addr = 8
	cfgAttrInternalIP6DNS  = 10
	cfgAttrPCSCFIP4Addr    = 20 // 3GPP TS 24.302 P_CSCF_IP4_ADDRESS
	cfgAttrPCSCFIP6Addr    = 21 // 3GPP TS 24.302 P_CSCF_IP6_ADDRESS
)

// RFC 3526 Group 14 (2048-bit MODP) prime.
const modp2048Hex = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1" +
	"29024E088A67CC74020BBEA63B139B22514A08798E3404DD" +
	"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245" +
	"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED" +
	"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE45B3D" +
	"C2007CB8A163BF0598DA48361C55D39A69163FA8FD24CF5F" +
	"83655D23DCA3AD961C62F356208552BB9ED529077096966D" +
	"670C354E4ABC9804F1746C08CA18217C32905E462E36CE3B" +
	"E39E772C180E86039B2783A2EC07A28FB5C55DF06F4C52C9" +
	"DE2BCBF6955817183995497CEA956AE515D2261898FA0510" +
	"15728E5A8AACAA68FFFFFFFFFFFFFFFF"

// RFC 2409 Group 2 (1024-bit MODP) prime.
const modp1024Hex = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1" +
	"29024E088A67CC74020BBEA63B139B22514A08798E3404DD" +
	"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245" +
	"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED" +
	"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381" +
	"FFFFFFFFFFFFFFFF"

// ProbeConfig configures a Phase 1 SWu IKEv2 probe against a carrier ePDG.
type ProbeConfig struct {
	EPDGIP    net.IP
	Identity  SIMIdentity
	SIM       SIMAuthBackend
	UsePrime  bool // start with 6<IMSI> NAI (EAP-AKA') if true, else 0<IMSI> (EAP-AKA)
	Timeout   time.Duration
	Logf      func(format string, args ...any)
}

// TunnelResult holds the carrier-assigned IMS parameters returned by the ePDG.
type TunnelResult struct {
	EPDGIP       net.IP
	NATDetected  bool
	DHGroup      uint16
	EncrKeyBits  int
	PRFAlg       uint16
	IntegAlg     uint16
	EAPMethod    string // "EAP-AKA" or "EAP-AKA'"
	IMSIPv4      []net.IP
	IMSIPv6      []net.IP
	PCSCFv4      []net.IP
	PCSCFv6      []net.IP
	DNSv4        []net.IP
	DNSv6        []net.IP
	LocalSPI     uint32
	RemoteSPI    uint32
}

type ikeSuite struct {
	encrID      uint16
	encrKeyLen  int // bytes: 16 or 32
	prfID       uint16
	integID     uint16
	dhGroup     uint16
}

func (s ikeSuite) prfHash() func() hash.Hash {
	if s.prfID == prfHMACSHA1 {
		return sha1.New
	}
	return sha256.New
}

func (s ikeSuite) prfKeyLen() int {
	if s.prfID == prfHMACSHA1 {
		return 20
	}
	return 32
}

func (s ikeSuite) integHash() func() hash.Hash {
	if s.integID == integHMACSHA196 {
		return sha1.New
	}
	return sha256.New
}

func (s ikeSuite) integKeyLen() int {
	if s.integID == integHMACSHA196 {
		return 20
	}
	return 32
}

func (s ikeSuite) icvLen() int {
	if s.integID == integHMACSHA196 {
		return 12
	}
	return 16
}

type ikeKeys struct {
	skD  []byte
	skAi []byte
	skAr []byte
	skEi []byte
	skEr []byte
	skPi []byte
	skPr []byte
}

// EstablishedSA holds a live IKEv2 + Child SA ESP session ready for user-space packet encapsulation.
type EstablishedSA struct {
	Result     *TunnelResult
	Conn       *net.UDPConn
	RemoteAddr *net.UDPAddr
	UseNATT    bool

	SPIi   [8]byte
	SPIr   [8]byte
	MsgID  uint32
	Suite  ikeSuite
	Keys   ikeKeys

	ESPConfig ESPKeys
}

// Close sends a polite IKEv2 INFORMATIONAL DELETE for the IKE SA and closes the UDP socket.
func (sa *EstablishedSA) Close() error {
	if sa == nil || sa.Conn == nil {
		return nil
	}
	sa.MsgID++
	if delRaw, err := marshalEncryptedIKE(sa.SPIi, sa.SPIr, ikeExchInformational, ikeFlagInitiator, sa.MsgID, sa.Suite, sa.Keys.skEi, sa.Keys.skAi, []ikePayload{
		{typ: plDelete, body: []byte{protoIKE, 0, 0, 0}},
	}); err == nil {
		_ = sendIKE(sa.Conn, sa.RemoteAddr, sa.UseNATT, delRaw)
	}
	return sa.Conn.Close()
}

// ESPKeys holds the derived RFC 7296 §2.17 Child SA ESP keys and algorithms.
type ESPKeys struct {
	LocalSPI   uint32
	RemoteSPI  uint32
	EncrKeyLen int    // 16 or 32
	IntegID    uint16 // integHMACSHA196 or integHMACSHA256128
	EncrOut    []byte // Initiator -> Responder
	IntegOut   []byte
	EncrIn     []byte // Responder -> Initiator
	IntegIn    []byte
}

// ProbeEPDG executes a full IKE_SA_INIT + IKE_AUTH (EAP-AKA / EAP-AKA') handshake
// with the carrier ePDG, returns the assigned IMS IP and P-CSCF addresses, and closes the SA.
func ProbeEPDG(ctx context.Context, cfg ProbeConfig) (*TunnelResult, error) {
	sa, err := EstablishTunnel(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer sa.Close()
	return sa.Result, nil
}

// EstablishTunnel completes IKE_SA_INIT + IKE_AUTH and returns a live EstablishedSA with ESP keys.
func EstablishTunnel(ctx context.Context, cfg ProbeConfig) (*EstablishedSA, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 20 * time.Second
	}
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}

	handshakeCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	// Bind local UDP socket (ephemeral port -> NAT-T friendly).
	network := "udp4"
	if cfg.EPDGIP.To4() == nil {
		network = "udp6"
	}
	conn, err := net.ListenUDP(network, &net.UDPAddr{Port: 0})
	if err != nil {
		return nil, fmt.Errorf("bind local UDP socket: %w", err)
	}
	closeOnErr := true
	defer func() {
		if closeOnErr {
			_ = conn.Close()
		}
	}()

	remote500 := &net.UDPAddr{IP: cfg.EPDGIP, Port: 500}
	remote4500 := &net.UDPAddr{IP: cfg.EPDGIP, Port: 4500}
	localAddr := conn.LocalAddr().(*net.UDPAddr)

	var spiI [8]byte
	if _, err := rand.Read(spiI[:]); err != nil {
		return nil, err
	}
	ni := make([]byte, 32)
	if _, err := rand.Read(ni); err != nil {
		return nil, err
	}

	dhGroup := uint16(dhGroup14)
	var cookie []byte
	var initReqRaw []byte
	var initRespPayloads []ikePayload
	var spiR [8]byte
	var privDH *big.Int

	// 1. IKE_SA_INIT (handles COOKIE & INVALID_KE_PAYLOAD retries).
	for attempt := 0; attempt < 3; attempt++ {
		var pubDH []byte
		privDH, pubDH, err = generateDHKeyPair(dhGroup)
		if err != nil {
			return nil, err
		}
		var pls []ikePayload
		if len(cookie) > 0 {
			pls = append(pls, ikePayload{typ: plNotify, body: buildNotify(0, notifyCookie, nil, cookie)})
		}
		pls = append(pls,
			ikePayload{typ: plSA, body: buildIKESAProposal(dhGroup)},
			ikePayload{typ: plKE, body: buildKEPayload(dhGroup, pubDH)},
			ikePayload{typ: plNonce, body: ni},
			ikePayload{typ: plNotify, body: buildNotify(0, notifyNATDetectionSrcIP, nil, natDetectionHash(spiI, [8]byte{}, localAddr.IP, uint16(localAddr.Port)))},
			ikePayload{typ: plNotify, body: buildNotify(0, notifyNATDetectionDstIP, nil, natDetectionHash(spiI, [8]byte{}, cfg.EPDGIP, 500))},
			ikePayload{typ: plNotify, body: buildNotify(0, notifyIKEv2FragSupported, nil, nil)},
		)
		initReqRaw = marshalIKEMessage(spiI, [8]byte{}, ikeExchSAInit, ikeFlagInitiator, 0, pls)

		logf("-> IKE_SA_INIT (attempt %d, DH group %d) to %s", attempt+1, dhGroup, remote500)
		respRaw, err := sendRecvIKE(handshakeCtx, conn, remote500, false, initReqRaw, 0)
		if err != nil {
			return nil, fmt.Errorf("IKE_SA_INIT failed: %w", err)
		}
		hdr, respPls, err := parseIKEMessage(respRaw)
		if err != nil {
			return nil, fmt.Errorf("parse IKE_SA_INIT response: %w", err)
		}
		spiR = hdr.spiR

		// Check for COOKIE or INVALID_KE_PAYLOAD.
		if c := findNotifyData(respPls, notifyCookie); len(c) > 0 {
			logf("<- ePDG requested COOKIE (%d bytes), retrying IKE_SA_INIT", len(c))
			cookie = c
			continue
		}
		if keData := findNotifyData(respPls, notifyInvalidKEPayload); len(keData) >= 2 {
			reqGroup := binary.BigEndian.Uint16(keData[:2])
			logf("<- ePDG requested DH group %d (INVALID_KE_PAYLOAD), retrying IKE_SA_INIT", reqGroup)
			dhGroup = reqGroup
			continue
		}
		initRespPayloads = respPls
		break
	}
	if len(initRespPayloads) == 0 {
		return nil, errors.New("IKE_SA_INIT did not complete after retries")
	}

	// Parse chosen SA, KE, Nonce from IKE_SA_INIT response.
	saBody := findPayload(initRespPayloads, plSA)
	keBody := findPayload(initRespPayloads, plKE)
	nr := findPayload(initRespPayloads, plNonce)
	if len(saBody) == 0 || len(keBody) < 4 || len(nr) == 0 {
		return nil, fmt.Errorf("IKE_SA_INIT response missing SA/KE/Nonce (notifies: %v)", listNotifyTypes(initRespPayloads))
	}
	suite, err := parseChosenIKESA(saBody)
	if err != nil {
		return nil, fmt.Errorf("parse chosen IKE SA: %w", err)
	}
	suite.dhGroup = binary.BigEndian.Uint16(keBody[0:2])
	peerPub := keBody[4:]
	sharedSecret, err := computeDHSharedSecret(suite.dhGroup, privDH, peerPub)
	if err != nil {
		return nil, fmt.Errorf("compute DH shared secret: %w", err)
	}
	keys := deriveIKEKeys(suite, ni, nr, spiI, spiR, sharedSecret)
	logf("<- IKE_SA_INIT OK (DH=%d, AES-%d, PRF=%d, INTEG=%d)", suite.dhGroup, suite.encrKeyLen*8, suite.prfID, suite.integID)

	// Always switch to UDP 4500 NAT-T when behind NAT or when ePDG sent NAT detection notifies.
	useNATT := findNotifyData(initRespPayloads, notifyNATDetectionSrcIP) != nil ||
		findNotifyData(initRespPayloads, notifyNATDetectionDstIP) != nil
	targetAddr := remote500
	if useNATT {
		targetAddr = remote4500
		logf("Switching to NAT-T UDP 4500 (%s)", targetAddr)
	}

	// 2. IKE_AUTH #1 (Initiator -> ePDG: IDi, IDr, CP, SAi2, TSi, TSr, no AUTH payload -> triggers EAP).
	var childSPI [4]byte
	_, _ = rand.Read(childSPI[:])
	localChildSPI := binary.BigEndian.Uint32(childSPI[:])

	idiStr := cfg.Identity.NAI
	if cfg.UsePrime && cfg.Identity.NAIPrime != "" {
		idiStr = cfg.Identity.NAIPrime
	}
	idiBody := buildIDPayload(idRFC822Addr, []byte(idiStr))
	idrBody := buildIDPayload(idFQDN, []byte("ims"))
	auth1Inner := []ikePayload{
		{typ: plIDi, body: idiBody},
		{typ: plIDr, body: idrBody},
		{typ: plCP, body: buildCPRequest()},
		{typ: plSA, body: buildESPSAProposal(localChildSPI)},
		{typ: plTSi, body: buildTrafficSelectorAll()},
		{typ: plTSr, body: buildTrafficSelectorAll()},
		{typ: plNotify, body: buildNotify(0, notifyInitialContact, nil, nil)},
		{typ: plNotify, body: buildNotify(0, notifyMOBIKESupported, nil, nil)},
	}

	msgID := uint32(1)
	auth1Raw, err := marshalEncryptedIKE(spiI, spiR, ikeExchAuth, ikeFlagInitiator, msgID, suite, keys.skEi, keys.skAi, auth1Inner)
	if err != nil {
		return nil, err
	}
	logf("-> IKE_AUTH #%d (IDi=%s, IDr=ims, CP=IMS+P-CSCF)", msgID, idiStr)
	respInner, err := sendRecvEncryptedIKE(handshakeCtx, conn, targetAddr, useNATT, auth1Raw, msgID, suite, keys.skEr, keys.skAr)
	if err != nil {
		return nil, fmt.Errorf("IKE_AUTH #%d failed: %w", msgID, err)
	}

	eapSess := &EAPAKASession{
		NAI:      cfg.Identity.NAI,
		NAIPrime: cfg.Identity.NAIPrime,
		SIM:      cfg.SIM,
	}

	// 3. EAP-AKA / EAP-AKA' exchange loop.
	var finalPayloads []ikePayload
	for round := 0; round < 6; round++ {
		if nTypes := listNotifyTypes(respInner); len(nTypes) > 0 {
			for _, nt := range nTypes {
				if nt == notifyAuthenticationFail {
					return nil, errors.New("ePDG returned AUTHENTICATION_FAILED")
				}
			}
		}
		eapPkt := findPayload(respInner, plEAP)
		if len(eapPkt) == 0 {
			// Check if CP_REPLY already arrived.
			if cp := findPayload(respInner, plCP); len(cp) > 0 {
				finalPayloads = respInner
				break
			}
			return nil, fmt.Errorf("IKE_AUTH response missing EAP payload (notifies: %v)", listNotifyTypes(respInner))
		}
		if len(eapPkt) >= 4 && eapPkt[0] == eapCodeSuccess {
			logf("<- EAP-Success received!")
			// Send final IKE_AUTH with AUTH payload derived from MSK.
			msgID++
			authData := computeIKEAuthPayload(suite, eapSess.MSK, initReqRaw, nr, keys.skPi, idiBody)
			authFinalRaw, err := marshalEncryptedIKE(spiI, spiR, ikeExchAuth, ikeFlagInitiator, msgID, suite, keys.skEi, keys.skAi, []ikePayload{
				{typ: plAUTH, body: authData},
			})
			if err != nil {
				return nil, err
			}
			logf("-> IKE_AUTH #%d (final AUTH with MSK)", msgID)
			finalPayloads, err = sendRecvEncryptedIKE(handshakeCtx, conn, targetAddr, useNATT, authFinalRaw, msgID, suite, keys.skEr, keys.skAr)
			if err != nil {
				return nil, fmt.Errorf("final IKE_AUTH failed: %w", err)
			}
			break
		}
		if len(eapPkt) >= 4 && eapPkt[0] == eapCodeFailure {
			return nil, errors.New("ePDG returned EAP-Failure")
		}

		eapResp, err := eapSess.HandleRequest(handshakeCtx, eapPkt)
		if err != nil {
			return nil, fmt.Errorf("handle EAP request: %w", err)
		}
		msgID++
		nextRaw, err := marshalEncryptedIKE(spiI, spiR, ikeExchAuth, ikeFlagInitiator, msgID, suite, keys.skEi, keys.skAi, []ikePayload{
			{typ: plEAP, body: eapResp},
		})
		if err != nil {
			return nil, err
		}
		logf("-> IKE_AUTH #%d (EAP response, %d bytes)", msgID, len(eapResp))
		respInner, err = sendRecvEncryptedIKE(handshakeCtx, conn, targetAddr, useNATT, nextRaw, msgID, suite, keys.skEr, keys.skAr)
		if err != nil {
			return nil, fmt.Errorf("IKE_AUTH #%d failed: %w", msgID, err)
		}
	}

	if len(finalPayloads) == 0 {
		return nil, errors.New("EAP exchange did not finish with CP_REPLY")
	}
	if nTypes := listNotifyTypes(finalPayloads); len(nTypes) > 0 {
		for _, nt := range nTypes {
			if nt == notifyAuthenticationFail {
				return nil, errors.New("ePDG rejected final AUTH (AUTHENTICATION_FAILED)")
			}
		}
	}

	res := &TunnelResult{
		EPDGIP:      cfg.EPDGIP,
		NATDetected: useNATT,
		DHGroup:     suite.dhGroup,
		EncrKeyBits: suite.encrKeyLen * 8,
		PRFAlg:      suite.prfID,
		IntegAlg:    suite.integID,
		EAPMethod:   "EAP-AKA",
		LocalSPI:    localChildSPI,
	}
	if eapSess.UsedType == eapTypeAKAPrime {
		res.EAPMethod = "EAP-AKA'"
	}
	if cp := findPayload(finalPayloads, plCP); len(cp) > 0 {
		parseCPReply(cp, res)
	}
	espEncrLen := suite.encrKeyLen
	espIntegID := suite.integID
	if sa2 := findPayload(finalPayloads, plSA); len(sa2) >= 12 {
		if sa2[6] == 4 {
			res.RemoteSPI = binary.BigEndian.Uint32(sa2[8:12])
		}
		if chosenESP, err := parseChosenIKESA(sa2); err == nil {
			espEncrLen = chosenESP.encrKeyLen
			if chosenESP.integID != 0 {
				espIntegID = chosenESP.integID
			}
		}
	}

	espKeys := deriveChildESPKeys(suite, keys.skD, ni, nr, localChildSPI, res.RemoteSPI, espEncrLen, espIntegID)
	closeOnErr = false
	return &EstablishedSA{
		Result:     res,
		Conn:       conn,
		RemoteAddr: targetAddr,
		UseNATT:    useNATT,
		SPIi:       spiI,
		SPIr:       spiR,
		MsgID:      msgID,
		Suite:      suite,
		Keys:       keys,
		ESPConfig:  espKeys,
	}, nil
}

// deriveChildESPKeys computes RFC 7296 §2.17 KEYMAT = prf+(SK_d, Ni | Nr).
func deriveChildESPKeys(suite ikeSuite, skD, ni, nr []byte, localSPI, remoteSPI uint32, encrLen int, integID uint16) ESPKeys {
	integLen := 32
	if integID == integHMACSHA196 {
		integLen = 20
	}
	seed := append(append([]byte(nil), ni...), nr...)
	mat := ikePRFPlus(suite.prfHash(), skD, seed, 2*(encrLen+integLen))
	off := 0
	take := func(n int) []byte {
		v := append([]byte(nil), mat[off:off+n]...)
		off += n
		return v
	}
	return ESPKeys{
		LocalSPI:   localSPI,
		RemoteSPI:  remoteSPI,
		EncrKeyLen: encrLen,
		IntegID:    integID,
		EncrOut:    take(encrLen),
		IntegOut:   take(integLen),
		EncrIn:     take(encrLen),
		IntegIn:    take(integLen),
	}
}

// --- IKEv2 Wire Encoding & Crypto Helpers ---

type ikeHeader struct {
	spiI     [8]byte
	spiR     [8]byte
	nextPl   byte
	version  byte
	exchType byte
	flags    byte
	msgID    uint32
	length   uint32
}

type ikePayload struct {
	typ  byte
	body []byte
}

func marshalIKEMessage(spiI, spiR [8]byte, exchType, flags byte, msgID uint32, pls []ikePayload) []byte {
	var body []byte
	firstNext := byte(plNone)
	if len(pls) > 0 {
		firstNext = pls[0].typ
	}
	for i, p := range pls {
		next := byte(plNone)
		if i+1 < len(pls) {
			next = pls[i+1].typ
		}
		hdr := make([]byte, 4)
		hdr[0] = next
		hdr[1] = 0
		binary.BigEndian.PutUint16(hdr[2:4], uint16(4+len(p.body)))
		body = append(body, hdr...)
		body = append(body, p.body...)
	}
	msg := make([]byte, 28+len(body))
	copy(msg[0:8], spiI[:])
	copy(msg[8:16], spiR[:])
	msg[16] = firstNext
	msg[17] = ikeVersion20
	msg[18] = exchType
	msg[19] = flags
	binary.BigEndian.PutUint32(msg[20:24], msgID)
	binary.BigEndian.PutUint32(msg[24:28], uint32(len(msg)))
	copy(msg[28:], body)
	return msg
}

func parseIKEMessage(raw []byte) (ikeHeader, []ikePayload, error) {
	if len(raw) < 28 {
		return ikeHeader{}, nil, fmt.Errorf("IKE packet too short (%d bytes)", len(raw))
	}
	var h ikeHeader
	copy(h.spiI[:], raw[0:8])
	copy(h.spiR[:], raw[8:16])
	h.nextPl = raw[16]
	h.version = raw[17]
	h.exchType = raw[18]
	h.flags = raw[19]
	h.msgID = binary.BigEndian.Uint32(raw[20:24])
	h.length = binary.BigEndian.Uint32(raw[24:28])
	if int(h.length) > len(raw) || h.length < 28 {
		return h, nil, fmt.Errorf("invalid IKE length %d (packet %d)", h.length, len(raw))
	}
	pls, err := parsePayloads(h.nextPl, raw[28:h.length])
	return h, pls, err
}

func parsePayloads(firstType byte, data []byte) ([]ikePayload, error) {
	var out []ikePayload
	next := firstType
	for off := 0; next != plNone && off < len(data); {
		if off+4 > len(data) {
			return nil, errors.New("truncated IKE payload header")
		}
		np := data[off]
		l := int(binary.BigEndian.Uint16(data[off+2 : off+4]))
		if l < 4 || off+l > len(data) {
			return nil, fmt.Errorf("invalid IKE payload %d length %d", next, l)
		}
		out = append(out, ikePayload{typ: next, body: data[off+4 : off+l]})
		next = np
		off += l
	}
	return out, nil
}

func marshalEncryptedIKE(spiI, spiR [8]byte, exchType, flags byte, msgID uint32, suite ikeSuite, skE, skA []byte, inner []ikePayload) ([]byte, error) {
	var plain []byte
	innerNext := byte(plNone)
	if len(inner) > 0 {
		innerNext = inner[0].typ
	}
	for i, p := range inner {
		next := byte(plNone)
		if i+1 < len(inner) {
			next = inner[i+1].typ
		}
		hdr := []byte{next, 0, 0, 0}
		binary.BigEndian.PutUint16(hdr[2:4], uint16(4+len(p.body)))
		plain = append(plain, hdr...)
		plain = append(plain, p.body...)
	}
	block, err := aes.NewCipher(skE)
	if err != nil {
		return nil, err
	}
	padLen := aes.BlockSize - ((len(plain) + 1) % aes.BlockSize)
	if padLen == aes.BlockSize {
		padLen = 0
	}
	padded := make([]byte, len(plain)+padLen+1)
	copy(padded, plain)
	padded[len(padded)-1] = byte(padLen)

	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)

	icvLen := suite.icvLen()
	skLen := 4 + len(iv) + len(ct) + icvLen
	totalLen := 28 + skLen

	msg := make([]byte, totalLen)
	copy(msg[0:8], spiI[:])
	copy(msg[8:16], spiR[:])
	msg[16] = plSK
	msg[17] = ikeVersion20
	msg[18] = exchType
	msg[19] = flags
	binary.BigEndian.PutUint32(msg[20:24], msgID)
	binary.BigEndian.PutUint32(msg[24:28], uint32(totalLen))

	msg[28] = innerNext
	msg[29] = 0
	binary.BigEndian.PutUint16(msg[30:32], uint16(skLen))
	copy(msg[32:32+len(iv)], iv)
	copy(msg[32+len(iv):32+len(iv)+len(ct)], ct)

	mac := hmac.New(suite.integHash(), skA)
	mac.Write(msg[:totalLen-icvLen])
	copy(msg[totalLen-icvLen:], mac.Sum(nil)[:icvLen])
	return msg, nil
}

func decryptSKPayload(raw []byte, suite ikeSuite, skE, skA []byte) (byte, []byte, error) {
	icvLen := suite.icvLen()
	if len(raw) < 28+4+aes.BlockSize+icvLen {
		return 0, nil, errors.New("encrypted IKE message too short")
	}
	mac := hmac.New(suite.integHash(), skA)
	mac.Write(raw[:len(raw)-icvLen])
	wantICV := mac.Sum(nil)[:icvLen]
	if !hmac.Equal(wantICV, raw[len(raw)-icvLen:]) {
		return 0, nil, errors.New("IKE SK ICV verification failed")
	}
	plType := raw[16]
	innerNext := raw[28]
	dataOff := 32
	if plType == plSKF {
		// RFC 7383 SKF adds 4 bytes (FragNumber 2B + TotalFrags 2B) before IV.
		dataOff = 36
	}
	iv := raw[dataOff : dataOff+aes.BlockSize]
	ct := raw[dataOff+aes.BlockSize : len(raw)-icvLen]
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return 0, nil, fmt.Errorf("invalid SK ciphertext length %d", len(ct))
	}
	block, err := aes.NewCipher(skE)
	if err != nil {
		return 0, nil, err
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ct)
	padLen := int(pt[len(pt)-1])
	if padLen+1 > len(pt) {
		return 0, nil, fmt.Errorf("invalid SK padding length %d", padLen)
	}
	return innerNext, pt[:len(pt)-padLen-1], nil
}

func sendIKE(conn *net.UDPConn, remote *net.UDPAddr, natt bool, msg []byte) error {
	pkt := msg
	if natt {
		pkt = append([]byte{0, 0, 0, 0}, msg...)
	}
	_, err := conn.WriteToUDP(pkt, remote)
	return err
}

func sendRecvIKE(ctx context.Context, conn *net.UDPConn, remote *net.UDPAddr, natt bool, msg []byte, wantMsgID uint32) ([]byte, error) {
	buf := make([]byte, 65535)
	for retry := 0; retry < 3; retry++ {
		if err := sendIKE(conn, remote, natt, msg); err != nil {
			return nil, err
		}
		deadline := time.Now().Add(4 * time.Second)
		if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
			deadline = dl
		}
		_ = conn.SetReadDeadline(deadline)
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() && ctx.Err() == nil {
					break // retransmit
				}
				return nil, err
			}
			pkt := append([]byte(nil), buf[:n]...)
			if natt && len(pkt) >= 4 && pkt[0] == 0 && pkt[1] == 0 && pkt[2] == 0 && pkt[3] == 0 {
				pkt = pkt[4:]
			}
			if len(pkt) >= 28 && binary.BigEndian.Uint32(pkt[20:24]) == wantMsgID {
				return pkt, nil
			}
		}
	}
	return nil, errors.New("timed out waiting for ePDG IKEv2 response")
}

func sendRecvEncryptedIKE(ctx context.Context, conn *net.UDPConn, remote *net.UDPAddr, natt bool, msg []byte, wantMsgID uint32, suite ikeSuite, skE, skA []byte) ([]ikePayload, error) {
	buf := make([]byte, 65535)
	frags := map[uint16][]byte{}
	var totalFrags uint16
	var firstNext byte

	for retry := 0; retry < 3; retry++ {
		if err := sendIKE(conn, remote, natt, msg); err != nil {
			return nil, err
		}
		deadline := time.Now().Add(5 * time.Second)
		if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
			deadline = dl
		}
		_ = conn.SetReadDeadline(deadline)
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() && ctx.Err() == nil {
					break // retransmit
				}
				return nil, err
			}
			pkt := append([]byte(nil), buf[:n]...)
			if natt && len(pkt) >= 4 && pkt[0] == 0 && pkt[1] == 0 && pkt[2] == 0 && pkt[3] == 0 {
				pkt = pkt[4:]
			}
			if len(pkt) < 28 || binary.BigEndian.Uint32(pkt[20:24]) != wantMsgID {
				continue
			}
			pktLen := int(binary.BigEndian.Uint32(pkt[24:28]))
			if pktLen < 28 || pktLen > len(pkt) {
				continue
			}
			pkt = pkt[:pktLen]

			if pkt[16] == plSK {
				next, plain, err := decryptSKPayload(pkt, suite, skE, skA)
				if err != nil {
					return nil, err
				}
				return parsePayloads(next, plain)
			}
			if pkt[16] == plSKF && len(pkt) >= 36 {
				fragNum := binary.BigEndian.Uint16(pkt[32:34])
				total := binary.BigEndian.Uint16(pkt[34:36])
				next, plain, err := decryptSKPayload(pkt, suite, skE, skA)
				if err != nil {
					return nil, err
				}
				if fragNum == 1 {
					firstNext = next
				}
				totalFrags = total
				frags[fragNum] = plain
				if totalFrags > 0 && len(frags) == int(totalFrags) {
					var joined []byte
					for i := uint16(1); i <= totalFrags; i++ {
						joined = append(joined, frags[i]...)
					}
					return parsePayloads(firstNext, joined)
				}
			}
		}
	}
	return nil, errors.New("timed out waiting for encrypted ePDG IKEv2 response")
}

// --- Proposal & Payload Builders ---

func buildTransform(last bool, trType byte, trID uint16, keyBits uint16) []byte {
	var attr []byte
	if keyBits > 0 {
		// Attribute Type 14 (Key Length) with TV format bit (0x800E).
		attr = make([]byte, 4)
		binary.BigEndian.PutUint16(attr[0:2], 0x800E)
		binary.BigEndian.PutUint16(attr[2:4], keyBits)
	}
	b := make([]byte, 8+len(attr))
	if !last {
		b[0] = 3
	}
	binary.BigEndian.PutUint16(b[2:4], uint16(len(b)))
	b[4] = trType
	binary.BigEndian.PutUint16(b[6:8], trID)
	copy(b[8:], attr)
	return b
}

func buildProposal(last bool, propNum, protoID byte, spi []byte, transforms [][]byte) []byte {
	var trBytes []byte
	for _, t := range transforms {
		trBytes = append(trBytes, t...)
	}
	b := make([]byte, 8+len(spi)+len(trBytes))
	if !last {
		b[0] = 2
	}
	binary.BigEndian.PutUint16(b[2:4], uint16(len(b)))
	b[4] = propNum
	b[5] = protoID
	b[6] = byte(len(spi))
	b[7] = byte(len(transforms))
	copy(b[8:8+len(spi)], spi)
	copy(b[8+len(spi):], trBytes)
	return b
}

func buildIKESAProposal(dhGroup uint16) []byte {
	trs := [][]byte{
		buildTransform(false, trTypeEncr, encrAESCBC, 256),
		buildTransform(false, trTypeEncr, encrAESCBC, 128),
		buildTransform(false, trTypePRF, prfHMACSHA256, 0),
		buildTransform(false, trTypePRF, prfHMACSHA1, 0),
		buildTransform(false, trTypeInteg, integHMACSHA256128, 0),
		buildTransform(false, trTypeInteg, integHMACSHA196, 0),
		buildTransform(true, trTypeDH, dhGroup, 0),
	}
	return buildProposal(true, 1, protoIKE, nil, trs)
}

func buildESPSAProposal(spi uint32) []byte {
	spiBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(spiBytes, spi)
	trs := [][]byte{
		buildTransform(false, trTypeEncr, encrAESCBC, 256),
		buildTransform(false, trTypeEncr, encrAESCBC, 128),
		buildTransform(false, trTypeInteg, integHMACSHA256128, 0),
		buildTransform(false, trTypeInteg, integHMACSHA196, 0),
		buildTransform(true, trTypeESN, 0, 0), // No ESN
	}
	return buildProposal(true, 1, protoESP, spiBytes, trs)
}

func parseChosenIKESA(saBody []byte) (ikeSuite, error) {
	if len(saBody) < 8 {
		return ikeSuite{}, errors.New("SA payload too short")
	}
	spiLen := int(saBody[6])
	numTr := int(saBody[7])
	off := 8 + spiLen
	var s ikeSuite
	for i := 0; i < numTr && off+8 <= len(saBody); i++ {
		trLen := int(binary.BigEndian.Uint16(saBody[off+2 : off+4]))
		if trLen < 8 || off+trLen > len(saBody) {
			break
		}
		trType := saBody[off+4]
		trID := binary.BigEndian.Uint16(saBody[off+6 : off+8])
		switch trType {
		case trTypeEncr:
			s.encrID = trID
			s.encrKeyLen = 16
			if trLen >= 12 && binary.BigEndian.Uint16(saBody[off+8:off+10]) == 0x800E {
				s.encrKeyLen = int(binary.BigEndian.Uint16(saBody[off+10:off+12])) / 8
			}
		case trTypePRF:
			s.prfID = trID
		case trTypeInteg:
			s.integID = trID
		case trTypeDH:
			s.dhGroup = trID
		}
		off += trLen
	}
	if s.encrID != encrAESCBC || (s.encrKeyLen != 16 && s.encrKeyLen != 32) {
		return s, fmt.Errorf("unsupported chosen encryption %d (%d bytes)", s.encrID, s.encrKeyLen)
	}
	return s, nil
}

func buildKEPayload(dhGroup uint16, pub []byte) []byte {
	b := make([]byte, 4+len(pub))
	binary.BigEndian.PutUint16(b[0:2], dhGroup)
	copy(b[4:], pub)
	return b
}

func buildNotify(protoID byte, notifyType uint16, spi, data []byte) []byte {
	b := make([]byte, 4+len(spi)+len(data))
	b[0] = protoID
	b[1] = byte(len(spi))
	binary.BigEndian.PutUint16(b[2:4], notifyType)
	copy(b[4:4+len(spi)], spi)
	copy(b[4+len(spi):], data)
	return b
}

func buildIDPayload(idType byte, data []byte) []byte {
	b := make([]byte, 4+len(data))
	b[0] = idType
	copy(b[4:], data)
	return b
}

func buildCPRequest() []byte {
	attrs := []uint16{
		cfgAttrInternalIP4Addr,
		cfgAttrInternalIP6Addr,
		cfgAttrInternalIP4DNS,
		cfgAttrInternalIP6DNS,
		cfgAttrPCSCFIP4Addr,
		cfgAttrPCSCFIP6Addr,
	}
	b := make([]byte, 4+len(attrs)*4)
	b[0] = cfgTypeRequest
	for i, a := range attrs {
		binary.BigEndian.PutUint16(b[4+i*4:6+i*4], a)
		binary.BigEndian.PutUint16(b[6+i*4:8+i*4], 0)
	}
	return b
}

func parseCPReply(cp []byte, res *TunnelResult) {
	if len(cp) < 4 || cp[0] != cfgTypeReply {
		return
	}
	for off := 4; off+4 <= len(cp); {
		attrType := binary.BigEndian.Uint16(cp[off:off+2]) & 0x7FFF
		attrLen := int(binary.BigEndian.Uint16(cp[off+2 : off+4]))
		off += 4
		if off+attrLen > len(cp) {
			break
		}
		val := cp[off : off+attrLen]
		off += attrLen
		switch attrType {
		case cfgAttrInternalIP4Addr:
			if len(val) == 4 {
				res.IMSIPv4 = append(res.IMSIPv4, net.IP(append([]byte(nil), val...)))
			}
		case cfgAttrInternalIP6Addr:
			if len(val) >= 16 {
				res.IMSIPv6 = append(res.IMSIPv6, net.IP(append([]byte(nil), val[:16]...)))
			}
		case cfgAttrPCSCFIP4Addr:
			if len(val) == 4 {
				res.PCSCFv4 = append(res.PCSCFv4, net.IP(append([]byte(nil), val...)))
			}
		case cfgAttrPCSCFIP6Addr:
			if len(val) >= 16 {
				res.PCSCFv6 = append(res.PCSCFv6, net.IP(append([]byte(nil), val[:16]...)))
			}
		case cfgAttrInternalIP4DNS:
			if len(val) == 4 {
				res.DNSv4 = append(res.DNSv4, net.IP(append([]byte(nil), val...)))
			}
		case cfgAttrInternalIP6DNS:
			if len(val) >= 16 {
				res.DNSv6 = append(res.DNSv6, net.IP(append([]byte(nil), val[:16]...)))
			}
		}
	}
}

func buildTrafficSelectorAll() []byte {
	// Two TS entries: IPv4 0.0.0.0-255.255.255.255 (16B) and IPv6 :: - ffff:... (40B).
	b := make([]byte, 4+16+40)
	b[0] = 2 // Number of TSs
	// TS 1: TS_IPV4_ADDR_RANGE (7)
	ts4 := b[4:20]
	ts4[0] = 7
	binary.BigEndian.PutUint16(ts4[2:4], 16)
	binary.BigEndian.PutUint16(ts4[4:6], 0)
	binary.BigEndian.PutUint16(ts4[6:8], 65535)
	copy(ts4[12:16], []byte{255, 255, 255, 255})
	// TS 2: TS_IPV6_ADDR_RANGE (8)
	ts6 := b[20:60]
	ts6[0] = 8
	binary.BigEndian.PutUint16(ts6[2:4], 40)
	binary.BigEndian.PutUint16(ts6[4:6], 0)
	binary.BigEndian.PutUint16(ts6[6:8], 65535)
	for i := 24; i < 40; i++ {
		ts6[i] = 0xFF
	}
	return b
}

func natDetectionHash(spiI, spiR [8]byte, ip net.IP, port uint16) []byte {
	h := sha1.New()
	h.Write(spiI[:])
	h.Write(spiR[:])
	if ip4 := ip.To4(); ip4 != nil {
		h.Write(ip4)
	} else {
		h.Write(ip.To16())
	}
	var p [2]byte
	binary.BigEndian.PutUint16(p[:], port)
	h.Write(p[:])
	return h.Sum(nil)
}

// --- DH & IKEv2 Key Derivation (RFC 7296 §2.14 & §2.16) ---

func dhPrime(group uint16) (*big.Int, int, error) {
	switch group {
	case dhGroup14:
		p, _ := new(big.Int).SetString(modp2048Hex, 16)
		return p, 256, nil
	case dhGroup2:
		p, _ := new(big.Int).SetString(modp1024Hex, 16)
		return p, 128, nil
	default:
		return nil, 0, fmt.Errorf("unsupported DH group %d", group)
	}
}

func generateDHKeyPair(group uint16) (*big.Int, []byte, error) {
	p, byteLen, err := dhPrime(group)
	if err != nil {
		return nil, nil, err
	}
	privBytes := make([]byte, 32)
	if _, err := rand.Read(privBytes); err != nil {
		return nil, nil, err
	}
	priv := new(big.Int).SetBytes(privBytes)
	pub := new(big.Int).Exp(big.NewInt(2), priv, p)
	out := make([]byte, byteLen)
	pub.FillBytes(out)
	return priv, out, nil
}

func computeDHSharedSecret(group uint16, priv *big.Int, peerPub []byte) ([]byte, error) {
	p, byteLen, err := dhPrime(group)
	if err != nil {
		return nil, err
	}
	peer := new(big.Int).SetBytes(peerPub)
	secret := new(big.Int).Exp(peer, priv, p)
	out := make([]byte, byteLen)
	secret.FillBytes(out)
	return out, nil
}

func ikePRF(hFn func() hash.Hash, key, data []byte) []byte {
	m := hmac.New(hFn, key)
	m.Write(data)
	return m.Sum(nil)
}

func ikePRFPlus(hFn func() hash.Hash, key, seed []byte, outLen int) []byte {
	var out, prev []byte
	for c := byte(1); len(out) < outLen; c++ {
		m := hmac.New(hFn, key)
		m.Write(prev)
		m.Write(seed)
		m.Write([]byte{c})
		prev = m.Sum(nil)
		out = append(out, prev...)
	}
	return out[:outLen]
}

func deriveIKEKeys(suite ikeSuite, ni, nr []byte, spiI, spiR [8]byte, sharedSecret []byte) ikeKeys {
	hFn := suite.prfHash()
	nonceCat := append(append([]byte(nil), ni...), nr...)
	skeyseed := ikePRF(hFn, nonceCat, sharedSecret)

	seed := make([]byte, 0, len(ni)+len(nr)+16)
	seed = append(seed, ni...)
	seed = append(seed, nr...)
	seed = append(seed, spiI[:]...)
	seed = append(seed, spiR[:]...)

	prfLen := suite.prfKeyLen()
	integLen := suite.integKeyLen()
	encrLen := suite.encrKeyLen
	total := prfLen + 2*integLen + 2*encrLen + 2*prfLen
	mat := ikePRFPlus(hFn, skeyseed, seed, total)

	off := 0
	take := func(n int) []byte {
		v := mat[off : off+n]
		off += n
		return v
	}
	return ikeKeys{
		skD:  take(prfLen),
		skAi: take(integLen),
		skAr: take(integLen),
		skEi: take(encrLen),
		skEr: take(encrLen),
		skPi: take(prfLen),
		skPr: take(prfLen),
	}
}

func computeIKEAuthPayload(suite ikeSuite, msk, initReqRaw, nr, skPi, idiBody []byte) []byte {
	hFn := suite.prfHash()
	macID := ikePRF(hFn, skPi, idiBody)
	signedOctets := make([]byte, 0, len(initReqRaw)+len(nr)+len(macID))
	signedOctets = append(signedOctets, initReqRaw...)
	signedOctets = append(signedOctets, nr...)
	signedOctets = append(signedOctets, macID...)

	authKey := ikePRF(hFn, msk, []byte("Key Pad for IKEv2"))
	authVal := ikePRF(hFn, authKey, signedOctets)
	out := make([]byte, 4+len(authVal))
	out[0] = authSharedKeyMIC
	copy(out[4:], authVal)
	return out
}

func findPayload(pls []ikePayload, typ byte) []byte {
	for _, p := range pls {
		if p.typ == typ {
			return p.body
		}
	}
	return nil
}

func findNotifyData(pls []ikePayload, notifyType uint16) []byte {
	for _, p := range pls {
		if p.typ != plNotify || len(p.body) < 4 {
			continue
		}
		if binary.BigEndian.Uint16(p.body[2:4]) == notifyType {
			spiLen := int(p.body[1])
			if 4+spiLen <= len(p.body) {
				return p.body[4+spiLen:]
			}
			return []byte{}
		}
	}
	return nil
}

func listNotifyTypes(pls []ikePayload) []uint16 {
	var out []uint16
	for _, p := range pls {
		if p.typ == plNotify && len(p.body) >= 4 {
			out = append(out, binary.BigEndian.Uint16(p.body[2:4]))
		}
	}
	return out
}

package vowifi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"net"
	"strconv"
	"strings"
	"testing"
)

func TestBuildSIMIdentity(t *testing.T) {
	// US T-Mobile (3-digit MNC 260)
	us, err := BuildSIMIdentity("310260123456789", 0)
	if err != nil {
		t.Fatal(err)
	}
	if us.MCC != "310" || us.MNC != "260" || us.MNC3 != "260" {
		t.Fatalf("unexpected US MCC/MNC: %+v", us)
	}
	if us.EPDGHost != "epdg.epc.mnc260.mcc310.pub.3gppnetwork.org" {
		t.Fatalf("EPDGHost = %q", us.EPDGHost)
	}
	if us.NAI != "0310260123456789@nai.epc.mnc260.mcc310.3gppnetwork.org" {
		t.Fatalf("NAI = %q", us.NAI)
	}

	// UK Vodafone (2-digit MNC 15 -> zero-padded 015)
	uk, err := BuildSIMIdentity("234151234567890", 0)
	if err != nil {
		t.Fatal(err)
	}
	if uk.MCC != "234" || uk.MNC != "15" || uk.MNC3 != "015" {
		t.Fatalf("unexpected UK MCC/MNC: %+v", uk)
	}
	if uk.EPDGHost != "epdg.epc.mnc015.mcc234.pub.3gppnetwork.org" {
		t.Fatalf("EPDGHost = %q", uk.EPDGHost)
	}
}

func TestParseUSIMAuthResponse(t *testing.T) {
	// 0xDB <lenRES=8> <RES> <lenCK=16> <CK> <lenIK=16> <IK>
	resBytes := bytes.Repeat([]byte{0x11}, 8)
	ckBytes := bytes.Repeat([]byte{0x22}, 16)
	ikBytes := bytes.Repeat([]byte{0x33}, 16)
	var db []byte
	db = append(db, 0xDB, byte(len(resBytes)))
	db = append(db, resBytes...)
	db = append(db, byte(len(ckBytes)))
	db = append(db, ckBytes...)
	db = append(db, byte(len(ikBytes)))
	db = append(db, ikBytes...)

	got, err := ParseUSIMAuthResponse(db)
	if err != nil {
		t.Fatal(err)
	}
	if got.SyncFailure || !bytes.Equal(got.RES, resBytes) || !bytes.Equal(got.CK, ckBytes) || !bytes.Equal(got.IK, ikBytes) {
		t.Fatalf("unexpected 0xDB parse: %+v", got)
	}

	// 0xDC <lenAUTS=14> <AUTS>
	autsBytes := bytes.Repeat([]byte{0xAA}, 14)
	dc := append([]byte{0xDC, 14}, autsBytes...)
	gotSync, err := ParseUSIMAuthResponse(dc)
	if err != nil {
		t.Fatal(err)
	}
	if !gotSync.SyncFailure || !bytes.Equal(gotSync.AUTS, autsBytes) {
		t.Fatalf("unexpected 0xDC parse: %+v", gotSync)
	}
}

type fakeSIM struct {
	res AuthResult
}

func (f fakeSIM) Authenticate(_ context.Context, _, _ []byte) (AuthResult, error) {
	return f.res, nil
}

func TestEAPAKAAndAKAPrimeChallenge(t *testing.T) {
	randVal := bytes.Repeat([]byte{0x01}, 16)
	autnVal := bytes.Repeat([]byte{0x02}, 16)
	sim := fakeSIM{res: AuthResult{
		RES: bytes.Repeat([]byte{0x44}, 8),
		CK:  bytes.Repeat([]byte{0x55}, 16),
		IK:  bytes.Repeat([]byte{0x66}, 16),
	}}
	sess := &EAPAKASession{
		NAI:      "0310260123456789@nai.epc.mnc260.mcc310.3gppnetwork.org",
		NAIPrime: "6310260123456789@nai.epc.mnc260.mcc310.3gppnetwork.org",
		SIM:      sim,
	}

	// 1. EAP-AKA Challenge (type 23)
	_, kAut, _, _ := DeriveEAPAKAKeys(sess.NAI, sim.res.IK, sim.res.CK)
	reqAKA := buildAKAPacket(eapCodeRequest, 7, eapTypeAKA, akaSubtypeChallenge, []akaAttr{
		{typ: akaAttrRAND, body: append([]byte{0, 0}, randVal...)},
		{typ: akaAttrAUTN, body: append([]byte{0, 0}, autnVal...)},
		{typ: akaAttrMAC, body: make([]byte, 18)},
	})
	copy(reqAKA[len(reqAKA)-16:], computeAKAMAC(eapTypeAKA, kAut, reqAKA))

	respAKA, err := sess.HandleRequest(context.Background(), reqAKA)
	if err != nil {
		t.Fatalf("EAP-AKA HandleRequest failed: %v", err)
	}
	if respAKA[0] != eapCodeResponse || respAKA[4] != eapTypeAKA || respAKA[5] != akaSubtypeChallenge {
		t.Fatalf("unexpected EAP-AKA response header: %x", respAKA[:8])
	}
	if len(sess.MSK) != 64 {
		t.Fatalf("expected 64-byte MSK, got %d", len(sess.MSK))
	}

	// 2. EAP-AKA' Challenge (type 50)
	netName := "WLAN"
	kdfIn := append(binary.BigEndian.AppendUint16(nil, uint16(len(netName))), []byte(netName)...)
	ckP, ikP := DeriveCKIKPrime(sim.res.CK, sim.res.IK, netName, autnVal[:6])
	_, kAutP, _, _, _ := DeriveEAPAKAPrimeKeys(sess.NAIPrime, ikP, ckP)
	reqPrime := buildAKAPacket(eapCodeRequest, 8, eapTypeAKAPrime, akaSubtypeChallenge, []akaAttr{
		{typ: akaAttrRAND, body: append([]byte{0, 0}, randVal...)},
		{typ: akaAttrAUTN, body: append([]byte{0, 0}, autnVal...)},
		{typ: akaAttrKDFInput, body: kdfIn},
		{typ: akaAttrMAC, body: make([]byte, 18)},
	})
	copy(reqPrime[len(reqPrime)-16:], computeAKAMAC(eapTypeAKAPrime, kAutP, reqPrime))

	respPrime, err := sess.HandleRequest(context.Background(), reqPrime)
	if err != nil {
		t.Fatalf("EAP-AKA' HandleRequest failed: %v", err)
	}
	if respPrime[0] != eapCodeResponse || respPrime[4] != eapTypeAKAPrime || sess.UsedType != eapTypeAKAPrime {
		t.Fatalf("unexpected EAP-AKA' response: %x", respPrime[:8])
	}
}

func TestIKEv2CryptoAndCPReply(t *testing.T) {
	// DH Group 14 symmetry
	privA, pubA, err := generateDHKeyPair(dhGroup14)
	if err != nil {
		t.Fatal(err)
	}
	privB, pubB, err := generateDHKeyPair(dhGroup14)
	if err != nil {
		t.Fatal(err)
	}
	secA, err := computeDHSharedSecret(dhGroup14, privA, pubB)
	if err != nil {
		t.Fatal(err)
	}
	secB, err := computeDHSharedSecret(dhGroup14, privB, pubA)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(secA, secB) {
		t.Fatal("DH shared secrets mismatch")
	}

	// SK encrypt / decrypt roundtrip
	suite := ikeSuite{encrID: encrAESCBC, encrKeyLen: 32, prfID: prfHMACSHA256, integID: integHMACSHA256128, dhGroup: dhGroup14}
	var spiI, spiR [8]byte
	copy(spiI[:], "12345678")
	copy(spiR[:], "abcdefgh")
	keys := deriveIKEKeys(suite, bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), spiI, spiR, secA)

	enc, err := marshalEncryptedIKE(spiI, spiR, ikeExchAuth, ikeFlagInitiator, 1, suite, keys.skEi, keys.skAi, []ikePayload{
		{typ: plIDr, body: buildIDPayload(idFQDN, []byte("ims"))},
	})
	if err != nil {
		t.Fatal(err)
	}
	next, plain, err := decryptSKPayload(enc, suite, keys.skEi, keys.skAi)
	if err != nil {
		t.Fatal(err)
	}
	pls, err := parsePayloads(next, plain)
	if err != nil || len(pls) != 1 || pls[0].typ != plIDr || string(pls[0].body[4:]) != "ims" {
		t.Fatalf("decrypted payloads mismatch: %+v, err=%v", pls, err)
	}

	// CP_REPLY parsing (IMS IPv4 + P-CSCF IPv4 + P-CSCF IPv6)
	v6PCSCF := net.ParseIP("2001:4860:4860::8888").To16()
	var cp []byte
	cp = append(cp, cfgTypeReply, 0, 0, 0)
	cp = binary.BigEndian.AppendUint16(cp, cfgAttrInternalIP4Addr)
	cp = binary.BigEndian.AppendUint16(cp, 4)
	cp = append(cp, 10, 20, 30, 40)
	cp = binary.BigEndian.AppendUint16(cp, cfgAttrPCSCFIP4Addr)
	cp = binary.BigEndian.AppendUint16(cp, 4)
	cp = append(cp, 172, 16, 1, 2)
	cp = binary.BigEndian.AppendUint16(cp, cfgAttrPCSCFIP6Addr)
	cp = binary.BigEndian.AppendUint16(cp, 16)
	cp = append(cp, v6PCSCF...)

	var res TunnelResult
	parseCPReply(cp, &res)
	if len(res.IMSIPv4) != 1 || res.IMSIPv4[0].String() != "10.20.30.40" {
		t.Fatalf("IMSIPv4 = %v", res.IMSIPv4)
	}
	if len(res.PCSCFv4) != 1 || res.PCSCFv4[0].String() != "172.16.1.2" {
		t.Fatalf("PCSCFv4 = %v", res.PCSCFv4)
	}
	if len(res.PCSCFv6) != 1 || !res.PCSCFv6[0].Equal(v6PCSCF) {
		t.Fatalf("PCSCFv6 = %v", res.PCSCFv6)
	}

	// EF_DIR AID parsing sanity check
	efDir, _ := hex.DecodeString("61184F10A0000000871002FFFFFFFF890709000050045553494D")
	if aid := parseEFDirAID(efDir); aid != "A0000000871002FFFFFFFF8907090000" {
		t.Fatalf("parseEFDirAID = %q", aid)
	}
}

func TestESPEncryptDecryptAndIPv6UDP(t *testing.T) {
	srcIP := net.ParseIP("2607:fc20:7394:907b:ac39:8a5b:4b76:db02")
	dstIP := net.ParseIP("fd00:976a:2:151::5")
	payload := []byte("REGISTER sip:ims.mnc240.mcc310.3gppnetwork.org SIP/2.0\r\n\r\n")

	ipPkt, nextHdr, err := buildUDPIPPacket(srcIP, 34567, dstIP, 5060, payload)
	if err != nil || nextHdr != ipProtoIPv6 {
		t.Fatalf("buildUDPIPPacket failed: nextHdr=%d err=%v", nextHdr, err)
	}

	keysOut := ESPKeys{
		LocalSPI:   0x11223344,
		RemoteSPI:  0x55667788,
		EncrKeyLen: 16,
		IntegID:    integHMACSHA256128,
		EncrOut:    bytes.Repeat([]byte{0x1A}, 16),
		IntegOut:   bytes.Repeat([]byte{0x2B}, 32),
	}
	// Peer decrypts using reversed SPI/key direction.
	keysIn := ESPKeys{
		LocalSPI:   0x55667788,
		RemoteSPI:  0x11223344,
		EncrKeyLen: 16,
		IntegID:    integHMACSHA256128,
		EncrIn:     keysOut.EncrOut,
		IntegIn:    keysOut.IntegOut,
	}

	espPkt, err := EncryptESP(keysOut, 1, nextHdr, ipPkt)
	if err != nil {
		t.Fatalf("EncryptESP failed: %v", err)
	}
	gotNext, gotIP, err := DecryptESP(keysIn, espPkt)
	if err != nil || gotNext != ipProtoIPv6 {
		t.Fatalf("DecryptESP failed: next=%d err=%v", gotNext, err)
	}
	dg, ok := parseUDPIPPacket(gotNext, gotIP)
	if !ok || dg.srcPort != 34567 || dg.dstPort != 5060 || !bytes.Equal(dg.payload, payload) {
		t.Fatalf("parseUDPIPPacket mismatch: ok=%v dg=%+v", ok, dg)
	}
}

func TestIMSDigestAndSIPParsing(t *testing.T) {
	params := parseDigestParams(`Digest realm="msg.pc.t-mobile.com", nonce="QUFBQUFBQUFBQUFBQUFBQUJCQkJCQkJCQkJCQkJCQkI=", algorithm=AKAv1-MD5, qop="auth"`)
	if params["realm"] != "msg.pc.t-mobile.com" || params["algorithm"] != "AKAv1-MD5" || pickQop(params["qop"]) != "auth" {
		t.Fatalf("parseDigestParams = %+v", params)
	}
	digest := ComputeAKAv1MD5("310240353454717@msg.pc.t-mobile.com", "msg.pc.t-mobile.com", bytes.Repeat([]byte{0x44}, 8), "REGISTER", "sip:msg.pc.t-mobile.com", params["nonce"], "00000001", "abcdef12", "auth")
	if len(digest) != 32 {
		t.Fatalf("expected 32-hex MD5 digest, got %q", digest)
	}

	raw := "SIP/2.0 200 OK\r\n" +
		"P-Associated-URI: <sip:+12065550199@msg.pc.t-mobile.com>\r\n" +
		"P-Associated-URI: <tel:+12065550199>\r\n" +
		"Service-Route: <sip:orig@scscf.msg.pc.t-mobile.com:5060;lr>\r\n" +
		"Expires: 3600\r\n\r\n"
	resp, err := parseSIPResponse(raw)
	if err != nil || resp.statusCode != 200 || len(resp.allHeaders("P-Associated-URI")) != 2 {
		t.Fatalf("parseSIPResponse mismatch: %+v, err=%v", resp, err)
	}

	// Security-Server parsing + inner transport-mode ESP (ealg=null + hmac-sha-1-96)
	srv := parseSecurityServer("ipsec-3gpp;q=0.5;alg=hmac-sha-1-96;ealg=null;prot=esp;mod=trans;spi-c=1001;spi-s=1002;port-c=5061;port-s=5062")
	if srv == nil || srv.spiS != 1002 || srv.portS != 5062 || srv.alg != "hmac-sha-1-96" || srv.ealg != "null" {
		t.Fatalf("parseSecurityServer = %+v", srv)
	}
	saOut := &IPsec3GPPSA{ClientSPIC: 1001, ClientSPIS: 1002, ServerSPIC: 1001, ServerSPIS: 1002, Alg: "hmac-sha-1-96", EAlg: "null", IK: bytes.Repeat([]byte{0x77}, 16), CK: bytes.Repeat([]byte{0x88}, 16)}
	srcIP := net.ParseIP("2607:fc20:7394:907b:ac39:8a5b:4b76:db02")
	dstIP := net.ParseIP("fd00:976a:c202:1809::5")
	ipPkt, nextHdr, err := buildTransportESPIPPacket(srcIP, 34567, dstIP, 5062, saOut, 1, []byte("SIP/2.0 200 OK\r\n\r\n"))
	if err != nil || nextHdr != ipProtoIPv6 {
		t.Fatalf("buildTransportESPIPPacket err=%v", err)
	}
	dg, ok := parseUDPIPPacketWithInner(nextHdr, ipPkt, saOut)
	if !ok || string(dg.payload) != "SIP/2.0 200 OK\r\n\r\n" {
		t.Fatalf("parseUDPIPPacketWithInner failed: ok=%v dg=%+v", ok, dg)
	}
}

func TestRPDataAndSMSOverIP(t *testing.T) {
	// Test MO RP-DATA encode + decode roundtrip (with leading 00 SMSC byte stripped)
	submitHex := "0011000B916175426754F3000004F4F29C0E"
	rpBytes, err := EncodeRPDataMS2Net(42, "+12063130004", submitHex)
	if err != nil {
		t.Fatalf("EncodeRPDataMS2Net failed: %v", err)
	}
	dec, err := DecodeRPMessage(rpBytes)
	if err != nil {
		t.Fatalf("DecodeRPMessage failed: %v", err)
	}
	if dec.MTI != rpMTIDataMS2Net || dec.Ref != 42 || dec.HexPDU != submitHex {
		t.Fatalf("RP-DATA roundtrip mismatch: %+v", dec)
	}

	// Test MT RP-ACK encode + decode
	ack := EncodeRPAckMS2Net(7)
	decAck, err := DecodeRPMessage(ack)
	if err != nil || decAck.MTI != rpMTIAckMS2Net || decAck.Ref != 7 {
		t.Fatalf("RP-ACK mismatch: %+v err=%v", decAck, err)
	}

	// Test phone number extraction from P-Associated-URI
	num := extractPhoneNumber([]string{
		"<sip:310240353454717@ims.mnc240.mcc310.3gppnetwork.org>",
		"<sip:+16572476453@msg.pc.t-mobile.com>",
	})
	if num != "+16572476453" {
		t.Fatalf("extractPhoneNumber = %q, want +16572476453", num)
	}
}

func TestSDPAndG711RTP(t *testing.T) {
	ip6 := net.ParseIP("2607:fc20:8af8:8bc6:ac39:899b:6650:7b62")
	sdp := buildSDP(ip6, 40010, nil)
	parsed, err := parseSDP(sdp)
	if err != nil {
		t.Fatalf("parseSDP failed: %v", err)
	}
	if !parsed.RemoteIP.Equal(ip6) || parsed.RemotePort != 40010 || parsed.PayloadPT != rtpPayloadPCMU || parsed.DTMFPT != rtpPayloadDTMF {
		t.Fatalf("parseSDP mismatch: %+v", parsed)
	}

	// G.711 u-law & A-law RTP roundtrip sanity check
	pkt := make([]byte, 12+160)
	pkt[0] = 0x80
	pkt[1] = rtpPayloadPCMU
	for i := 0; i < 160; i++ {
		pkt[12+i] = linearToMuLaw(int16(i * 100))
	}
	pcm := decodeRTPToPCM(pkt)
	if len(pcm) != 320 {
		t.Fatalf("expected 320B PCM frame, got %d", len(pcm))
	}

	if caller := extractCallerNumber(`<tel:+12065550199>`, `"Alice" <sip:+12065550199@msg.pc.t-mobile.com>;tag=abc`); caller != "+12065550199" {
		t.Fatalf("extractCallerNumber = %q", caller)
	}
}

func TestIMSRegisterCapabilityTagsAndSize(t *testing.T) {
	ip6 := net.ParseIP("2607:fc20:8af8:8bc6:ac39:899b:6650:7b62")
	imsID := IMSIdentity{
		IMPI:   "310240353454717@msg.pc.t-mobile.com",
		IMPU:   "sip:310240353454717@msg.pc.t-mobile.com",
		Domain: "msg.pc.t-mobile.com",
		Source: "isim",
	}
	secClient := buildSecurityClientHeader(1001, 1002, 37321, 37322)
	secVerify := "ipsec-3gpp;q=0.5;alg=hmac-sha-1-96;prot=esp;mod=trans;ealg=aes-cbc;spi-c=4121253108;spi-s=4121253109;port-c=65528;port-s=65529"
	auth := `Digest username="310240353454717@msg.pc.t-mobile.com", realm="msg.pc.t-mobile.com", nonce="QUFBQUFBQUFBQUFBQUFBQUJCQkJCQkJCQkJCQkJCQkI=", uri="sip:msg.pc.t-mobile.com", response="0123456789abcdef0123456789abcdef", algorithm=AKAv1-MD5`
	reg := buildIMSRegister(ip6, 37321, 37322, imsID, "aabbccdd11223344", "11223344", 2, auth, secClient, secVerify)
	for _, want := range []string{
		`;audio;+g.3gpp.icsi-ref="urn%3Aurn-7%3A3gpp-service.ims.icsi.mmtel";+g.3gpp.smsip`,
		`Allow: INVITE,ACK,CANCEL,BYE,PRACK,UPDATE,MESSAGE,OPTIONS`,
		`Require: sec-agree`,
	} {
		if !strings.Contains(reg, want) {
			t.Fatalf("REGISTER missing %q:\n%s", want, reg)
		}
	}
	// Keep REGISTER #2 compact under 1230B so double-ESP + IPv6 + IPv4 stays well below 1492B MTU.
	if len(reg) >= 1230 {
		t.Fatalf("REGISTER #2 payload too large: %dB", len(reg))
	}

	sdp := buildSDP(ip6, 37332, nil)
	inv := buildSIPInvite(ip6, 37321, 37322, "sip:+14089057328@msg.pc.t-mobile.com;user=phone", "sip:+16572476453@msg.pc.t-mobile.com", []string{"<sip:orig@scscf.msg.pc.t-mobile.com:5060;lr>"}, secVerify, "callid1234", "tag12", 11, sdp)
	if len(inv) >= 1200 {
		t.Fatalf("INVITE payload too large for MTU: %dB\n%s", len(inv), inv)
	}
}

func TestIPv6FragmentReassembly(t *testing.T) {
	srcIP := net.ParseIP("fd00:976a:c202:1809::5")
	dstIP := net.ParseIP("2607:fc20:fd3f:2b4:ac39:c44a:4b6a:4b68")
	payload := bytes.Repeat([]byte("A"), 1400)
	udpLen := 8 + len(payload)
	udp := make([]byte, udpLen)
	binary.BigEndian.PutUint16(udp[0:2], 5060)
	binary.BigEndian.PutUint16(udp[2:4], 37322)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpLen))
	copy(udp[8:], payload)

	// Split UDP into 2 IPv6 fragments (800B + rest)
	split := 800
	buildFrag := func(offsetBytes int, more bool, data []byte) []byte {
		ip := make([]byte, 40+8+len(data))
		ip[0] = 0x60
		binary.BigEndian.PutUint16(ip[4:6], uint16(8+len(data)))
		ip[6] = ipProtoIPv6Frag
		ip[7] = 64
		copy(ip[8:24], srcIP.To16())
		copy(ip[24:40], dstIP.To16())
		ip[40] = ipProtoUDP
		offFlags := uint16(offsetBytes)
		if more {
			offFlags |= 0x0001
		}
		binary.BigEndian.PutUint16(ip[42:44], offFlags)
		binary.BigEndian.PutUint32(ip[44:48], 0x12345678)
		copy(ip[48:], data)
		return ip
	}

	reasm := newIPv6FragReassembler()
	// Deliver fragment 2 before fragment 1 (out-of-order)
	if _, ok := parseUDPIPPacketWithFragLog(ipProtoIPv6, buildFrag(split, false, udp[split:]), nil, reasm, nil); ok {
		t.Fatalf("expected incomplete after first fragment")
	}
	dg, ok := parseUDPIPPacketWithFragLog(ipProtoIPv6, buildFrag(0, true, udp[:split]), nil, reasm, nil)
	if !ok || dg.dstPort != 37322 || !bytes.Equal(dg.payload, payload) {
		t.Fatalf("reassembly mismatch: ok=%v len=%d", ok, len(dg.payload))
	}
}

func TestSIPOverTCPHandshakeAndFraming(t *testing.T) {
	pcscfIP := net.ParseIP("fd00:976a:c202:1809::5")
	ueIP := net.ParseIP("2607:fc20:bf69:2f57:ac39:d5fa:986a:780c")
	var sentToPCSCF [][]byte
	var receivedSIP [][]byte
	var replyFn func([]byte) error

	mgr := newSIPTCPManager(
		func(dstIP net.IP, srcPort, dstPort uint16, tcpSegment []byte) error {
			if !dstIP.Equal(pcscfIP) || srcPort != 37322 || dstPort != 55000 {
				t.Fatalf("unexpected TCP reply tuple dst=%s srcPort=%d dstPort=%d", dstIP, srcPort, dstPort)
			}
			sentToPCSCF = append(sentToPCSCF, append([]byte(nil), tcpSegment...))
			return nil
		},
		func(msg tcpMsg) {
			receivedSIP = append(receivedSIP, msg.payload)
			replyFn = msg.reply
		},
		nil,
	)

	// 1. P-CSCF sends TCP SYN wrapped inside inner ipsec-3gpp ESP
	sa := &IPsec3GPPSA{
		ClientSPIC: 1001, ClientSPIS: 1002,
		ServerSPIC: 2001, ServerSPIS: 2002,
		PortC: 37321, PortS: 37322,
		Alg: "hmac-sha-1-96", EAlg: "null",
		IK: bytes.Repeat([]byte{0x55}, 16),
		CK: bytes.Repeat([]byte{0x66}, 16),
	}
	synSeg := buildTCPSegment(55000, 37322, 1000, 0, tcpSYN, false, nil)
	synESP, err := encryptTransportESP(&IPsec3GPPSA{
		ServerSPIS: sa.ClientSPIS, Alg: sa.Alg, EAlg: sa.EAlg, IK: sa.IK, CK: sa.CK,
	}, 1, ipProtoTCP, synSeg)
	if err != nil {
		t.Fatal(err)
	}
	// Build IPv6 outer packet carrying inner ESP
	ip6 := make([]byte, 40+len(synESP))
	ip6[0] = 0x60
	binary.BigEndian.PutUint16(ip6[4:6], uint16(len(synESP)))
	ip6[6] = ipProtoESP
	ip6[7] = 64
	copy(ip6[8:24], pcscfIP.To16())
	copy(ip6[24:40], ueIP.To16())
	copy(ip6[40:], synESP)

	parseUDPIPPacketWithTCP(ipProtoIPv6, ip6, sa, nil, mgr, nil)
	if len(sentToPCSCF) != 1 || (sentToPCSCF[0][13]&(tcpSYN|tcpACK)) != (tcpSYN|tcpACK) {
		t.Fatalf("expected SYN+ACK reply, got %d packets", len(sentToPCSCF))
	}

	// 2. P-CSCF sends a large 1850B INVITE split across two TCP segments (out-of-order test)
	sdp := strings.Repeat("a=rtpmap:96 AMR-WB/16000\r\n", 50)
	inv := "INVITE sip:+16572476453@2607::1:37322 SIP/2.0\r\n" +
		"Via: SIP/2.0/TCP [fd00:976a:c202:1809::5]:5060;branch=z9hG4bK123\r\n" +
		"Call-ID: bigcall123\r\n" +
		"CSeq: 1 INVITE\r\n" +
		"Content-Type: application/sdp\r\n" +
		"Content-Length: " + strconv.Itoa(len(sdp)) + "\r\n\r\n" + sdp
	if len(inv) < 1500 {
		t.Fatalf("expected large INVITE, got %d", len(inv))
	}
	part1 := []byte(inv[:900])
	part2 := []byte(inv[900:])
	mgr.handlePacket(pcscfIP, buildTCPSegment(55000, 37322, 1001+900, 0, tcpPSH|tcpACK, false, part2))
	if len(receivedSIP) != 0 {
		t.Fatalf("expected 0 frames before first segment arrives")
	}
	mgr.handlePacket(pcscfIP, buildTCPSegment(55000, 37322, 1001, 0, tcpACK, false, part1))
	if len(receivedSIP) != 1 || string(receivedSIP[0]) != inv {
		t.Fatalf("expected 1 complete INVITE (%dB), got %d frames", len(inv), len(receivedSIP))
	}

	// 3. Reply 180 Ringing back over the same TCP connection
	if replyFn == nil {
		t.Fatal("missing TCP replyFn")
	}
	if err := replyFn([]byte("SIP/2.0 180 Ringing\r\nContent-Length: 0\r\n\r\n")); err != nil {
		t.Fatalf("replyFn failed: %v", err)
	}
	if len(sentToPCSCF) < 3 {
		t.Fatalf("expected SYN+ACK, ACK, and 180 Ringing TCP segment, got %d", len(sentToPCSCF))
	}
}

func TestIPsec3GPPSA4SelectionAndSDPAnswer(t *testing.T) {
	sa := &IPsec3GPPSA{
		ClientSPIC: 0x1001, ClientSPIS: 0x1002,
		ServerSPIC: 0x2001, ServerSPIS: 0x2002,
		PortC: 37321, PortS: 37322,
		ServerPortC: 65528, ServerPortS: 65529,
		Alg: "hmac-sha-1-96", EAlg: "aes-cbc",
		IK: bytes.Repeat([]byte{0x11}, 16),
		CK: bytes.Repeat([]byte{0x22}, 16),
	}
	ueIP := net.ParseIP("2607:fc20:bf69:2f57:ac39:d5fa:986a:780c")
	pcscfIP := net.ParseIP("fd00:976a:c202:1809::5")

	// SA1: UE PortC -> P-CSCF ServerPortS MUST use ServerSPIS (0x2002) and seqOut=1
	if got := sa.outboundSPI(sa.PortC); got != sa.ServerSPIS {
		t.Fatalf("SA1 SPI = 0x%x, want 0x%x", got, sa.ServerSPIS)
	}
	ip1, _, err := buildTransportESPPacket(ueIP, pcscfIP, sa, sa.outboundSPI(sa.PortC), sa.nextOutboundSeq(sa.PortC), ipProtoUDP, []byte("12345678"))
	if err != nil {
		t.Fatal(err)
	}
	if spi1 := binary.BigEndian.Uint32(ip1[40:44]); spi1 != sa.ServerSPIS {
		t.Fatalf("SA1 ESP header SPI = 0x%x, want 0x%x", spi1, sa.ServerSPIS)
	}
	if seq1 := binary.BigEndian.Uint32(ip1[44:48]); seq1 != 1 {
		t.Fatalf("SA1 ESP seq = %d, want 1", seq1)
	}

	// SA4: UE PortS -> P-CSCF ServerPortC MUST use ServerSPIC (0x2001) and independent seqOutC=1
	if got := sa.outboundSPI(sa.PortS); got != sa.ServerSPIC {
		t.Fatalf("SA4 SPI = 0x%x, want 0x%x", got, sa.ServerSPIC)
	}
	synAck := buildTCPSegment(sa.PortS, sa.ServerPortC, 100, 200, tcpSYN|tcpACK, true, nil)
	ip4, _, err := buildTransportESPPacket(ueIP, pcscfIP, sa, sa.outboundSPI(sa.PortS), sa.nextOutboundSeq(sa.PortS), ipProtoTCP, synAck)
	if err != nil {
		t.Fatal(err)
	}
	if spi4 := binary.BigEndian.Uint32(ip4[40:44]); spi4 != sa.ServerSPIC {
		t.Fatalf("SA4 ESP header SPI = 0x%x, want 0x%x", spi4, sa.ServerSPIC)
	}
	if seq4 := binary.BigEndian.Uint32(ip4[44:48]); seq4 != 1 {
		t.Fatalf("SA4 independent ESP seq = %d, want 1", seq4)
	}

	// RTP/AVPF + QoS precondition SDP matching
	offer := "v=0\r\no=- 1 1 IN IP6 fd00::1\r\ns=-\r\nc=IN IP6 fd00::1\r\nt=0 0\r\n" +
		"m=audio 45000 RTP/AVPF 104 97 0 101\r\n" +
		"a=rtpmap:0 PCMU/8000\r\na=rtpmap:101 telephone-event/8000\r\n" +
		"a=curr:qos local none\r\na=des:qos mandatory local sendrecv\r\n"
	parsed, err := parseSDP(offer)
	if err != nil {
		t.Fatalf("parseSDP RTP/AVPF failed: %v", err)
	}
	if parsed.Proto != "RTP/AVPF" || !parsed.HasQoS || parsed.PayloadPT != rtpPayloadPCMU {
		t.Fatalf("parsed = %+v", parsed)
	}
	ans := buildSDPAnswer(ueIP, 37332, []byte{parsed.PayloadPT, rtpPayloadDTMF}, parsed)
	if !strings.Contains(ans, "m=audio 37332 RTP/AVPF 0 101") || !strings.Contains(ans, "a=curr:qos local sendrecv") {
		t.Fatalf("unexpected SDP answer:\n%s", ans)
	}
}

func TestRPAck3GPP24341AndCompactHeaders(t *testing.T) {
	// 1. RP-ACK MS->Net includes 3GPP TS 24.011 RP-User-Data (SMS-DELIVER-REPORT)
	ack := EncodeRPAckMS2Net(9)
	wantAck := []byte{rpMTIAckMS2Net, 9, 0x41, 0x02, 0x00, 0x00}
	if !bytes.Equal(ack, wantAck) {
		t.Fatalf("EncodeRPAckMS2Net = %x, want %x", ack, wantAck)
	}
	dec, err := DecodeRPMessage(ack)
	if err != nil || dec.MTI != rpMTIAckMS2Net || dec.Ref != 9 {
		t.Fatalf("DecodeRPMessage(RP-ACK) = %+v err=%v", dec, err)
	}

	// 2. extractSIPURI + buildSIPMessage for RP-ACK uses PAI/From URI and In-Reply-To
	pai := `"SMSC" <sip:+12063130004@msg.pc.t-mobile.com;user=phone>`
	target := extractSIPURI(pai)
	if target != "sip:+12063130004@msg.pc.t-mobile.com;user=phone" {
		t.Fatalf("extractSIPURI = %q", target)
	}
	ip6 := net.ParseIP("2607:fc20:39c6:3bd3:ac39:90a3:4bd1:7be4")
	msg := string(buildSIPMessage(ip6, 46768, target, "sip:+16572476453@msg.pc.t-mobile.com", []string{"<sip:orig@scscf.msg.pc.t-mobile.com:5060;lr>"}, "ipsec-3gpp;alg=hmac-sha-1-96", "ackcall1", "tag1", 12, "orig-call-id-99", ack))
	for _, want := range []string{
		"MESSAGE sip:+12063130004@msg.pc.t-mobile.com;user=phone SIP/2.0\r\n",
		"To: <sip:+12063130004@msg.pc.t-mobile.com;user=phone>\r\n",
		"In-Reply-To: orig-call-id-99\r\n",
		"Request-Disposition: no-fork\r\n",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("RP-ACK SIP MESSAGE missing %q:\n%s", want, msg)
		}
	}

	// 3. Compact RFC 3261 SIP headers (c, l, f, t, i)
	rawCompact := "MESSAGE sip:310240353454717@[2607::1]:46769 SIP/2.0\r\n" +
		"f: <sip:+12063130004@msg.pc.t-mobile.com>;tag=abc\r\n" +
		"t: <sip:+16572476453@msg.pc.t-mobile.com>\r\n" +
		"i: compact-cid-1\r\n" +
		"c: application/vnd.3gpp.sms\r\n" +
		"l: 6\r\n\r\n" + string(wantAck)
	pkt, err := parseSIPPacket([]byte(rawCompact))
	if err != nil {
		t.Fatalf("parseSIPPacket compact failed: %v", err)
	}
	if pkt.first("content-type") != "application/vnd.3gpp.sms" || pkt.first("call-id") != "compact-cid-1" || len(pkt.body) != 6 {
		t.Fatalf("compact header normalization failed: ct=%q cid=%q len=%d", pkt.first("content-type"), pkt.first("call-id"), len(pkt.body))
	}
}

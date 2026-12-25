package vowifi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"net"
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

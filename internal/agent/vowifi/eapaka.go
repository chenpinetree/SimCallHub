package vowifi

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

// EAP codes and types (RFC 3748, RFC 4187, RFC 5448).
const (
	eapCodeRequest  = 1
	eapCodeResponse = 2
	eapCodeSuccess  = 3
	eapCodeFailure  = 4

	eapTypeIdentity = 1
	eapTypeAKA      = 23
	eapTypeAKAPrime = 50

	// EAP-AKA / EAP-AKA' subtypes.
	akaSubtypeChallenge           = 1
	akaSubtypeAuthReject          = 2
	akaSubtypeSyncFailure         = 4
	akaSubtypeIdentity            = 5
	akaSubtypeNotification        = 12
	akaSubtypeClientError         = 14

	// EAP-AKA / EAP-AKA' attribute types.
	akaAttrRAND      = 1
	akaAttrAUTN      = 2
	akaAttrRES       = 3
	akaAttrAUTS      = 4
	akaAttrMAC       = 11
	akaAttrIdentity  = 14
	akaAttrKDFInput  = 23
	akaAttrKDF       = 24
)

// SIMAuthBackend abstracts USIM 3G AUTHENTICATE for testing and real hardware.
type SIMAuthBackend interface {
	Authenticate(ctx context.Context, randVal, autn []byte) (AuthResult, error)
}

// EAPAKASession handles EAP-AKA (RFC 4187) and EAP-AKA' (RFC 5448) exchanges.
type EAPAKASession struct {
	NAI      string // EAP-AKA identity (0<IMSI>@...)
	NAIPrime string // EAP-AKA' identity (6<IMSI>@...)
	SIM      SIMAuthBackend

	MSK      []byte
	EMSK     []byte
	UsedType byte // eapTypeAKA or eapTypeAKAPrime
}

// HandleRequest processes an incoming EAP Request packet and returns the EAP Response packet.
func (s *EAPAKASession) HandleRequest(ctx context.Context, req []byte) ([]byte, error) {
	if len(req) < 5 {
		return nil, fmt.Errorf("EAP packet too short (%d bytes)", len(req))
	}
	code := req[0]
	id := req[1]
	length := int(binary.BigEndian.Uint16(req[2:4]))
	if length > len(req) || length < 5 {
		return nil, fmt.Errorf("invalid EAP length %d (packet %d)", length, len(req))
	}
	req = req[:length]
	if code != eapCodeRequest {
		return nil, fmt.Errorf("unexpected EAP code %d", code)
	}
	eapType := req[4]
	switch eapType {
	case eapTypeIdentity:
		// Respond with standard EAP-AKA NAI.
		return buildEAPIdentityResponse(id, s.NAI), nil
	case eapTypeAKA, eapTypeAKAPrime:
		return s.handleAKA(ctx, id, eapType, req)
	default:
		return nil, fmt.Errorf("unsupported EAP type %d", eapType)
	}
}

func (s *EAPAKASession) handleAKA(ctx context.Context, id, eapType byte, pkt []byte) ([]byte, error) {
	if len(pkt) < 8 {
		return nil, errors.New("EAP-AKA packet missing subtype header")
	}
	subtype := pkt[5]
	attrs, err := parseAKAAttrs(pkt[8:])
	if err != nil {
		return nil, err
	}
	identity := s.NAI
	if eapType == eapTypeAKAPrime && s.NAIPrime != "" {
		identity = s.NAIPrime
	}

	switch subtype {
	case akaSubtypeIdentity:
		return buildAKAPacket(eapCodeResponse, id, eapType, akaSubtypeIdentity, []akaAttr{
			encodeAKAIdentityAttr(identity),
		}), nil

	case akaSubtypeNotification:
		return buildAKAPacket(eapCodeResponse, id, eapType, akaSubtypeNotification, nil), nil

	case akaSubtypeChallenge:
		randVal := attrs[akaAttrRAND]
		autn := attrs[akaAttrAUTN]
		if len(randVal) < 18 || len(autn) < 18 {
			return nil, errors.New("EAP-AKA Challenge missing AT_RAND or AT_AUTN")
		}
		randBytes := randVal[2:18]
		autnBytes := autn[2:18]

		authRes, err := s.SIM.Authenticate(ctx, randBytes, autnBytes)
		if err != nil {
			return nil, fmt.Errorf("SIM Authenticate failed: %w", err)
		}
		if authRes.SyncFailure {
			return buildAKAPacket(eapCodeResponse, id, eapType, akaSubtypeSyncFailure, []akaAttr{
				{typ: akaAttrAUTS, body: authRes.AUTS},
			}), nil
		}

		var kAut, msk, emsk []byte
		if eapType == eapTypeAKAPrime {
			netName := extractKDFInput(attrs[akaAttrKDFInput])
			if netName == "" {
				netName = "WLAN"
			}
			ckPrime, ikPrime := DeriveCKIKPrime(authRes.CK, authRes.IK, netName, autnBytes[:6])
			_, kAut, _, msk, emsk = DeriveEAPAKAPrimeKeys(identity, ikPrime, ckPrime)
		} else {
			_, kAut, msk, emsk = DeriveEAPAKAKeys(identity, authRes.IK, authRes.CK)
		}

		// Verify server AT_MAC if present.
		if macVal, ok := attrs[akaAttrMAC]; ok && len(macVal) >= 18 {
			wantMAC := macVal[2:18]
			if !verifyAKAMAC(eapType, kAut, pkt, wantMAC) {
				return nil, errors.New("EAP-AKA server AT_MAC verification failed")
			}
		}

		s.MSK = msk
		s.EMSK = emsk
		s.UsedType = eapType

		respAttrs := []akaAttr{
			encodeAKARESAttr(authRes.RES),
			{typ: akaAttrMAC, body: make([]byte, 18)}, // 2B reserved + 16B MAC placeholder
		}
		resp := buildAKAPacket(eapCodeResponse, id, eapType, akaSubtypeChallenge, respAttrs)
		mac := computeAKAMAC(eapType, kAut, resp)
		// Place MAC into the last 16 bytes of AT_MAC (which is the last attribute).
		copy(resp[len(resp)-16:], mac)
		return resp, nil

	default:
		return nil, fmt.Errorf("unsupported EAP-AKA subtype %d", subtype)
	}
}

type akaAttr struct {
	typ  byte
	body []byte // value after 2-byte (type, len) header
}

func parseAKAAttrs(data []byte) (map[byte][]byte, error) {
	out := map[byte][]byte{}
	for off := 0; off < len(data); {
		if off+2 > len(data) {
			return nil, errors.New("truncated EAP-AKA attribute header")
		}
		typ := data[off]
		words := int(data[off+1])
		if words == 0 || off+words*4 > len(data) {
			return nil, fmt.Errorf("invalid EAP-AKA attribute %d length %d", typ, words)
		}
		out[typ] = data[off+2 : off+words*4]
		off += words * 4
	}
	return out, nil
}

func buildEAPIdentityResponse(id byte, identity string) []byte {
	pkt := make([]byte, 5+len(identity))
	pkt[0] = eapCodeResponse
	pkt[1] = id
	binary.BigEndian.PutUint16(pkt[2:4], uint16(len(pkt)))
	pkt[4] = eapTypeIdentity
	copy(pkt[5:], identity)
	return pkt
}

func buildAKAPacket(code, id, eapType, subtype byte, attrs []akaAttr) []byte {
	var body []byte
	for _, a := range attrs {
		total := 2 + len(a.body)
		pad := (4 - (total % 4)) % 4
		words := (total + pad) / 4
		buf := make([]byte, words*4)
		buf[0] = a.typ
		buf[1] = byte(words)
		copy(buf[2:], a.body)
		body = append(body, buf...)
	}
	pkt := make([]byte, 8+len(body))
	pkt[0] = code
	pkt[1] = id
	binary.BigEndian.PutUint16(pkt[2:4], uint16(len(pkt)))
	pkt[4] = eapType
	pkt[5] = subtype
	// pkt[6:8] reserved = 0
	copy(pkt[8:], body)
	return pkt
}

func encodeAKAIdentityAttr(identity string) akaAttr {
	b := make([]byte, 2+len(identity))
	binary.BigEndian.PutUint16(b[0:2], uint16(len(identity)))
	copy(b[2:], identity)
	return akaAttr{typ: akaAttrIdentity, body: b}
}

func encodeAKARESAttr(res []byte) akaAttr {
	b := make([]byte, 2+len(res))
	binary.BigEndian.PutUint16(b[0:2], uint16(len(res)*8)) // length in bits per RFC 4187 §10.8
	copy(b[2:], res)
	return akaAttr{typ: akaAttrRES, body: b}
}

func extractKDFInput(val []byte) string {
	if len(val) < 2 {
		return ""
	}
	n := int(binary.BigEndian.Uint16(val[0:2]))
	if 2+n > len(val) {
		n = len(val) - 2
	}
	return string(val[2 : 2+n])
}

func computeAKAMAC(eapType byte, kAut, pkt []byte) []byte {
	if eapType == eapTypeAKAPrime {
		h := hmac.New(sha256.New, kAut)
		h.Write(pkt)
		return h.Sum(nil)[:16]
	}
	h := hmac.New(sha1.New, kAut)
	h.Write(pkt)
	return h.Sum(nil)[:16]
}

func verifyAKAMAC(eapType byte, kAut, pkt, wantMAC []byte) bool {
	// Zero out the 16-byte MAC value in a copy of pkt before computing HMAC.
	cp := append([]byte(nil), pkt...)
	for off := 8; off+2 <= len(cp); {
		typ := cp[off]
		words := int(cp[off+1])
		if words == 0 || off+words*4 > len(cp) {
			break
		}
		if typ == akaAttrMAC && words*4 >= 20 {
			for i := off + 4; i < off+20; i++ {
				cp[i] = 0
			}
			break
		}
		off += words * 4
	}
	got := computeAKAMAC(eapType, kAut, cp)
	return hmac.Equal(got, wantMAC)
}

// DeriveEAPAKAKeys derives (K_encr, K_aut, MSK, EMSK) per RFC 4187 §7 using FIPS 186-2 PRF.
func DeriveEAPAKAKeys(identity string, ik, ck []byte) (kEncr, kAut, msk, emsk []byte) {
	h := sha1.New()
	h.Write([]byte(identity))
	h.Write(ik)
	h.Write(ck)
	mk := h.Sum(nil) // 20 bytes
	out := fips1862PRF(mk, 160)
	return out[0:16], out[16:32], out[32:96], out[96:160]
}

// fips1862PRF implements the FIPS 186-2 Appendix 3.1 PRF with SHA-1 G(t, c) as required by RFC 4187.
func fips1862PRF(xkey []byte, outLen int) []byte {
	key := make([]byte, 20)
	copy(key, xkey)
	var out []byte
	for len(out) < outLen {
		for i := 0; i < 2; i++ {
			var block [64]byte
			copy(block[:20], key)
			w := sha1G(block[:])
			out = append(out, w...)
			// XKEY = (1 + XKEY + w) mod 2^160
			var carry uint16 = 1
			for j := 19; j >= 0; j-- {
				sum := uint16(key[j]) + uint16(w[j]) + carry
				key[j] = byte(sum)
				carry = sum >> 8
			}
		}
	}
	return out[:outLen]
}

// sha1G computes one unpadded SHA-1 compression step with standard IV (FIPS 186-2 G(t, c)).
func sha1G(block []byte) []byte {
	var w [80]uint32
	for i := 0; i < 16; i++ {
		w[i] = binary.BigEndian.Uint32(block[i*4 : i*4+4])
	}
	for i := 16; i < 80; i++ {
		x := w[i-3] ^ w[i-8] ^ w[i-14] ^ w[i-16]
		w[i] = (x << 1) | (x >> 31)
	}
	a, b, c, d, e := uint32(0x67452301), uint32(0xEFCDAB89), uint32(0x98BADCFE), uint32(0x10325476), uint32(0xC3D2E1F0)
	for i := 0; i < 80; i++ {
		var f, k uint32
		switch {
		case i < 20:
			f = (b & c) | ((^b) & d)
			k = 0x5A827999
		case i < 40:
			f = b ^ c ^ d
			k = 0x6ED9EBA1
		case i < 60:
			f = (b & c) | (b & d) | (c & d)
			k = 0x8F1BBCDC
		default:
			f = b ^ c ^ d
			k = 0xCA62C1D6
		}
		temp := ((a << 5) | (a >> 27)) + f + e + k + w[i]
		e, d, c, b, a = d, c, (b<<30)|(b>>2), a, temp
	}
	out := make([]byte, 20)
	binary.BigEndian.PutUint32(out[0:4], a+0x67452301)
	binary.BigEndian.PutUint32(out[4:8], b+0xEFCDAB89)
	binary.BigEndian.PutUint32(out[8:12], c+0x98BADCFE)
	binary.BigEndian.PutUint32(out[12:16], d+0x10325476)
	binary.BigEndian.PutUint32(out[16:20], e+0xC3D2E1F0)
	return out
}

// DeriveCKIKPrime computes CK' and IK' per 3GPP TS 33.402 Annex A.2 / RFC 5448 §3.3.
func DeriveCKIKPrime(ck, ik []byte, networkName string, sqnXorAK []byte) (ckPrime, ikPrime []byte) {
	key := make([]byte, 0, len(ck)+len(ik))
	key = append(key, ck...)
	key = append(key, ik...)

	s := make([]byte, 0, 1+len(networkName)+2+len(sqnXorAK)+2)
	s = append(s, 0x20) // FC
	s = append(s, []byte(networkName)...)
	s = binary.BigEndian.AppendUint16(s, uint16(len(networkName)))
	s = append(s, sqnXorAK...)
	s = binary.BigEndian.AppendUint16(s, uint16(len(sqnXorAK)))

	mac := hmac.New(sha256.New, key)
	mac.Write(s)
	sum := mac.Sum(nil) // 32 bytes
	return sum[:16], sum[16:32]
}

// DeriveEAPAKAPrimeKeys derives (K_encr, K_aut, K_re, MSK, EMSK) per RFC 5448 §3.3.
func DeriveEAPAKAPrimeKeys(identity string, ikPrime, ckPrime []byte) (kEncr, kAut, kRe, msk, emsk []byte) {
	key := make([]byte, 0, len(ikPrime)+len(ckPrime))
	key = append(key, ikPrime...)
	key = append(key, ckPrime...)

	seed := append([]byte("EAP-AKA'"), []byte(identity)...)
	out := prfPrimeSHA256(key, seed, 208)
	return out[0:16], out[16:48], out[48:80], out[80:144], out[144:208]
}

func prfPrimeSHA256(key, seed []byte, outLen int) []byte {
	var out, prev []byte
	for counter := byte(1); len(out) < outLen; counter++ {
		h := hmac.New(sha256.New, key)
		h.Write(prev)
		h.Write(seed)
		h.Write([]byte{counter})
		prev = h.Sum(nil)
		out = append(out, prev...)
	}
	return out[:outLen]
}

package vowifi

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// ATRunner executes raw AT commands against a cellular modem.
// Both *modem.Modem (via Raw) and *modem.Session (via Command) can be adapted to it.
type ATRunner interface {
	RunAT(ctx context.Context, cmd string, timeout time.Duration) ([]string, error)
}

const (
	// Standard 3GPP USIM and ISIM AID prefixes (TS 31.101 / TS 31.102 / TS 31.103).
	USIMAIDPrefix = "A0000000871002"
	ISIMAIDPrefix = "A0000000871004"

	apduTimeout = 8 * time.Second
)

// SIMIdentity holds the SIM parameters needed to discover ePDG and authenticate over SWu.
type SIMIdentity struct {
	IMSI     string
	MCC      string
	MNC      string // 2 or 3 digits as stored on SIM
	MNC3     string // 3-digit zero-padded MNC used in 3GPP FQDNs
	MNCLen   int
	EPDGHost string
	NAI      string // EAP-AKA NAI: 0<IMSI>@nai.epc.mnc<MNC3>.mcc<MCC>.3gppnetwork.org
	NAIPrime string // EAP-AKA' NAI: 6<IMSI>@nai.epc.mnc<MNC3>.mcc<MCC>.3gppnetwork.org
}

// AuthResult is the parsed output of a 3GPP USIM AUTHENTICATE (3G context) APDU.
type AuthResult struct {
	SyncFailure bool
	RES         []byte
	CK          []byte
	IK          []byte
	Kc          []byte
	AUTS        []byte
}

// IMSIdentity holds the IMPI, IMPU, and Home Domain used for IMS SIP REGISTER.
type IMSIdentity struct {
	IMPI   string
	IMPU   string
	Domain string
	Source string // "isim" or "imsi-derived"
}

// DeriveIMSIdentity derives standard 3GPP TS 23.003 IMS identity from SIMIdentity.
func DeriveIMSIdentity(id SIMIdentity) IMSIdentity {
	domain := fmt.Sprintf("ims.mnc%s.mcc%s.3gppnetwork.org", id.MNC3, id.MCC)
	return IMSIdentity{
		IMPI:   id.IMSI + "@" + domain,
		IMPU:   "sip:" + id.IMSI + "@" + domain,
		Domain: domain,
		Source: "imsi-derived",
	}
}

// ReadIMSIdentity tries to read EF_IMPI (6F02), EF_DOMAIN (6F03), EF_IMPU (6F04)
// from an ISIM application on the SIM, falling back to IMSI derivation if absent.
func ReadIMSIdentity(ctx context.Context, at ATRunner, id SIMIdentity) IMSIdentity {
	fallback := DeriveIMSIdentity(id)
	aids := discoverAIDsByPrefix(ctx, at, ISIMAIDPrefix)
	aids = append(aids, ISIMAIDPrefix)
	var ch *USIMAuthenticator
	for _, aid := range aids {
		lines, err := at.RunAT(ctx, fmt.Sprintf(`AT+CCHO="%s"`, aid), apduTimeout)
		if err != nil {
			continue
		}
		if sid := parseCCHOSession(lines); sid >= 0 {
			ch = &USIMAuthenticator{at: at, sessionID: sid, aid: aid}
			break
		}
	}
	if ch == nil {
		return fallback
	}
	defer ch.Close(ctx)

	impi := readISIMTLVString(ctx, ch, "6F02", false)
	domain := readISIMTLVString(ctx, ch, "6F03", false)
	impu := readISIMTLVString(ctx, ch, "6F04", true)
	if impi == "" && domain == "" && impu == "" {
		return fallback
	}
	out := fallback
	out.Source = "isim"
	if domain != "" {
		out.Domain = domain
	}
	if impi != "" {
		out.IMPI = impi
	}
	if impu != "" {
		out.IMPU = impu
	}
	return out
}

// readISIMTLVString selects an ISIM EF (6F02/6F03/6F04) and reads its BER-TLV tag 0x80 string.
func readISIMTLVString(ctx context.Context, ch *USIMAuthenticator, fid string, linearFixed bool) string {
	// SELECT EF by file ID: 00 A4 00 04 02 <FID>
	if _, sw, err := ch.transmit(ctx, "00A4000402"+fid, 0); err != nil || (sw != 0x9000 && (sw>>8) != 0x61) {
		return ""
	}
	var raw []byte
	var sw uint16
	var err error
	if linearFixed {
		// READ RECORD #1: 00 B2 01 04 00
		raw, sw, err = ch.transmit(ctx, "00B2010400", 0)
	} else {
		// READ BINARY: 00 B0 00 00 00
		raw, sw, err = ch.transmit(ctx, "00B0000000", 0)
	}
	if err != nil || (sw != 0x9000 && (sw>>8) != 0x91) || len(raw) < 3 {
		return ""
	}
	// Tag 0x80 <len> <ASCII URI/NAI>
	if raw[0] == 0x80 {
		n := int(raw[1])
		if 2+n <= len(raw) {
			return strings.TrimSpace(string(raw[2 : 2+n]))
		}
	}
	return ""
}

// USIMAuthenticator talks to a physical SIM/eSIM inside the modem via AT+CCHO / AT+CGLA.
type USIMAuthenticator struct {
	at        ATRunner
	sessionID int
	aid       string
}

// threeDigitMNCMCCs lists MCCs that allocate 3-digit MNCs (North America, etc.)
// as fallback when EF_AD cannot be read from the SIM.
var threeDigitMNCMCCs = map[string]bool{
	"302": true, // Canada
	"310": true, // United States
	"311": true, // United States
	"312": true, // United States
	"313": true, // United States
	"314": true, // United States
	"315": true, // United States
	"316": true, // United States
	"334": true, // Mexico
	"338": true, // Jamaica
	"342": true, // Barbados
	"344": true, // Antigua and Barbuda
	"346": true, // Cayman Islands
	"348": true, // British Virgin Islands
	"350": true, // Bermuda
	"352": true, // Grenada
	"354": true, // Montserrat
	"356": true, // Saint Kitts and Nevis
	"358": true, // Saint Lucia
	"360": true, // Saint Vincent and the Grenadines
	"365": true, // Anguilla
	"366": true, // Dominica
	"376": true, // Turks and Caicos
	"708": true, // Honduras
	"722": true, // Argentina
	"732": true, // Colombia
}

// BuildSIMIdentity derives MCC, MNC, 3GPP ePDG FQDN, and EAP-AKA/AKA' NAIs from IMSI and MNC length.
// If mncLen is 0 (unknown), it falls back to known 3-digit MCC tables and defaults to 2.
func BuildSIMIdentity(imsi string, mncLen int) (SIMIdentity, error) {
	imsi = strings.TrimSpace(imsi)
	if len(imsi) < 6 {
		return SIMIdentity{}, fmt.Errorf("invalid IMSI %q", imsi)
	}
	for _, r := range imsi {
		if r < '0' || r > '9' {
			return SIMIdentity{}, fmt.Errorf("non-numeric IMSI %q", imsi)
		}
	}
	mcc := imsi[:3]
	if mncLen != 2 && mncLen != 3 {
		if threeDigitMNCMCCs[mcc] {
			mncLen = 3
		} else {
			mncLen = 2
		}
	}
	mnc := imsi[3 : 3+mncLen]
	mnc3 := mnc
	if len(mnc3) == 2 {
		mnc3 = "0" + mnc3
	}
	epdg := fmt.Sprintf("epdg.epc.mnc%s.mcc%s.pub.3gppnetwork.org", mnc3, mcc)
	realm := fmt.Sprintf("nai.epc.mnc%s.mcc%s.3gppnetwork.org", mnc3, mcc)
	return SIMIdentity{
		IMSI:     imsi,
		MCC:      mcc,
		MNC:      mnc,
		MNC3:     mnc3,
		MNCLen:   mncLen,
		EPDGHost: epdg,
		NAI:      "0" + imsi + "@" + realm,
		NAIPrime: "6" + imsi + "@" + realm,
	}, nil
}

// ReadSIMIdentity queries IMSI (AT+CIMI) and MNC length from EF_AD (AT+CRSM=176,28589,0,0,4).
func ReadSIMIdentity(ctx context.Context, at ATRunner) (SIMIdentity, error) {
	lines, err := at.RunAT(ctx, "AT+CIMI", apduTimeout)
	if err != nil {
		return SIMIdentity{}, fmt.Errorf("AT+CIMI failed: %w", err)
	}
	var imsi string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" && line != "OK" && !strings.HasPrefix(line, "+") {
			imsi = line
			break
		}
	}
	if imsi == "" {
		return SIMIdentity{}, errors.New("AT+CIMI returned empty IMSI (check SIM insertion)")
	}
	mncLen := readMNCLength(ctx, at)
	return BuildSIMIdentity(imsi, mncLen)
}

// readMNCLength reads byte 4 of EF_AD (0x6FAD = 28589) via AT+CRSM to get exact MNC length (2 or 3).
func readMNCLength(ctx context.Context, at ATRunner) int {
	lines, err := at.RunAT(ctx, "AT+CRSM=176,28589,0,0,4", apduTimeout)
	if err != nil {
		return 0
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "+CRSM:") {
			continue
		}
		parts := strings.Split(strings.TrimSpace(line[6:]), ",")
		if len(parts) < 3 {
			continue
		}
		rawHex := strings.Trim(strings.TrimSpace(parts[2]), `"`)
		b, err := hex.DecodeString(rawHex)
		if err == nil && len(b) >= 4 {
			n := int(b[3] & 0x0F)
			if n == 2 || n == 3 {
				return n
			}
		}
	}
	return 0
}

// ResolveEPDG resolves the ePDG hostname to IPv4 (preferred) and IPv6 addresses.
func ResolveEPDG(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("DNS lookup for %s failed: %w", host, err)
	}
	var v4, v6 []net.IP
	for _, a := range addrs {
		if ip4 := a.IP.To4(); ip4 != nil {
			v4 = append(v4, ip4)
		} else {
			v6 = append(v6, a.IP)
		}
	}
	out := append(v4, v6...)
	if len(out) == 0 {
		return nil, fmt.Errorf("no IP addresses found for %s", host)
	}
	return out, nil
}

// discoverAIDsByPrefix reads EF_DIR (0x2F00 = 12032) records via AT+CRSM to find AIDs matching prefix.
func discoverAIDsByPrefix(ctx context.Context, at ATRunner, prefix string) []string {
	var aids []string
	seen := map[string]bool{}
	for rec := 1; rec <= 6; rec++ {
		lines, err := at.RunAT(ctx, fmt.Sprintf("AT+CRSM=178,12032,%d,4,38", rec), apduTimeout)
		if err != nil {
			break
		}
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "+CRSM:") {
				continue
			}
			parts := strings.Split(strings.TrimSpace(line[6:]), ",")
			if len(parts) < 3 {
				continue
			}
			rawHex := strings.Trim(strings.TrimSpace(parts[2]), `"`)
			b, err := hex.DecodeString(rawHex)
			if err != nil {
				continue
			}
			if aid := parseEFDirAID(b); aid != "" && strings.HasPrefix(aid, prefix) && !seen[aid] {
				seen[aid] = true
				aids = append(aids, aid)
			}
		}
	}
	return aids
}

// discoverUSIMAIDs reads EF_DIR (0x2F00 = 12032) records via AT+CRSM to find exact USIM AIDs.
func discoverUSIMAIDs(ctx context.Context, at ATRunner) []string {
	return discoverAIDsByPrefix(ctx, at, USIMAIDPrefix)
}

// parseEFDirAID extracts tag 0x4F (AID) inside EF_DIR template tag 0x61.
func parseEFDirAID(data []byte) string {
	for i := 0; i+2 < len(data); i++ {
		if data[i] == 0x61 {
			tplLen := int(data[i+1])
			end := i + 2 + tplLen
			if end > len(data) {
				end = len(data)
			}
			for j := i + 2; j+2 <= end; {
				tag := data[j]
				l := int(data[j+1])
				if j+2+l > end {
					break
				}
				if tag == 0x4F && l >= 5 {
					return strings.ToUpper(hex.EncodeToString(data[j+2 : j+2+l]))
				}
				j += 2 + l
			}
		}
	}
	return ""
}

// OpenUSIM opens a logical channel to the USIM application using AT+CCHO.
func OpenUSIM(ctx context.Context, at ATRunner) (*USIMAuthenticator, error) {
	return openAppChannel(ctx, at, USIMAIDPrefix, "USIM")
}

// OpenISIM opens a logical channel to the ISIM application using AT+CCHO.
func OpenISIM(ctx context.Context, at ATRunner) (*USIMAuthenticator, error) {
	return openAppChannel(ctx, at, ISIMAIDPrefix, "ISIM")
}

func openAppChannel(ctx context.Context, at ATRunner, prefix, label string) (*USIMAuthenticator, error) {
	candidates := discoverAIDsByPrefix(ctx, at, prefix)
	candidates = append(candidates, prefix)
	var lastErr error
	for _, aid := range candidates {
		lines, err := at.RunAT(ctx, fmt.Sprintf(`AT+CCHO="%s"`, aid), apduTimeout)
		if err != nil {
			lastErr = err
			continue
		}
		if id := parseCCHOSession(lines); id >= 0 {
			return &USIMAuthenticator{at: at, sessionID: id, aid: aid}, nil
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("open %s logical channel (AT+CCHO): %w", label, lastErr)
	}
	return nil, fmt.Errorf("failed to open %s logical channel via AT+CCHO", label)
}

// AID returns the selected USIM AID.
func (u *USIMAuthenticator) AID() string { return u.aid }

// Close releases the logical channel via AT+CCHC.
func (u *USIMAuthenticator) Close(ctx context.Context) error {
	if u.sessionID < 0 {
		return nil
	}
	_, err := u.at.RunAT(ctx, fmt.Sprintf("AT+CCHC=%d", u.sessionID), apduTimeout)
	u.sessionID = -1
	return err
}

// Authenticate executes the 3GPP USIM AUTHENTICATE APDU (3G security context: P2=0x81)
// with 16-byte RAND and 16-byte AUTN, returning RES/CK/IK or AUTS on sync failure.
func (u *USIMAuthenticator) Authenticate(ctx context.Context, randVal, autn []byte) (AuthResult, error) {
	if len(randVal) != 16 || len(autn) != 16 {
		return AuthResult{}, fmt.Errorf("invalid RAND (%dB) or AUTN (%dB) length; expected 16 bytes each", len(randVal), len(autn))
	}
	apdu := fmt.Sprintf("008800812210%s10%s00",
		strings.ToUpper(hex.EncodeToString(randVal)),
		strings.ToUpper(hex.EncodeToString(autn)),
	)
	payload, sw, err := u.transmit(ctx, apdu, 0)
	if err != nil {
		return AuthResult{}, err
	}
	if sw != 0x9000 && (sw>>8) != 0x91 {
		return AuthResult{}, fmt.Errorf("USIM AUTHENTICATE rejected with SW=%04X", sw)
	}
	return ParseUSIMAuthResponse(payload)
}

// ParseUSIMAuthResponse parses a 3GPP TS 31.102 3G AUTHENTICATE response payload.
//   - 0xDB <lenRES> <RES> <lenCK> <CK> <lenIK> <IK> [<lenKc> <Kc>]
//   - 0xDC <lenAUTS> <AUTS>
func ParseUSIMAuthResponse(payload []byte) (AuthResult, error) {
	if len(payload) < 2 {
		return AuthResult{}, fmt.Errorf("USIM AUTHENTICATE response too short (%d bytes)", len(payload))
	}
	switch payload[0] {
	case 0xDB:
		off := 1
		readField := func(name string) ([]byte, error) {
			if off >= len(payload) {
				return nil, fmt.Errorf("truncated %s length in 0xDB response", name)
			}
			n := int(payload[off])
			off++
			if off+n > len(payload) {
				return nil, fmt.Errorf("truncated %s value (%d bytes) in 0xDB response", name, n)
			}
			v := append([]byte(nil), payload[off:off+n]...)
			off += n
			return v, nil
		}
		res, err := readField("RES")
		if err != nil {
			return AuthResult{}, err
		}
		ck, err := readField("CK")
		if err != nil {
			return AuthResult{}, err
		}
		ik, err := readField("IK")
		if err != nil {
			return AuthResult{}, err
		}
		var kc []byte
		if off < len(payload) {
			kc, _ = readField("Kc")
		}
		return AuthResult{RES: res, CK: ck, IK: ik, Kc: kc}, nil
	case 0xDC:
		n := int(payload[1])
		if 2+n > len(payload) {
			return AuthResult{}, fmt.Errorf("truncated AUTS (%d bytes) in 0xDC response", n)
		}
		return AuthResult{
			SyncFailure: true,
			AUTS:        append([]byte(nil), payload[2:2+n]...),
		}, nil
	default:
		return AuthResult{}, fmt.Errorf("unexpected USIM AUTHENTICATE tag 0x%02X", payload[0])
	}
}

func (u *USIMAuthenticator) transmit(ctx context.Context, apduHex string, depth int) ([]byte, uint16, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	cmd := fmt.Sprintf(`AT+CGLA=%d,%d,"%s"`, u.sessionID, len(apduHex), apduHex)
	lines, err := u.at.RunAT(ctx, cmd, apduTimeout)
	if err != nil {
		return nil, 0, fmt.Errorf("AT+CGLA error: %w", err)
	}
	var respHex string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "+CGLA:") {
			parts := strings.SplitN(line[6:], ",", 2)
			if len(parts) == 2 {
				respHex = strings.Trim(strings.TrimSpace(parts[1]), `"`)
				break
			}
		}
	}
	if respHex == "" {
		return nil, 0, errors.New("empty response from AT+CGLA")
	}
	respBytes, err := hex.DecodeString(respHex)
	if err != nil || len(respBytes) < 2 {
		return nil, 0, fmt.Errorf("invalid AT+CGLA hex response: %s", respHex)
	}
	sw1, sw2 := respBytes[len(respBytes)-2], respBytes[len(respBytes)-1]
	sw := (uint16(sw1) << 8) | uint16(sw2)
	payload := respBytes[:len(respBytes)-2]

	if sw1 == 0x6C && len(apduHex) >= 10 && depth < 2 {
		corrected := apduHex[:len(apduHex)-2] + fmt.Sprintf("%02X", sw2)
		return u.transmit(ctx, corrected, depth+1)
	}
	for i := 0; sw1 == 0x61 && i < 16; i++ {
		more, moreSW, err := u.transmit(ctx, fmt.Sprintf("00C00000%02X", sw2), 0)
		if err != nil {
			return payload, sw, err
		}
		payload = append(payload, more...)
		sw = moreSW
		sw1, sw2 = byte(sw>>8), byte(sw&0xFF)
	}
	return payload, sw, nil
}

func parseCCHOSession(lines []string) int {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "+CCHO:") {
			val := strings.TrimSpace(line[6:])
			if idx := strings.IndexByte(val, ','); idx >= 0 {
				val = strings.TrimSpace(val[:idx])
			}
			if id, err := strconv.Atoi(val); err == nil && id >= 0 {
				return id
			}
		}
	}
	return -1
}

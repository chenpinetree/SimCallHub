package vowifi

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// IMSRegisterResult summarizes the outcome of an IMS SIP REGISTER probe over the ESP tunnel.
type IMSRegisterResult struct {
	Registered     bool     `json:"registered"`
	StatusCode     int      `json:"statusCode"`
	StatusText     string   `json:"statusText"`
	PCSCF          string   `json:"pcscf"`
	IMPI           string   `json:"impi"`
	IMPU           string   `json:"impu"`
	Domain         string   `json:"domain"`
	IdentitySource string   `json:"identitySource"`
	AssociatedURIs []string `json:"associatedUris,omitempty"`
	ServiceRoutes  []string `json:"serviceRoutes,omitempty"`
	SecurityServer string   `json:"securityServer,omitempty"`
	Expires        int      `json:"expires,omitempty"`
}

// ProbeIMSRegister executes a 3GPP TS 24.229 SIP REGISTER + 401 AKAv1-MD5 (with AUTS resync)
// flow against the carrier P-CSCF through the user-space ESP tunnel.
func ProbeIMSRegister(ctx context.Context, tun *ESPTunnel, imsID IMSIdentity, sim SIMAuthBackend, logf func(string, ...any)) (*IMSRegisterResult, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var pcscfIP net.IP
	if tun.LocalIP().To4() == nil && len(tun.sa.Result.PCSCFv6) > 0 {
		pcscfIP = tun.sa.Result.PCSCFv6[0]
	} else if len(tun.sa.Result.PCSCFv4) > 0 {
		pcscfIP = tun.sa.Result.PCSCFv4[0]
	} else if len(tun.sa.Result.PCSCFv6) > 0 {
		pcscfIP = tun.sa.Result.PCSCFv6[0]
	} else {
		return nil, errors.New("ePDG did not return any P-CSCF address")
	}

	const pcscfPort = 5060
	callID := randomHex(8)
	fromTag := randomHex(4)
	cseq := 1

	// Allocate client SPIs and ports for 3GPP TS 33.203 sec-agree (ipsec-3gpp).
	spiC := randomSPI()
	spiS := randomSPI()
	portC := tun.LocalPort()
	portS := portC + 1
	secClient := buildSecurityClientHeader(spiC, spiS, portC, portS)

	res := &IMSRegisterResult{
		PCSCF:          net.JoinHostPort(pcscfIP.String(), strconv.Itoa(pcscfPort)),
		IMPI:           imsID.IMPI,
		IMPU:           imsID.IMPU,
		Domain:         imsID.Domain,
		IdentitySource: imsID.Source,
	}

	// Step 1: Initial unprotected REGISTER with 3GPP sec-agree headers.
	authInit := fmt.Sprintf(`Digest username="%s", realm="%s", nonce="", uri="sip:%s", response=""`,
		imsID.IMPI, imsID.Domain, imsID.Domain)
	reg1 := buildIMSRegister(tun.LocalIP(), portC, portS, imsID, callID, fromTag, cseq, authInit, secClient, "")
	logf("-> SIP REGISTER #%d to %s (IMPI=%s, sec-agree port-c=%d port-s=%d)", cseq, res.PCSCF, imsID.IMPI, portC, portS)

	rawResp, err := tun.SendRecvUDP(ctx, pcscfIP, pcscfPort, []byte(reg1))
	if err != nil {
		return res, fmt.Errorf("SIP REGISTER #1 failed: %w", err)
	}
	resp, err := parseSIPResponse(string(rawResp))
	if err != nil {
		return res, fmt.Errorf("parse SIP response #1: %w", err)
	}
	res.StatusCode = resp.statusCode
	res.StatusText = resp.statusText
	if reqHdr := resp.firstHeader("Require"); reqHdr != "" {
		logf("<- Require: %s", reqHdr)
	}
	secServerRaw := strings.Join(resp.allHeaders("Security-Server"), ", ")
	if secServerRaw != "" {
		res.SecurityServer = secServerRaw
		logf("<- Security-Server: %s", secServerRaw)
	}
	logf("<- SIP %d %s", resp.statusCode, resp.statusText)

	// Handle 401 Unauthorized (up to 2 rounds for AUTS resync).
	for round := 0; round < 2 && resp.statusCode == 401; round++ {
		wwwAuth := resp.firstHeader("WWW-Authenticate")
		if wwwAuth == "" {
			return res, errors.New("401 Unauthorized missing WWW-Authenticate header")
		}
		params := parseDigestParams(wwwAuth)
		logf("<- 401 Digest: alg=%s qop=%s realm=%s", params["algorithm"], params["qop"], params["realm"])
		nonceB64 := params["nonce"]
		realm := params["realm"]
		if realm == "" {
			realm = imsID.Domain
		}
		nonceBytes, err := base64.StdEncoding.DecodeString(nonceB64)
		if err != nil || len(nonceBytes) < 32 {
			return res, fmt.Errorf("invalid AKA nonce in 401 (%d bytes)", len(nonceBytes))
		}
		randVal := nonceBytes[0:16]
		autnVal := nonceBytes[16:32]

		authRes, err := sim.Authenticate(ctx, randVal, autnVal)
		if err != nil {
			return res, fmt.Errorf("SIM Authenticate for IMS 401 failed: %w", err)
		}
		cseq++
		var authHdr string
		if authRes.SyncFailure {
			logf("SIM returned AUTS sync failure; sending resync REGISTER #%d", cseq)
			autsB64 := base64.StdEncoding.EncodeToString(authRes.AUTS)
			authHdr = fmt.Sprintf(`Digest username="%s", realm="%s", nonce="%s", uri="sip:%s", response="", auts="%s"`,
				imsID.IMPI, realm, nonceB64, imsID.Domain, autsB64)
		} else {
			uri := "sip:" + imsID.Domain
			alg := params["algorithm"]
			if alg == "" {
				alg = "AKAv1-MD5"
			}
			qop := pickQop(params["qop"])
			cnonce := randomHex(8)
			nc := "00000001"
			digest := ComputeAKAv1MD5(imsID.IMPI, realm, authRes.RES, "REGISTER", uri, nonceB64, nc, cnonce, qop)
			var parts []string
			parts = append(parts,
				fmt.Sprintf(`username="%s"`, imsID.IMPI),
				fmt.Sprintf(`realm="%s"`, realm),
				fmt.Sprintf(`nonce="%s"`, nonceB64),
				fmt.Sprintf(`uri="%s"`, uri),
				fmt.Sprintf(`response="%s"`, digest),
				fmt.Sprintf(`algorithm=%s`, alg),
			)
			if qop != "" {
				parts = append(parts, fmt.Sprintf(`qop=%s`, qop), fmt.Sprintf(`nc=%s`, nc), fmt.Sprintf(`cnonce="%s"`, cnonce))
			}
			if op := params["opaque"]; op != "" {
				parts = append(parts, fmt.Sprintf(`opaque="%s"`, op))
			}
			authHdr = "Digest " + strings.Join(parts, ", ")
		}

		// If Security-Server negotiated ipsec-3gpp and we have IK/CK, install inner transport-mode ESP!
		var useInnerSA *IPsec3GPPSA
		var dstPort uint16 = pcscfPort
		if !authRes.SyncFailure && secServerRaw != "" {
			if srv := parseSecurityServer(secServerRaw); srv != nil {
				useInnerSA = &IPsec3GPPSA{
					ClientSPIC:  spiC,
					ClientSPIS:  spiS,
					ServerSPIC:  srv.spiC,
					ServerSPIS:  srv.spiS,
					PortC:       portC,
					PortS:       portS,
					ServerPortC: srv.portC,
					ServerPortS: srv.portS,
					Alg:         srv.alg,
					EAlg:        srv.ealg,
					IK:          authRes.IK,
					CK:          authRes.CK,
				}
				dstPort = srv.portS
				tun.SetInnerIPsec3GPP(useInnerSA)
				logf("-> SIP REGISTER #%d via ipsec-3gpp (port %d -> %d, alg=%s ealg=%s spi-s=%d)",
					cseq, portC, dstPort, srv.alg, srv.ealg, srv.spiS)
			}
		} else if !authRes.SyncFailure {
			logf("-> SIP REGISTER #%d (AKAv1-MD5 authenticated)", cseq)
		}

		regNext := buildIMSRegister(tun.LocalIP(), portC, portS, imsID, callID, fromTag, cseq, authHdr, secClient, secServerRaw)
		if useInnerSA != nil {
			logf("-> SIP REGISTER #%d payload=%dB via ipsec-3gpp (port %d -> %d, alg=%s ealg=%s spi-s=%d)",
				cseq, len(regNext), portC, dstPort, useInnerSA.Alg, useInnerSA.EAlg, useInnerSA.ServerSPIS)
			rawResp, err = tun.SendRecvIPsec3GPPUDP(ctx, pcscfIP, dstPort, portC, []byte(regNext))
		} else {
			logf("-> SIP REGISTER #%d payload=%dB (unprotected)", cseq, len(regNext))
			rawResp, err = tun.SendRecvUDP(ctx, pcscfIP, dstPort, []byte(regNext))
		}
		if err != nil {
			return res, fmt.Errorf("SIP REGISTER #%d failed: %w", cseq, err)
		}
		resp, err = parseSIPResponse(string(rawResp))
		if err != nil {
			return res, fmt.Errorf("parse SIP response #%d: %w", cseq, err)
		}
		res.StatusCode = resp.statusCode
		res.StatusText = resp.statusText
		if nextSec := strings.Join(resp.allHeaders("Security-Server"), ", "); nextSec != "" {
			secServerRaw = nextSec
			res.SecurityServer = nextSec
		}
		logf("<- SIP %d %s", resp.statusCode, resp.statusText)
	}

	if resp.statusCode == 200 {
		res.Registered = true
		res.AssociatedURIs = resp.allHeaders("P-Associated-URI")
		res.ServiceRoutes = resp.allHeaders("Service-Route")
		if exp := resp.firstHeader("Expires"); exp != "" {
			res.Expires, _ = strconv.Atoi(strings.TrimSpace(exp))
		}
		logf("IMS 注册成功 (200 OK)! P-Associated-URI=%v", res.AssociatedURIs)
		return res, nil
	}
	return res, fmt.Errorf("IMS REGISTER returned SIP %d %s", resp.statusCode, resp.statusText)
}

func formatSIPHost(ip net.IP) string {
	if ip.To4() == nil {
		return "[" + ip.String() + "]"
	}
	return ip.String()
}

func buildSecurityClientHeader(spiC, spiS uint32, portC, portS uint16) string {
	return fmt.Sprintf("ipsec-3gpp;prot=esp;mod=trans;spi-c=%d;spi-s=%d;port-c=%d;port-s=%d;alg=hmac-sha-1-96;ealg=aes-cbc", spiC, spiS, portC, portS)
}

type secServerParams struct {
	spiC  uint32
	spiS  uint32
	portC uint16
	portS uint16
	alg   string
	ealg  string
}

func parseSecurityServer(raw string) *secServerParams {
	// Pick the first ipsec-3gpp mechanism whose alg/ealg we support (prefer ealg=null or aes-cbc).
	var best *secServerParams
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if !strings.HasPrefix(strings.ToLower(entry), "ipsec-3gpp") {
			continue
		}
		p := &secServerParams{alg: "hmac-sha-1-96", ealg: "null"}
		for _, tok := range strings.Split(entry, ";")[1:] {
			k, v, ok := strings.Cut(strings.TrimSpace(tok), "=")
			if !ok {
				continue
			}
			k = strings.ToLower(strings.TrimSpace(k))
			v = strings.Trim(strings.TrimSpace(v), `"`)
			switch k {
			case "spi-c":
				if n, err := strconv.ParseUint(v, 10, 32); err == nil {
					p.spiC = uint32(n)
				}
			case "spi-s":
				if n, err := strconv.ParseUint(v, 10, 32); err == nil {
					p.spiS = uint32(n)
				}
			case "port-c":
				if n, err := strconv.ParseUint(v, 10, 16); err == nil {
					p.portC = uint16(n)
				}
			case "port-s":
				if n, err := strconv.ParseUint(v, 10, 16); err == nil {
					p.portS = uint16(n)
				}
			case "alg":
				p.alg = strings.ToLower(v)
			case "ealg":
				p.ealg = strings.ToLower(v)
			}
		}
		if p.spiS == 0 || p.portS == 0 {
			continue
		}
		if p.alg != "hmac-sha-1-96" && p.alg != "hmac-md5-96" {
			continue
		}
		if p.ealg != "null" && p.ealg != "aes-cbc" {
			continue
		}
		if best == nil || p.ealg == "null" {
			best = p
		}
	}
	return best
}

func randomSPI() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	v := binary.BigEndian.Uint32(b[:])
	if v < 256 {
		v += 256
	}
	return v
}

func buildIMSRegister(localIP net.IP, portC, portS uint16, imsID IMSIdentity, callID, fromTag string, cseq int, authHeader, secClient, secVerify string) string {
	host := formatSIPHost(localIP)
	branch := "z9hG4bK" + randomHex(8)
	user := strings.SplitN(imsID.IMPI, "@", 2)[0]
	contactPort := portC
	if secVerify != "" {
		contactPort = portS
	}
	var b strings.Builder
	fmt.Fprintf(&b, "REGISTER sip:%s SIP/2.0\r\n", imsID.Domain)
	fmt.Fprintf(&b, "Via: SIP/2.0/UDP %s:%d;branch=%s;rport\r\n", host, portC, branch)
	fmt.Fprintf(&b, "Max-Forwards: 70\r\n")
	fmt.Fprintf(&b, "From: <%s>;tag=%s\r\n", imsID.IMPU, fromTag)
	fmt.Fprintf(&b, "To: <%s>\r\n", imsID.IMPU)
	fmt.Fprintf(&b, "Call-ID: %s\r\n", callID)
	fmt.Fprintf(&b, "CSeq: %d REGISTER\r\n", cseq)
	instID := stableInstanceUUID(imsID.IMPI)
	fmt.Fprintf(&b, "Contact: <sip:%s@%s:%d>;+sip.instance=\"<urn:uuid:%s>\";audio;+g.3gpp.icsi-ref=\"urn%%3Aurn-7%%3A3gpp-service.ims.icsi.mmtel\";+g.3gpp.smsip\r\n", user, host, contactPort, instID)
	fmt.Fprintf(&b, "Allow: INVITE,ACK,CANCEL,BYE,PRACK,UPDATE,MESSAGE,NOTIFY,OPTIONS\r\n")
	fmt.Fprintf(&b, "Expires: 3600\r\n")
	fmt.Fprintf(&b, "Authorization: %s\r\n", authHeader)
	fmt.Fprintf(&b, "Require: sec-agree\r\n")
	fmt.Fprintf(&b, "Proxy-Require: sec-agree\r\n")
	fmt.Fprintf(&b, "Supported: path,gruu,sec-agree\r\n")
	if secClient != "" {
		fmt.Fprintf(&b, "Security-Client: %s\r\n", secClient)
	}
	if secVerify != "" {
		fmt.Fprintf(&b, "Security-Verify: %s\r\n", secVerify)
	}
	fmt.Fprintf(&b, "P-Access-Network-Info: IEEE-802.11;i-wlan-node-id=000000000000\r\n")
	fmt.Fprintf(&b, "Content-Length: 0\r\n\r\n")
	return b.String()
}

// ComputeAKAv1MD5 computes RFC 3310 / RFC 2617 Digest response using raw binary RES as password.
func ComputeAKAv1MD5(username, realm string, resBytes []byte, method, uri, nonce, nc, cnonce, qop string) string {
	h1 := md5.New()
	h1.Write([]byte(username + ":" + realm + ":"))
	h1.Write(resBytes)
	ha1 := hex.EncodeToString(h1.Sum(nil))

	h2 := md5.Sum([]byte(method + ":" + uri))
	ha2 := hex.EncodeToString(h2[:])

	var raw string
	if qop != "" {
		raw = ha1 + ":" + nonce + ":" + nc + ":" + cnonce + ":" + qop + ":" + ha2
	} else {
		raw = ha1 + ":" + nonce + ":" + ha2
	}
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

type sipResponse struct {
	statusCode int
	statusText string
	headers    map[string][]string
}

func (r *sipResponse) firstHeader(name string) string {
	vals := r.headers[strings.ToLower(name)]
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func (r *sipResponse) allHeaders(name string) []string {
	return r.headers[strings.ToLower(name)]
}

func parseSIPResponse(raw string) (*sipResponse, error) {
	head := raw
	if idx := strings.Index(raw, "\r\n\r\n"); idx >= 0 {
		head = raw[:idx]
	}
	lines := strings.Split(head, "\r\n")
	if len(lines) == 0 {
		return nil, errors.New("empty SIP response")
	}
	parts := strings.SplitN(lines[0], " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "SIP/2.0") {
		return nil, fmt.Errorf("invalid SIP status line: %q", lines[0])
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid SIP status code: %q", parts[1])
	}
	text := ""
	if len(parts) >= 3 {
		text = parts[2]
	}
	hdrs := map[string][]string{}
	for _, line := range lines[1:] {
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(k))
		hdrs[lk] = append(hdrs[lk], strings.TrimSpace(v))
	}
	return &sipResponse{statusCode: code, statusText: text, headers: hdrs}, nil
}

func parseDigestParams(header string) map[string]string {
	out := map[string]string{}
	s := strings.TrimSpace(header)
	if idx := strings.IndexByte(s, ' '); idx >= 0 {
		s = strings.TrimSpace(s[idx+1:])
	}
	for len(s) > 0 {
		s = strings.TrimLeft(s, " ,")
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(s[:eq]))
		s = strings.TrimSpace(s[eq+1:])
		var val string
		if strings.HasPrefix(s, `"`) {
			s = s[1:]
			end := strings.IndexByte(s, '"')
			if end < 0 {
				val, s = s, ""
			} else {
				val, s = s[:end], s[end+1:]
			}
		} else {
			comma := strings.IndexByte(s, ',')
			if comma < 0 {
				val, s = strings.TrimSpace(s), ""
			} else {
				val, s = strings.TrimSpace(s[:comma]), s[comma+1:]
			}
		}
		out[key] = val
	}
	return out
}

func pickQop(qopList string) string {
	for _, part := range strings.Split(qopList, ",") {
		if strings.TrimSpace(part) == "auth" {
			return "auth"
		}
	}
	return ""
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func stableInstanceUUID(seed string) string {
	sum := md5.Sum([]byte("simcallhub-ims:" + seed))
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

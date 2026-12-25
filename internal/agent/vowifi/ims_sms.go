package vowifi

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// 3GPP TS 24.011 RP-Message Type Indicators (MTI).
const (
	rpMTIDataMS2Net  = 0x00 // RP-DATA (MS -> Network, MO SMS)
	rpMTIDataNet2MS  = 0x01 // RP-DATA (Network -> MS, MT SMS)
	rpMTIAckMS2Net   = 0x02 // RP-ACK  (MS -> Network)
	rpMTIAckNet2MS   = 0x03 // RP-ACK  (Network -> MS)
	rpMTIErrorMS2Net = 0x04 // RP-ERROR (MS -> Network)
	rpMTIErrorNet2MS = 0x05 // RP-ERROR (Network -> MS)
)

// RPMessage is a decoded 3GPP TS 24.011 SMS-over-IP relay-layer message.
type RPMessage struct {
	MTI    byte
	Ref    byte
	TPDU   []byte // Raw SMS-DELIVER or SMS-SUBMIT TPDU (without leading SMSC byte)
	HexPDU string // "00" + uppercase hex TPDU, ready for pdu.Decode
	Cause  byte   // Set on RP-ERROR
}

// DecodeRPMessage parses a raw 3GPP TS 24.011 application/vnd.3gpp.sms payload.
func DecodeRPMessage(data []byte) (RPMessage, error) {
	if len(data) < 2 {
		return RPMessage{}, fmt.Errorf("RP message too short (%d bytes)", len(data))
	}
	mti := data[0] & 0x07
	ref := data[1]
	switch mti {
	case rpMTIDataNet2MS, rpMTIDataMS2Net:
		off := 2
		// Skip RP-Originator-Address (LV)
		if off >= len(data) {
			return RPMessage{}, errors.New("RP-DATA truncated at originator address")
		}
		origLen := int(data[off])
		off += 1 + origLen
		// Skip RP-Destination-Address (LV)
		if off >= len(data) {
			return RPMessage{}, errors.New("RP-DATA truncated at destination address")
		}
		destLen := int(data[off])
		off += 1 + destLen
		// Read RP-User-Data (LV -> raw TPDU)
		if off >= len(data) {
			return RPMessage{}, errors.New("RP-DATA truncated at user data")
		}
		udLen := int(data[off])
		off++
		if off+udLen > len(data) {
			return RPMessage{}, fmt.Errorf("RP-DATA user data truncated (%d > %d)", udLen, len(data)-off)
		}
		tpdu := append([]byte(nil), data[off:off+udLen]...)
		return RPMessage{
			MTI:    mti,
			Ref:    ref,
			TPDU:   tpdu,
			HexPDU: "00" + strings.ToUpper(hex.EncodeToString(tpdu)),
		}, nil

	case rpMTIAckNet2MS, rpMTIAckMS2Net:
		return RPMessage{MTI: mti, Ref: ref}, nil

	case rpMTIErrorNet2MS, rpMTIErrorMS2Net:
		var cause byte
		if len(data) >= 4 {
			cause = data[3] & 0x7F
		}
		return RPMessage{MTI: mti, Ref: ref, Cause: cause}, nil

	default:
		return RPMessage{}, fmt.Errorf("unsupported RP MTI 0x%02X", mti)
	}
}

// EncodeRPAckMS2Net builds a 3GPP TS 24.011 §7.3.3 RP-ACK (MS -> Network) with
// RP-User-Data carrying a 2-byte SMS-DELIVER-REPORT (TS 23.040 §9.2.2.1a).
func EncodeRPAckMS2Net(ref byte) []byte {
	return []byte{rpMTIAckMS2Net, ref, 0x41, 0x02, 0x00, 0x00}
}

// EncodeRPDataMS2Net builds a 3GPP TS 24.011 RP-DATA (MS -> Network) carrying an SMS-SUBMIT TPDU.
// smsc may be empty (encoded as 0x00) or an E.164 number such as "+12063130004".
// submitHexPDU may be either raw TPDU hex or AT+CMGS format with a leading "00" SMSC byte.
func EncodeRPDataMS2Net(ref byte, smsc string, submitHexPDU string) ([]byte, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(submitHexPDU))
	if err != nil || len(raw) < 2 {
		return nil, fmt.Errorf("invalid SMS-SUBMIT hex PDU: %w", err)
	}
	// modem.EncodeSubmit prefixes a 0x00 empty-SMSC byte for AT+CMGS; strip it to get raw TPDU.
	if raw[0] == 0x00 {
		raw = raw[1:]
	}
	if len(raw) > 232 {
		return nil, fmt.Errorf("SMS-SUBMIT TPDU too large (%d bytes)", len(raw))
	}
	smscField := encodeRPAddress(smsc)
	out := make([]byte, 0, 3+len(smscField)+1+len(raw))
	out = append(out, rpMTIDataMS2Net, ref)
	out = append(out, 0x00) // RP-Originator-Address (empty for MS->Network)
	out = append(out, smscField...)
	out = append(out, byte(len(raw)))
	out = append(out, raw...)
	return out, nil
}

// encodeRPAddress encodes an E.164 SMSC number as a 3GPP TS 24.011 LV BCD address.
func encodeRPAddress(number string) []byte {
	number = strings.TrimSpace(number)
	if number == "" {
		return []byte{0x00}
	}
	ton := byte(0x81) // unknown / national
	if strings.HasPrefix(number, "+") {
		ton = 0x91 // international
		number = number[1:]
	}
	var digits []byte
	for _, r := range number {
		if r >= '0' && r <= '9' {
			digits = append(digits, byte(r-'0'))
		}
	}
	if len(digits) == 0 {
		return []byte{0x00}
	}
	bcd := make([]byte, 0, (len(digits)+1)/2)
	for i := 0; i < len(digits); i += 2 {
		lo := digits[i]
		hi := byte(0x0F)
		if i+1 < len(digits) {
			hi = digits[i+1]
		}
		bcd = append(bcd, (hi<<4)|lo)
	}
	out := make([]byte, 2+len(bcd))
	out[0] = byte(1 + len(bcd))
	out[1] = ton
	copy(out[2:], bcd)
	return out
}

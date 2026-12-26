package translate

import (
	"encoding/binary"
	"errors"
	"math"
	"sort"
	"strings"
)

// Pure-Go Protobuf wire encoder/decoder matching Volcengine AST 2.0 protos:
// - products/understanding/ast/ast_service.proto
// - products/understanding/base/au_base.proto
// - common/rpcmeta.proto
// - common/events.proto

const (
	astEventStartSession             = 100
	astEventCancelSession            = 101
	astEventFinishSession            = 102
	astEventSessionStarted           = 150
	astEventSessionCanceled          = 151
	astEventSessionFinished          = 152
	astEventSessionFailed            = 153
	astEventUsageResponse            = 154
	astEventTaskRequest              = 200
	astEventUpdateConfig             = 201
	astEventAudioMuted               = 250
	astEventTTSSentenceStart         = 350
	astEventTTSSentenceEnd           = 351
	astEventTTSResponse              = 352
	astEventSourceSubtitleStart      = 650
	astEventSourceSubtitleResponse   = 651
	astEventSourceSubtitleEnd        = 652
	astEventTranslationSubtitleStart = 653
	astEventTranslationSubtitleResp  = 654
	astEventTranslationSubtitleEnd   = 655
)

type astStartSessionParams struct {
	SessionID                  string
	UID                        string
	Mode                       string
	SourceLang                 string
	TargetLang                 string
	SpeakerID                  string
	SpeechRate                 int32
	EnableSourceLanguageDetect bool
	IsCustomSpeaker            bool
	TTSResourceID              string
	HotWords                   []string
	Glossary                   map[string]string
	Denoise                    bool
}

type astResponse struct {
	SessionID        string
	Sequence         int32
	StatusCode       int32
	Message          string
	Event            int32
	Data             []byte
	Text             string
	StartTime        int32
	EndTime          int32
	SpkChg           bool
	MutedDurationMs  int32
	SpeakerID        string
	DetectedLanguage string
}

func appendVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func appendTag(b []byte, field int, wireType int) []byte {
	return appendVarint(b, uint64(field<<3|wireType))
}

func appendStringField(b []byte, field int, s string) []byte {
	if s == "" {
		return b
	}
	b = appendTag(b, field, 2)
	b = appendVarint(b, uint64(len(s)))
	return append(b, s...)
}

func appendBytesField(b []byte, field int, data []byte) []byte {
	if len(data) == 0 {
		return b
	}
	b = appendTag(b, field, 2)
	b = appendVarint(b, uint64(len(data)))
	return append(b, data...)
}

func appendVarintField(b []byte, field int, v uint64) []byte {
	if v == 0 {
		return b
	}
	b = appendTag(b, field, 0)
	return appendVarint(b, v)
}

func appendBoolField(b []byte, field int, v bool) []byte {
	if !v {
		return b
	}
	b = appendTag(b, field, 0)
	return append(b, 1)
}

func appendOptionalBoolField(b []byte, field int, v bool) []byte {
	b = appendTag(b, field, 0)
	if v {
		return append(b, 1)
	}
	return append(b, 0)
}

func encodeRequestMeta(sessionID string) []byte {
	// common.RequestMeta: SessionID = 6
	return appendStringField(nil, 6, sessionID)
}

func encodeCorpus(hotWords []string, glossary map[string]string) []byte {
	// understanding.Corpus:
	//   repeated string hot_words_list = 9;
	//   map<string, string> glossary_list = 10;
	var c []byte
	for _, w := range hotWords {
		w = strings.TrimSpace(w)
		if w != "" {
			c = appendStringField(c, 9, w)
		}
	}
	if len(glossary) > 0 {
		keys := make([]string, 0, len(glossary))
		for k := range glossary {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			kt := strings.TrimSpace(k)
			vt := strings.TrimSpace(glossary[k])
			if kt == "" || vt == "" {
				continue
			}
			var entry []byte
			entry = appendStringField(entry, 1, kt)
			entry = appendStringField(entry, 2, vt)
			c = appendBytesField(c, 10, entry)
		}
	}
	return c
}

func encodeASTStartSession(p astStartSessionParams) []byte {
	// understanding.User: uid = 1, did = 2
	var user []byte
	user = appendStringField(user, 1, p.UID)
	user = appendStringField(user, 2, p.UID)

	// understanding.Audio source_audio: format=4, codec=5, rate=7, bits=8, channel=9
	var srcAudio []byte
	srcAudio = appendStringField(srcAudio, 4, "wav")
	srcAudio = appendStringField(srcAudio, 5, "raw")
	srcAudio = appendVarintField(srcAudio, 7, 16000)
	srcAudio = appendVarintField(srcAudio, 8, 16)
	srcAudio = appendVarintField(srcAudio, 9, 1)

	// understanding.Audio target_audio: format=4, rate=7
	// Per official AST 2.0 doc: pcm at 16000 Hz returns 16-bit signed integer PCM.
	var tgtAudio []byte
	tgtAudio = appendStringField(tgtAudio, 4, "pcm")
	tgtAudio = appendVarintField(tgtAudio, 7, 16000)

	// ast.ReqParams: mode=1, source_language=2, target_language=3, speaker_id=4,
	// speech_rate=5, enable_source_language_detect=6, is_custom_speaker=7,
	// tts_resource_id=8, corpus=100
	var reqParams []byte
	reqParams = appendStringField(reqParams, 1, p.Mode)
	reqParams = appendStringField(reqParams, 2, p.SourceLang)
	reqParams = appendStringField(reqParams, 3, p.TargetLang)
	reqParams = appendStringField(reqParams, 4, p.SpeakerID)
	if p.SpeechRate != 0 {
		reqParams = appendVarintField(reqParams, 5, uint64(int64(p.SpeechRate)))
	}
	reqParams = appendBoolField(reqParams, 6, p.EnableSourceLanguageDetect)
	reqParams = appendBoolField(reqParams, 7, p.IsCustomSpeaker)
	reqParams = appendStringField(reqParams, 8, p.TTSResourceID)
	if corpus := encodeCorpus(p.HotWords, p.Glossary); len(corpus) > 0 {
		reqParams = appendBytesField(reqParams, 100, corpus)
	}

	// ast.TranslateRequest: request_meta=1, event=2, user=3, source_audio=4,
	// target_audio=5, request=6, optional bool denoise=7
	var out []byte
	out = appendBytesField(out, 1, encodeRequestMeta(p.SessionID))
	out = appendVarintField(out, 2, astEventStartSession)
	out = appendBytesField(out, 3, user)
	out = appendBytesField(out, 4, srcAudio)
	out = appendBytesField(out, 5, tgtAudio)
	out = appendBytesField(out, 6, reqParams)
	out = appendOptionalBoolField(out, 7, p.Denoise)
	return out
}

func encodeASTAudioChunk(sessionID string, pcm16k []byte) []byte {
	// understanding.Audio: binary_data = 14
	srcAudio := appendBytesField(nil, 14, pcm16k)
	var out []byte
	out = appendBytesField(out, 1, encodeRequestMeta(sessionID))
	out = appendVarintField(out, 2, astEventTaskRequest)
	out = appendBytesField(out, 4, srcAudio)
	return out
}

func encodeASTFinishSession(sessionID string) []byte {
	var out []byte
	out = appendBytesField(out, 1, encodeRequestMeta(sessionID))
	out = appendVarintField(out, 2, astEventFinishSession)
	return out
}

func consumeVarint(b []byte) (uint64, int, error) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		v |= uint64(c&0x7f) << (7 * i)
		if c < 0x80 {
			return v, i + 1, nil
		}
	}
	return 0, 0, errors.New("invalid protobuf varint")
}

func skipProtoField(b []byte, wireType int) (int, error) {
	switch wireType {
	case 0:
		_, n, err := consumeVarint(b)
		return n, err
	case 1:
		if len(b) < 8 {
			return 0, errors.New("truncated 64-bit field")
		}
		return 8, nil
	case 2:
		l, n, err := consumeVarint(b)
		if err != nil {
			return 0, err
		}
		if l > uint64(len(b)-n) {
			return 0, errors.New("truncated bytes field")
		}
		return n + int(l), nil
	case 5:
		if len(b) < 4 {
			return 0, errors.New("truncated 32-bit field")
		}
		return 4, nil
	default:
		return 0, errors.New("unsupported protobuf wire type")
	}
}

func decodeResponseMeta(b []byte, resp *astResponse) error {
	for len(b) > 0 {
		tag, n, err := consumeVarint(b)
		if err != nil {
			return err
		}
		b = b[n:]
		field, wt := int(tag>>3), int(tag&7)
		switch {
		case field == 1 && wt == 2:
			l, m, err := consumeVarint(b)
			if err != nil || l > uint64(len(b)-m) {
				return errors.New("invalid ResponseMeta.SessionID")
			}
			resp.SessionID = string(b[m : m+int(l)])
			b = b[m+int(l):]
		case field == 2 && wt == 0:
			v, m, err := consumeVarint(b)
			if err != nil {
				return err
			}
			resp.Sequence = int32(v)
			b = b[m:]
		case field == 3 && wt == 0:
			v, m, err := consumeVarint(b)
			if err != nil {
				return err
			}
			resp.StatusCode = int32(v)
			b = b[m:]
		case field == 4 && wt == 2:
			l, m, err := consumeVarint(b)
			if err != nil || l > uint64(len(b)-m) {
				return errors.New("invalid ResponseMeta.Message")
			}
			resp.Message = string(b[m : m+int(l)])
			b = b[m+int(l):]
		default:
			m, err := skipProtoField(b, wt)
			if err != nil {
				return err
			}
			b = b[m:]
		}
	}
	return nil
}

func decodeASTResponse(b []byte) (astResponse, error) {
	var resp astResponse
	for len(b) > 0 {
		tag, n, err := consumeVarint(b)
		if err != nil {
			return resp, err
		}
		b = b[n:]
		field, wt := int(tag>>3), int(tag&7)
		switch {
		case field == 1 && wt == 2:
			l, m, err := consumeVarint(b)
			if err != nil || l > uint64(len(b)-m) {
				return resp, errors.New("invalid response_meta")
			}
			if err := decodeResponseMeta(b[m:m+int(l)], &resp); err != nil {
				return resp, err
			}
			b = b[m+int(l):]
		case field == 2 && wt == 0:
			v, m, err := consumeVarint(b)
			if err != nil {
				return resp, err
			}
			resp.Event = int32(v)
			b = b[m:]
		case field == 3 && wt == 2:
			l, m, err := consumeVarint(b)
			if err != nil || l > uint64(len(b)-m) {
				return resp, errors.New("invalid data")
			}
			resp.Data = append([]byte(nil), b[m:m+int(l)]...)
			b = b[m+int(l):]
		case field == 4 && wt == 2:
			l, m, err := consumeVarint(b)
			if err != nil || l > uint64(len(b)-m) {
				return resp, errors.New("invalid text")
			}
			resp.Text = string(b[m : m+int(l)])
			b = b[m+int(l):]
		case field == 5 && wt == 0:
			v, m, err := consumeVarint(b)
			if err != nil {
				return resp, err
			}
			resp.StartTime = int32(v)
			b = b[m:]
		case field == 6 && wt == 0:
			v, m, err := consumeVarint(b)
			if err != nil {
				return resp, err
			}
			resp.EndTime = int32(v)
			b = b[m:]
		case field == 7 && wt == 0:
			v, m, err := consumeVarint(b)
			if err != nil {
				return resp, err
			}
			resp.SpkChg = v != 0
			b = b[m:]
		case field == 8 && wt == 0:
			v, m, err := consumeVarint(b)
			if err != nil {
				return resp, err
			}
			resp.MutedDurationMs = int32(v)
			b = b[m:]
		case field == 9 && wt == 2:
			l, m, err := consumeVarint(b)
			if err != nil || l > uint64(len(b)-m) {
				return resp, errors.New("invalid speaker_id")
			}
			resp.SpeakerID = string(b[m : m+int(l)])
			b = b[m+int(l):]
		case field == 10 && wt == 2:
			l, m, err := consumeVarint(b)
			if err != nil || l > uint64(len(b)-m) {
				return resp, errors.New("invalid detected_language")
			}
			resp.DetectedLanguage = string(b[m : m+int(l)])
			b = b[m+int(l):]
		default:
			m, err := skipProtoField(b, wt)
			if err != nil {
				return resp, err
			}
			b = b[m:]
		}
	}
	return resp, nil
}

// float32ToPCM16 converts 32-bit little-endian float PCM (used if a Doubao
// stream returns 24 kHz float) to 16-bit signed PCM.
func float32ToPCM16(f32 []byte) []byte {
	n := len(f32) &^ 3
	out := make([]byte, n/2)
	for i, j := 0, 0; i < n; i, j = i+4, j+2 {
		bits := binary.LittleEndian.Uint32(f32[i:])
		f := math.Float32frombits(bits)
		s := int(math.Round(float64(f) * 32767.0))
		if s > 32767 {
			s = 32767
		} else if s < -32768 {
			s = -32768
		}
		v := int16(s)
		out[j] = byte(v)
		out[j+1] = byte(uint16(v) >> 8)
	}
	return out
}

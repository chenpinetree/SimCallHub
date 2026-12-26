package translate

import "math"

// Telephony audio is 8 kHz, 16-bit little-endian mono PCM.
const lineRate = 8000

// upsampler8To16 doubles 8 kHz audio to 16 kHz by linear interpolation.
type upsampler8To16 struct{ last int16 }

func (u *upsampler8To16) process(in []byte) []byte {
	out := make([]byte, 0, len(in)*2)
	for i := 0; i+1 < len(in); i += 2 {
		v := int16(uint16(in[i]) | uint16(in[i+1])<<8)
		mid := int16((int32(u.last) + int32(v)) / 2)
		out = append(out, byte(mid), byte(uint16(mid)>>8), byte(v), byte(uint16(v)>>8))
		u.last = v
	}
	return out
}

// decimator brings 16 kHz or 24 kHz model audio down to 8 kHz through a
// windowed-sinc low-pass filter, keeping state across chunks.
type decimator struct {
	ratio int
	taps  []float64
	hist  []float64
	next  int
	carry []byte
}

func newDecimator(inRate int) *decimator {
	ratio := max(1, inRate/lineRate)
	d := &decimator{ratio: ratio}
	if ratio == 1 {
		return d
	}
	n := 16*ratio + 1
	fc := 3600.0 / float64(inRate)
	m := float64(n-1) / 2
	d.taps = make([]float64, n)
	sum := 0.0
	for k := range n {
		x := float64(k) - m
		h := 2 * fc
		if x != 0 {
			h = math.Sin(2*math.Pi*fc*x) / (math.Pi * x)
		}
		w := 0.42 - 0.5*math.Cos(2*math.Pi*float64(k)/float64(n-1)) + 0.08*math.Cos(4*math.Pi*float64(k)/float64(n-1))
		d.taps[k] = h * w
		sum += d.taps[k]
	}
	for k := range d.taps {
		d.taps[k] /= sum
	}
	d.hist = make([]float64, n-1)
	d.next = n - 1
	return d
}

func (d *decimator) process(in []byte) []byte {
	if len(d.carry) > 0 {
		in = append(d.carry, in...)
		d.carry = nil
	}
	if len(in)%2 == 1 {
		d.carry = []byte{in[len(in)-1]}
		in = in[:len(in)-1]
	}
	if d.ratio == 1 {
		return append([]byte(nil), in...)
	}
	buf := make([]float64, len(d.hist), len(d.hist)+len(in)/2)
	copy(buf, d.hist)
	for i := 0; i+1 < len(in); i += 2 {
		buf = append(buf, float64(int16(uint16(in[i])|uint16(in[i+1])<<8)))
	}
	l := len(d.taps)
	var out []byte
	for ; d.next < len(buf); d.next += d.ratio {
		acc := 0.0
		window := buf[d.next-l+1 : d.next+1]
		for k, t := range d.taps {
			acc += t * window[k]
		}
		v := int16(max(-32768, min(32767, math.Round(acc))))
		out = append(out, byte(v), byte(uint16(v)>>8))
	}
	drop := len(buf) - (l - 1)
	d.hist = append(d.hist[:0], buf[drop:]...)
	d.next -= drop
	return out
}

// mixPCM16 mixes orig and trans 16-bit LE mono PCM slices with independent
// gains (0..1) and clamped saturation. Both slices may differ in length;
// output length matches orig.
func mixPCM16(orig []byte, origVol float64, trans []byte, transVol float64) []byte {
	n := len(orig) &^ 1
	out := make([]byte, n)
	for i := 0; i < n; i += 2 {
		o := float64(int16(uint16(orig[i])|uint16(orig[i+1])<<8)) * origVol
		var t float64
		if i+1 < len(trans) {
			t = float64(int16(uint16(trans[i])|uint16(trans[i+1])<<8)) * transVol
		}
		sum := int(math.Round(o + t))
		if sum > 32767 {
			sum = 32767
		} else if sum < -32768 {
			sum = -32768
		}
		v := int16(sum)
		out[i] = byte(v)
		out[i+1] = byte(uint16(v) >> 8)
	}
	return out
}

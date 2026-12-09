// A synthesised ringtone (no audio file, so nothing extra under the CSP).
// Browsers may block it until the page has had a click; the incoming-call
// dialog still shows.

let ctx: AudioContext | null = null;
let timer: number | undefined;

function burst(c: AudioContext, at: number) {
  for (const [freq, offset] of [
    [880, 0],
    [660, 0.18],
  ] as const) {
    const osc = c.createOscillator();
    const gain = c.createGain();
    osc.type = "sine";
    osc.frequency.value = freq;
    gain.gain.setValueAtTime(0, at + offset);
    gain.gain.linearRampToValueAtTime(0.18, at + offset + 0.02);
    gain.gain.linearRampToValueAtTime(0, at + offset + 0.16);
    osc.connect(gain).connect(c.destination);
    osc.start(at + offset);
    osc.stop(at + offset + 0.17);
  }
}

export function startRingtone() {
  if (timer !== undefined) return;
  try {
    ctx = new AudioContext();
    if (ctx.state === "suspended") {
      void ctx.resume().catch(() => {});
    }
  } catch {
    return;
  }
  const ring = () => {
    if (!ctx) return;
    const t = ctx.currentTime + 0.05;
    burst(ctx, t);
    burst(ctx, t + 0.4);
  };
  ring();
  timer = window.setInterval(ring, 2500);
}

export function stopRingtone() {
  if (timer !== undefined) window.clearInterval(timer);
  timer = undefined;
  ctx?.close().catch(() => {});
  ctx = null;
}

let rbCtx: AudioContext | null = null;
let rbOwnsCtx = false;
let rbTimer: number | undefined;
let rbOsc: OscillatorNode | null = null;
let rbGain: GainNode | null = null;

// Standard 450 Hz ringback tone (1s on, 4s off) played locally during
// outgoing dialing/alerting until carrier early-media or answer arrives.
export function startRingback(externalCtx?: AudioContext | null) {
  if (rbTimer !== undefined) return;
  if (externalCtx && externalCtx.state !== "closed") {
    rbCtx = externalCtx;
    rbOwnsCtx = false;
  } else {
    try {
      rbCtx = new AudioContext();
      rbOwnsCtx = true;
    } catch {
      return;
    }
  }
  if (rbCtx.state === "suspended") {
    void rbCtx.resume().catch(() => {});
  }
  const beep = () => {
    if (!rbCtx || rbCtx.state === "closed") return;
    if (rbCtx.state === "suspended") {
      void rbCtx.resume().catch(() => {});
    }
    const t = rbCtx.currentTime + 0.05;
    const osc = rbCtx.createOscillator();
    const gain = rbCtx.createGain();
    osc.type = "sine";
    osc.frequency.value = 450;
    gain.gain.setValueAtTime(0, t);
    gain.gain.linearRampToValueAtTime(0.12, t + 0.03);
    gain.gain.setValueAtTime(0.12, t + 0.97);
    gain.gain.linearRampToValueAtTime(0, t + 1.0);
    osc.connect(gain).connect(rbCtx.destination);
    osc.start(t);
    osc.stop(t + 1.02);
    rbOsc = osc;
    rbGain = gain;
  };
  beep();
  rbTimer = window.setInterval(beep, 4000);
}

export function stopRingback() {
  if (rbTimer !== undefined) window.clearInterval(rbTimer);
  rbTimer = undefined;
  try {
    rbOsc?.stop();
    rbOsc?.disconnect();
    rbGain?.disconnect();
  } catch {
    /* ignore */
  }
  rbOsc = null;
  rbGain = null;
  if (rbOwnsCtx) {
    rbCtx?.close().catch(() => {});
  }
  rbOwnsCtx = false;
  rbCtx = null;
}

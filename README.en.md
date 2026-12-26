# SimCallHub

[中文](README.md)

**Smart 4G/5G Cellular Voice Gateway & SMS Hub (v1.7.6)**  
Built in Go with an embedded React Web UI and SQLite: native SIP VoIP PBX, auto-connected browser call audio, Wi-Fi Calling (VoWiFi), real-time bidirectional call simultaneous translation (Qwen & Doubao), iOS direct/cloud-relay dual mode, SGP.22 eSIM management, realtime AI call answering, privacy-first LLM SMS classification, RBAC multi-user accounts, and multi-channel notifications.

- **Official Website**: [https://www.sim-callhub.com](https://www.sim-callhub.com)

---

## ✨ Detailed Features

### 1. Dashboard & Multi-SIM Overview
- **Live Modem & Signal Telemetry**: Monitor all connected 4G/5G modems in one view with carrier name, RAT, cell metrics (RSRP / RSRQ / SINR), and SIM readiness.
- **Activity Summary**: Real-time today's SMS count, category distribution chart, unread counters, and recent calls with quick dial-back.

### 2. SMS & MMS Hub
- **Threaded Conversations & Long SMS**: Groups messages by peer number with web compose/reply, automatic long-SMS segmentation (GSM-7 / UCS-2), and delivery tracking.
- **MMS Reception**: Receives and parses carrier MMS multimedia attachments and stores them alongside SMS threads.
- **Synced Filter Bar & Drag Reordering**: The top SMS filter bar always reflects all configured categories (including `0`-count items) and supports **manual drag-and-drop reordering** persisted locally.
- **One-Tap OTP Extraction**: Automatically detects verification codes and highlights them with a one-click copy pill.

### 3. Privacy-First LLM SMS Classification
- **Local Regex Redaction**: Before calling any LLM, sensitive fields (bank cards, ID/passport numbers, phone numbers, amounts, tracking numbers, and OTPs) are masked locally into placeholders such as `[验证码]` / `[手机号]`.
- **Broad Model Compatibility**: Supports OpenAI-compatible endpoints (Qwen, DeepSeek, Ollama, etc.) and Anthropic APIs.
- **Custom Categories & Prompt Safeguard**: Customize category names and LLM descriptions; renaming syncs notification skip rules, and editing names/prompts displays a clear red reminder next to "Reclassify all SMS" so historical messages are only re-run on demand without accidental token burn. Includes an interactive playground to inspect redacted payloads and model logs.

### 4. Native SIP VoIP & Browser Calling
- **Pure Go SIP PBX**: Built-in RFC 3261/3550 engine (`PCMU`/`PCMA`, `inband`/`rfc-2833` DTMF) supporting multiple extensions with per-modem binding isolation, compatible with Zoiper, Groundwire, MicroSIP, and Telephone.
- **Browser Voice Calls**: Dial out, answer incoming calls, send in-call DTMF tones (for IVR hotlines), and mute directly in the browser; incoming and outgoing calls **auto-connect audio by default** with autoplay-policy fallback recovery.
- **Call History & Recordings**: Saves call logs and two-way audio recordings for inline playback and download in both Web UI and iOS.

### 5. Dual Realtime AI Call Assistant & Voicemail
- **Two Realtime Voice Models**: Supports **ByteDance Doubao Realtime** and **Alibaba Cloud Bailian Qwen-Omni-Realtime** for low-latency full-duplex voice conversations.
- **SIP Ring-Timeout Rollover**: Configure extension ring timeout (10–60s or immediate) before calls automatically hand over to the AI assistant.
- **Granular Controls & Voicemail**: Custom persona and greeting, daily/per-caller call limits, automatic call summaries and category tags, plus static TTS-generated voicemail clips (mutually exclusive with realtime AI answering).

### 6. Chip-Level SGP.22 eSIM Manager
- **Broad eUICC Compatibility**: Works with soldered eUICC chips and removable programmable cards (**Xesim X7/X2, 5ber, estk.me**) via standard ISD-R APDU channels.
- **Full Profile Lifecycle**: Inspect EID, free NVM space, and installed profiles; download/write new profiles, switch active profiles in one click (`AT+CFUN=0/1` slot reset without dropping USB), disable, rename, and delete.

### 7. Contacts & Yellow Pages
- **Contacts & Avatars**: Manage contacts with custom avatars, automatically matched across SMS conversations and call logs.
- **Built-In Yellow Pages**: Includes common banks, couriers, carriers, and service logos; supports one-click online sync from `metowolf/vCards` as well as manual add/edit/delete.

### 8. Multi-Channel Instant Notifications
- **Supported Channels**: **WeCom, Feishu (Lark), DingTalk, and Telegram Bot**.
- **Flexible Rules**: Filter out specific SMS categories, mask OTP digits in notifications, enable continuous incoming ring alerts, missed-call alerts, AI call summaries, and urgent-call notifications.

### 9. Multi-User RBAC & Security
- **Admin & Sub-Accounts**: Default `admin / admin` account (renameable and password-changeable) plus sub-accounts with per-device/SIM and per-module permissions (SMS, Calls, Contacts, Devices, Logs, and individual Settings tabs).
- **Self-Contained Storage & TLS**: Auto-generates self-signed HTTPS certificates on first boot; single-file SQLite database with backup export and restore.

### 10. Driverless `libusb` Access & Diagnostics
- **User-Space USB**: Talks directly to `/dev/bus/usb` without kernel `option.ko` serial drivers (ideal for Synology DSM 7.x), with automatic reconnect on USB drops.
- **Modem & SIM Tooling**: Supports SIM PIN/PUK unlock and auto-unlock on boot, serving cell info, web AT command console, and live operational logs.

### 11. Wi-Fi Calling (VoWiFi)
- **Pure-Go User-Space Dual-Layer IPsec Stack**: Implements IKEv2 (EAP-AKA / EAP-AKA' with USIM/ISIM APDU authentication) and a user-space ESP tunnel with zero kernel dependencies, connecting directly to carrier ePDG and IMS cores over your host Wi-Fi or wired network.
- **Roaming-Free Calls & SMS** (requires carrier VoWiFi support on your SIM): Place and receive voice calls and SMS purely over Wi-Fi/Ethernet even without cellular coverage, while traveling abroad, or with the modem in **Airplane Mode** to avoid international roaming charges.
- **Dedicated Diagnostics & Channel Indicator**: Includes a dedicated "VoWiFi" tab per device with live ePDG/IMS connectivity probing, optional auto-Airplane-Mode on registration, and green `VoWiFi` badges on incoming call popups and call logs.

### 12. Real-Time Bidirectional Call Simultaneous Translation
- **Built-In Dual Translation Engines**: Integrates **Alibaba Qwen `Qwen3.8 LiveTranslate`** (60-language auto-detection, 29 speech-output languages) and **Volcengine Doubao AST 2.0** (48 languages + 9 Chinese dialects, Chinese-English bidirectional auto-reversal, and custom hotword/glossary support).
- **Real-Time Voice Cloning & Two-Way Speech**: Automatically detects the remote caller's language and translates it in real time, while translating your speech into the caller's language **cloning your own voice** (the caller hears only the translated audio); supports per-model and per-region encrypted WorkspaceId and API Key storage.
- **In-Call Mixing & Live Bilingual Subtitles**: Toggle directly from the call bar with dual real-time sliders for **Caller Original Volume** and **Translated Audio Volume**, on-the-fly target language switching, and collapsible live bilingual subtitles.

---

## 📲 iOS Companion App

Works with your self-hosted SimCallHub server via **free direct connection** (LAN / public HTTPS) or **cloud relay mode**, letting you manage SMS, handle calls and play recordings, inspect SIM/signal status, and switch eSIM profiles from your iPhone.

- **App Store**: [https://apps.apple.com/app/id6838159599](https://apps.apple.com/app/id6838159599)

<img src="docs/images/simcallhub_appstore_qr.png" alt="SimCallHub App Store QR Code" width="180" />

---

## 🖥️ Supported Hardware & OS

| Category | Supported | Notes |
| :--- | :--- | :--- |
| **Modems** | Quectel **EC20 / EC25 / EG25** (recommended)<br>EC21 / EG91 / EG95 / SIM7600 | EC20/EC25 verified end-to-end (UAC voice, SMS, SGP.22 eSIM) |
| **eSIM / eUICC** | Onboard eUICC, Xesim X7/X2, 5ber, estk.me | Uses standard 3GPP `AT+CCHO` / `AT+CGLA` ISD-R channels |
| **Host OS** | Synology DSM 6.2/7.x, fnOS, Linux (`amd64`/`arm64`), macOS | Multi-arch Docker images and standalone binaries |

---

## 🐳 Quick Start

### 1. Docker Compose (Recommended)

Create `docker-compose.yml` (`network_mode: host` is recommended to avoid NAT issues with SIP/RTP):

```yaml
version: '3.8'

services:
  simcallhub:
    image: simcallhub:v1.7.6
    container_name: simcallhub
    restart: unless-stopped
    privileged: true
    network_mode: host
    volumes:
      - ./data:/data
      # Use volumes (not devices) so USB hotplug/re-enumeration works without restarting
      - /dev/bus/usb:/dev/bus/usb
    environment:
      - TZ=Asia/Shanghai
      - SIMCALLHUB_DATA=/data
      - SIM_SIP_USER=1001
      - SIM_SIP_PASS=12345678
      - SIM_SIP_LISTEN=0.0.0.0:5060
    command: ["serve", "-listen", "0.0.0.0", "-transport", "usb"]
```

- **Synology Offline Package**: Load the matching archive (`docker load -i simcallhub.tar` for x86_64 or `docker load -i simcallhub-arm64.tar` for ARM64), then run `docker compose up -d`.
- **Web Console**: Open `https://<NAS_IP>:9081` (accept the self-signed certificate). Default login is **`admin` / `admin`** — change it right after your first login.

### 2. Building from Source / CLI

```sh
# Requires libusb + pkg-config (macOS) or libusb-1.0-0-dev (Linux)
make build
./bin/simcallhub serve -listen 0.0.0.0 -transport usb

# Useful CLI commands
simcallhub passwd          # Reset admin password
simcallhub at 'ATI'        # Send raw AT command while stopped
simcallhub version         # Print version
```

---

## 🛠️ SIP Client Essentials (e.g. Zoiper)

Works with **Zoiper**, **Groundwire**, **MicroSIP**, and **Telephone**. Key settings:

1. **Account**: Domain `<NAS_IP>:5060`, username/password matching `SIM_SIP_USER` / `SIM_SIP_PASS`, Outbound Proxy **off**.
2. **Transport**: Use **`UDP`**; disable TLS and IPv6.
3. **Disable STUN**: Keep `Enable STUN` **off** on LAN to prevent one-way or silent RTP audio.
4. **Codecs**: Keep only **`u-law (PCMU)`** and **`a-law (PCMA)`** enabled; disable video codecs (`VP8`, `H.264`).
5. **DTMF**: Set to **`inband`** for reliable IVR / carrier hotline keypad input.

---

## ⚙️ Key Environment Variables & Flags

| Variable / Flag | Default | Description |
| :--- | :--- | :--- |
| `SIMCALLHUB_DATA` / `-data` | `/data` | SQLite DB, recordings, config, and TLS certificates |
| `SIMCALLHUB_PORT` / `-port` | `9081` | Web UI HTTPS port |
| `SIM_SIP_LISTEN` / `-sip-listen` | `0.0.0.0:5060` | SIP signaling listen address and UDP port |
| `SIM_SIP_USER` / `-sip-user` | `1001` | Default SIP extension username |
| `SIM_SIP_PASS` / `-sip-pass` | `12345678` | Default SIP extension password |
| `-sip-rtp-start` / `-sip-rtp-end` | `20000` / `20100` | RTP media UDP port range |
| `-sip-timeout` | `20` | Ring timeout in seconds before AI takeover |
| `-transport` | `usb` | Modem transport: `usb` (`libusb`) or `serial` |

---

## 📄 License

[MIT](LICENSE). Issues and pull requests are welcome.

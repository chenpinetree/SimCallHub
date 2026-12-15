# SimCallHub

[中文](README.md)

**Smart 4G/5G Cellular Voice Gateway & SMS Hub (v1.4.10)**  
Built in Go with an embedded React Web UI and SQLite: native SIP VoIP PBX, auto-connected browser call audio, iOS direct/cloud-relay dual mode, SGP.22 eSIM management, realtime AI call answering, privacy-first LLM SMS classification, RBAC multi-user accounts, and multi-channel notifications.

---

## ✨ Key Features

- **📱 Native SIP VoIP & Browser Calling**: Pure Go RFC 3261/3550 engine (`PCMU`/`PCMA`, `inband`/`rfc-2833` DTMF) compatible with Zoiper, Groundwire, MicroSIP, and Telephone. Browser calls auto-connect audio by default with autoplay-policy fallback recovery.
- **📲 iOS Companion & Dual-Mode Access**: Works with the SimCallHub iOS app, supporting both **free direct connection** and **cloud relay** modes (`Settings → iOS & Cloud Relay`).
- **🤖 Realtime AI Call Assistant**: Supports **ByteDance Doubao Realtime** and **Alibaba Cloud Bailian Qwen-Omni-Realtime**. Unanswered calls roll over to full-duplex AI answering with custom persona, daily/per-caller limits, call recording, and instant summary push.
- **💳 Chip-Level SGP.22 eSIM Manager**: Reads EID, free NVM, and profiles on soldered eUICC chips and removable cards (**Xesim X7/X2, 5ber, estk.me**). Supports one-click profile switching via `AT+CFUN=0/1` slot reset without dropping the USB link, plus disable, rename, and delete.
- **✉️ Privacy-First LLM SMS Sorting & MMS**: Masks sensitive numbers/codes locally via regex before calling Qwen / DeepSeek / OpenAI-compatible models to categorize SMS into 9 buckets with one-tap OTP copy. Also supports MMS reception, contacts, and caller labeling.
- **🔔 Multi-Channel Notifications**: Pushes filtered SMS, incoming/missed calls, AI summaries, and urgent call alerts to WeCom, Feishu (Lark), DingTalk, and Telegram Bot.
- **👥 Multi-User RBAC**: Default admin account (`admin` / `admin`) with full permissions, plus sub-accounts with per-device/SIM and per-module access control.
- **⚡ Driverless `libusb` Direct Access**: Talks directly to `/dev/bus/usb` without kernel `option.ko` serial drivers (ideal for Synology DSM 7.x), with auto-reconnect and self-signed HTTPS.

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
    image: simcallhub:v1.4.10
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

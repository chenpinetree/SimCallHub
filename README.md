# SimCallHub

[English](README.en.md)

**基于 4G/5G 蜂窝模组的智能电话网关与短信中枢（v1.4.10）**  
集成纯 Go 原生 SIP VoIP 分机、网页免点击自动接入通话、iOS 直连/云中继双模式、SGP.22 eSIM 在线切卡、双实时语音大模型 AI 代接、大模型短信脱敏分类、多账号权限管理与全渠道即时推送。

---

## ✨ 核心功能

- **📱 原生 SIP VoIP 与网页直接通话**：纯 Go 实现 RFC 3261/3550 引擎（PCMU/PCMA、DTMF `inband`/`rfc-2833`），适配 Zoiper、Groundwire、MicroSIP、Telephone；网页端来电接听与拨出**默认自动接入通话声音**（支持自动播放拦截兜底恢复）。
- **📲 iOS 客户端与双模式接入**：支持 SimCallHub iOS 客户端，可在「设置 → iOS 与云中继」切换**免费直连模式**或**云中继模式**。
- **🤖 双实时语音大模型 AI 代接**：支持**火山引擎豆包实时语音大模型**与**阿里百炼通义千问实时语音模型（Qwen-Omni-Realtime）**；分机超时未接自动切入全双工 AI 代接，支持自定义人设、单日/单号限额、自动录音与通话纪要推送。
- **💳 芯片级 SGP.22 eSIM 管理**：兼容板载 eUICC 芯片及 **Xesim（X7/X2）、5ber、estk.me** 等实体可写卡；支持读取 EID/剩余空间与 Profile 列表，在线一键启用切换（`AT+CFUN=0/1` 卡槽冷复位不断开 USB）、停用、改名与删除。
- **✉️ 大模型短信脱敏分类与彩信**：接收短信先经本地正则脱敏（掩码银行卡、身份证、手机号、验证码），再由通义千问 / DeepSeek / OpenAI 兼容模型归类为 9 大类别并高亮提取验证码；支持彩信（MMS）接收、通讯录与号码标记。
- **🔔 全渠道消息推送**：支持企业微信、飞书、钉钉、Telegram Bot，可按短信分类、来电振铃、未接来电、AI 纪要与紧急来电规则过滤推送。
- **👥 多账号 RBAC 权限管理**：默认管理员 `admin / admin`（拥有全部权限，可改名改密），支持创建子账号并精细授权可访问的设备/SIM 卡及功能模块。
- **⚡ libusb 免驱直连**：用户态直接挂载 `/dev/bus/usb` 通信，无需群晖 DSM 7.x 移除的 `option.ko` 内核串口驱动；内置断线重连与 SQLite 单文件存储，首次启动自动生成自签 HTTPS 证书。

---

## 📲 配套 iOS 客户端

需配合本项目容器服务端使用，支持通过**免费直连模式**（局域网 / 公网 HTTPS）或**云中继模式**在 iPhone 上远程收发短信、接听/回拨电话与播放通话录音、查看信号与 SIM 卡状态及在线切换 eSIM 配置。

- **App Store 下载**：[https://apps.apple.com/app/id6838159599](https://apps.apple.com/app/id6838159599)

<img src="docs/images/simcallhub_appstore_qr.png" alt="SimCallHub App Store 下载二维码" width="180" />

---

## 🖥️ 支持硬件与系统

| 类别 | 支持范围 | 说明 |
| :--- | :--- | :--- |
| **蜂窝模组** | 移远 **EC20 / EC25 / EG25**（推荐）<br>EC21 / EG91 / EG95 / SIM7600 | EC20/EC25 全功能真机验证（UAC 语音 + 短信 + SGP.22 eSIM） |
| **eSIM 芯片** | 板载 eUICC、Xesim X7/X2、5ber、estk.me | 自动识别 ISD-R 通道并读取 Profile |
| **宿主系统** | 群晖 DSM 6.2/7.x（含黑群晖）、飞牛 fnOS、Linux (amd64/arm64)、macOS | Docker 多架构支持，Linux/macOS 亦支持二进制直跑 |

---

## 🐳 快速部署

### 1. Docker Compose（推荐）

创建 `docker-compose.yml`（推荐使用 `network_mode: host` 避免 NAT 影响 SIP/RTP 媒体流）：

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
      # 使用 volumes 挂载（而非 devices），支持热插拔/重枚举免重启容器
      - /dev/bus/usb:/dev/bus/usb
    environment:
      - TZ=Asia/Shanghai
      - SIMCALLHUB_DATA=/data
      - SIM_SIP_USER=1001          # SIP 分机号
      - SIM_SIP_PASS=12345678      # SIP 分机密码
      - SIM_SIP_LISTEN=0.0.0.0:5060
    command: ["serve", "-listen", "0.0.0.0", "-transport", "usb"]
```

- **群晖离线包部署**：导入对应架构镜像（x86_64 执行 `docker load -i simcallhub.tar`，ARM64 执行 `docker load -i simcallhub-arm64.tar`），随后执行 `docker compose up -d`。
- **登录控制台**：浏览器访问 `https://<NAS_IP>:9081`（自签证书提示风险时选择“继续前往”），默认管理员账号密码为 **`admin` / `admin`**，登录后请及时修改密码。

### 2. 原生二进制 / 源码编译

```sh
# 源码编译（macOS 需先安装 libusb pkg-config；Linux 需 libusb-1.0-0-dev）
make build
./bin/simcallhub serve -listen 0.0.0.0 -transport usb

# 其他常用子命令
simcallhub passwd          # 修改管理员密码
simcallhub at 'ATI'        # 停机状态下发送原始 AT 指令
simcallhub version         # 查看当前版本
```

---

## 🛠️ SIP 客户端接入要点（以 Zoiper 为例）

适配 **Zoiper**（iOS/Android）、**Groundwire**（iOS/Android 锁屏推送）、**MicroSIP**（Windows）、**Telephone**（macOS）。配置时注意以下 5 个核心避坑项：

1. **服务器与账号**：Domain 填 `<NAS_IP>:5060`，账号密码对应 `SIM_SIP_USER` / `SIM_SIP_PASS`，关闭 Outbound Proxy。
2. **传输协议**：选择 **`UDP`**，关闭 TLS 与 IPv6。
3. **关闭 STUN**：务必关闭 `Enable STUN`，否则局域网内会导致 RTP 单通或无声。
4. **音频与视频编码**：音频仅保留 **`u-law (PCMU)`** 与 **`a-law (PCMA)`**；关闭 `VP8`、`H.264` 等所有视频编码。
5. **DTMF 按键音**：建议设为 **`inband`（带内音频）**，确保拨打 10086 等客服热线按键有效。

---

## ⚙️ 常用环境变量与参数

| 参数 / 环境变量 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `SIMCALLHUB_DATA` / `-data` | `/data` | SQLite 数据库、录音、配置与 TLS 证书目录 |
| `SIMCALLHUB_PORT` / `-port` | `9081` | Web 控制台 HTTPS 端口 |
| `SIM_SIP_LISTEN` / `-sip-listen` | `0.0.0.0:5060` | SIP 信令监听地址与 UDP 端口 |
| `SIM_SIP_USER` / `-sip-user` | `1001` | 默认 SIP 分机账号 |
| `SIM_SIP_PASS` / `-sip-pass` | `12345678` | 默认 SIP 分机密码 |
| `-sip-rtp-start` / `-sip-rtp-end` | `20000` / `20100` | RTP 媒体流 UDP 端口范围 |
| `-sip-timeout` | `20` | 分机振铃超时秒数（超时后自动转入 AI 代接） |
| `-transport` | `usb` | 模组连接模式：`usb`（libusb 免驱）或 `serial` |

---

## ❓ 常见问题 (FAQ)

- **黑群晖 DSM 7.x 没有 `/dev/ttyUSB*` 能用吗？**  
  可以。`SimCallHub` 在 `-transport usb` 模式下通过用户态 `libusb` 直接访问 `/dev/bus/usb`，不依赖群晖内核的 `option.ko` 串口驱动。
- **eSIM 切换后需要拔插或重启设备吗？**  
  不需要。在「设备 → eSIM」点击启用切换后，系统通过 `AT+CFUN=0/1` 对卡槽冷复位并自动刷新 SIM 身份与短信状态，全程不断开 USB 连接。
- **为什么外网或 4G/5G 下用 SIP 软电话单向无声？**  
  优先推荐使用 **Tailscale / WireGuard** 组网直连内网 IP；若走路由器端口映射，需同时映射 `5060/udp` 与 `20000-20100/udp`，并确保客户端已关闭 STUN。

---

## 📄 开源许可

本项目基于 [MIT License](LICENSE) 开源。欢迎提交 Issue 与 Pull Request。

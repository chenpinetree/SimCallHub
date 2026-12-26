# SimCallHub

[English](README.en.md)

**基于 4G/5G 蜂窝模组的智能电话网关与短信中枢（v1.7.6）**  
集成纯 Go 原生 SIP VoIP 分机、网页免点击自动接入通话、Wi-Fi 通话（VoWiFi）、通话实时双向同声传译（千问 & 豆包）、iOS 直连/云中继双模式、SGP.22 eSIM 在线切卡、双实时语音大模型 AI 代接、大模型短信脱敏分类、多账号权限管理与全渠道即时推送。

- **官方网站**：[https://www.sim-callhub.com](https://www.sim-callhub.com)

---

## ✨ 功能详情介绍

### 1. 仪表盘与多卡聚合控制台
- **多模组实时总览**：同屏查看所有在线 4G/5G 模组、运营商名称、网络制式、信号强度（RSRP / RSRQ / SINR）与 SIM 卡就绪状态。
- **数据看板**：实时统计今日收发短信数、各分类占比、未读数与最近通话记录，支持一键跳转筛选或快速回拨。

### 2. 短信与彩信中心
- **会话聚合与长短信收发**：按发件人号码自动聚合会话，支持网页端发送/回复短信、长短信自动分片（GSM-7 / UCS-2）与发送状态追踪。
- **彩信（MMS）支持**：支持接收并解析运营商彩信图文附件，完整保留在会话记录中。
- **智能分类标签与拖拽排序**：短信顶部筛选栏全面同步「智能分类」配置（含数量为 `0` 的类别），支持**手动拖拽自定义分类前后顺序**并持久化保存。
- **验证码高亮提取**：自动识别短信中的验证码/动态码并高亮展示，支持一键复制。

### 3. 大模型智能分类与本地隐私脱敏
- **本地正则脱敏引擎**：短信内容在离开本机前，自动将银行卡号、身份证/护照、手机号、金额、订单号与验证码替换为占位符（如 `[验证码]`、`[手机号]`），最大限度保护隐私。
- **多模型兼容**：支持 OpenAI 兼容接口（通义千问、DeepSeek、Ollama 等）与 Anthropic 接口。
- **自定义类别与提示词**：支持自定义分类名称与给大模型的判断说明；修改类别名称或提示词后自动同步通知跳过列表，并在按钮旁红色提示按需「重新分类全部短信」（避免自动重跑意外消耗 Token）。内置「试一试」面板，可实时检查脱敏效果与模型请求日志。

### 4. 原生 SIP VoIP 与网页直接通话
- **纯 Go SIP 服务端**：内置 RFC 3261/3550 引擎（`PCMU`/`PCMA` 音频、`inband`/`rfc-2833` DTMF），支持多分机账号与 4G 模组设备绑定隔离，适配 Zoiper、Groundwire、MicroSIP、Telephone。
- **网页端直接通话**：支持网页端拨打电话、接听来电、通话中 DTMF 按键（适配 10086 等 IVR 菜单）与静音；来电接听与拨出**默认自动接入通话声音**（支持自动播放拦截兜底恢复）。
- **通话记录与录音**：自动留存来去电记录与双向通话录音，支持网页端与 iOS 端在线播放及下载。

### 5. 双实时语音大模型 AI 代接与语音留言
- **双实时语音引擎**：支持**火山引擎豆包实时语音大模型**与**阿里百炼通义千问实时语音模型（Qwen-Omni-Realtime）**，低延迟全双工语音对话。
- **分机超时自动切入**：可设置 SIP 分机振铃超时时间（10–60 秒或立即切入），超时无人接听时自动由 AI 代接。
- **精细控制与语音留言**：支持自定义 AI 人设与开场白、单日/单号码通话限额、自动生成通话纪要与分类标签；亦支持使用静态语音留言（TTS 生成音频落盘），与实时 AI 代接自动互斥校验。

### 6. 芯片级 SGP.22 eSIM 管理
- **广泛兼容**：支持模组板载 eUICC 芯片及 **Xesim（X7/X2）、5ber、estk.me** 等实体可写卡，自动识别 ISD-R 通道。
- **完整生命周期管理**：在线读取 EID、剩余可用空间与 Profile 列表，支持下载写入新 eSIM、一键启用切换（通过 `AT+CFUN=0/1` 卡槽冷复位，全程不断开 USB）、停用、重命名与删除。

### 7. 通讯录与黄页
- **联系人管理**：支持添加/编辑联系人、上传自定义头像，自动关联短信与通话记录显示姓名与头像。
- **内置机构黄页**：内置常见银行、快递、运营商与互联网服务黄页及图标，支持在「通讯录 → 黄页」一键从 `metowolf/vCards` 在线更新同步，也支持手动增删改机构与号码。

### 8. 全渠道即时推送
- **多平台接入**：支持 **企业微信、飞书（Lark）、钉钉、Telegram Bot**。
- **精细化推送规则**：支持按短信分类过滤跳过推送、隐藏验证码原文、来电振铃持续提醒、未接来电通知、AI 通话纪要推送与紧急来电告警。

### 9. 多账号 RBAC 权限管理与安全
- **主/子账号体系**：默认管理员 `admin / admin`（拥有全部权限，可改名改密），支持创建多个子账号并独立授权可访问的设备/SIM 卡与功能模块（短信、通话、通讯录、设备、日志、各项设置）。
- **安全与数据存储**：首次启动自动生成自签 HTTPS 证书；采用 SQLite 单文件存储，支持备份导出与恢复。

### 10. 免驱 USB 直连与运维调试
- **libusb 用户态直连**：直接挂载 `/dev/bus/usb` 与模组通信，无需群晖 DSM 7.x 已移除的 `option.ko` 串口驱动，内置断线自动重连。
- **SIM 卡与模组运维**：支持 SIM 卡 PIN/PUK 解锁与保存 PIN 开机自动解锁、基站小区参数查看、网页 AT 指令控制台与实时运行日志。

### 11. Wi-Fi 通话（Wi-Fi Calling / VoWiFi）
- **纯 Go 用户态双层 IPsec 栈**：内置 IKEv2（EAP-AKA / EAP-AKA' + USIM/ISIM APDU 鉴权）与用户态 ESP 隧道（零内核依赖），通过宿主机 Wi-Fi 或有线网络直连运营商 ePDG 与 IMS 核心网。
- **无漫游费收发短信与高清通话**（需 SIM 卡所属运营商支持 VoWiFi）：在无蜂窝信号、海外漫游或模组开启**飞行模式**下，依然可通过 Wi-Fi/网线通道稳定完成双向语音通话与短信收发，彻底规避国际漫游话费。
- **一键探测与防漫游保障**：设备页提供独立「VoWiFi」面板，支持在线检测 ePDG 建链与 IMS 注册状态，并支持「连上后自动飞行模式」；来电弹窗与通话记录均清晰标注绿色 `VoWiFi` 通道标识。

### 12. 通话实时双向同声传译
- **内置双同传大模型**：同时内置**阿里千问 `Qwen3.8 LiveTranslate`**（支持 60 种语言自动识别与 29 种语音输出）与**火山引擎豆包同声传译 2.0**（支持 48 语种 + 9 种中文方言、中英反转互译及热词/术语词典）。
- **实时声音复刻与双向传译**：自动识别对方语言并实时翻译播报，同时将你说的话**模仿你的真实音色**翻译为对方语种（对方仅听到翻译后的语音，不漏原声）；支持分模型、分地域（北京/新加坡）独立加密保存业务空间 ID 与 API Key。
- **通话中精细控制与双语字幕**：通话栏内置快捷开关，支持实时调节**对方原声音量**与**同声翻译音量**滑块、动态切换目标语言，并在通话栏上方实时展示可折叠的双语对照字幕。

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
    image: simcallhub:v1.7.6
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

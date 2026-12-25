package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/chenpinetree/SimCallHub/internal/agent/modem"
	"github.com/chenpinetree/SimCallHub/internal/agent/vowifi"
)

// ErrLastAttempt means the operation would use the SIM's last PIN attempt;
// callers must confirm explicitly (force) to go ahead.
var ErrLastAttempt = errors.New("只剩最后 1 次 PIN 尝试机会，输错将锁卡，需要 PUK 才能解锁")

// friendly turns modem error results into messages for people.
func friendly(err error) error {
	var cmdErr *modem.CommandError
	if !errors.As(err, &cmdErr) {
		return err
	}
	result := strings.ToLower(cmdErr.Result)
	switch {
	case strings.Contains(result, "incorrect password") || strings.HasSuffix(result, " 16"):
		return errors.New("密码错误，已消耗一次尝试机会")
	case strings.Contains(result, "puk required") || strings.HasSuffix(result, " 12"):
		return errors.New("SIM 卡已被锁定，需要 PUK 码解锁")
	case strings.Contains(result, "not inserted") || strings.HasSuffix(result, " 10"):
		return errors.New("未检测到 SIM 卡")
	case strings.Contains(result, "not allowed") || strings.HasSuffix(result, " 3"):
		return errors.New("模组不允许此操作（当前状态下不支持）")
	case strings.Contains(result, "not supported") || strings.HasSuffix(result, " 4"):
		return errors.New("模组不支持此操作")
	}
	return fmt.Errorf("模组返回错误：%s", cmdErr.Result)
}

// guardPIN refuses to spend the last PIN attempt without force.
func guardPIN(ctx context.Context, m *modem.Modem, force bool) error {
	left, _, err := m.PINRetries(ctx)
	if err == nil && left <= 1 && !force {
		return ErrLastAttempt
	}
	return nil
}

// EnterPIN unlocks a SIM that is waiting for its PIN.
func (s *Service) EnterPIN(ctx context.Context, pin string, force bool) error {
	return s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		state, err := m.SIMState(ctx)
		if err != nil {
			return friendly(err)
		}
		if state != modem.SIMPIN {
			return fmt.Errorf("SIM 卡当前不需要 PIN（状态：%s）", state)
		}
		if err := guardPIN(ctx, m, force); err != nil {
			return err
		}
		if err := m.EnterPIN(ctx, pin); err != nil {
			s.note(ctx, "warn", "手动输入 SIM PIN 失败")
			return friendly(err)
		}
		s.pinBlocked.Store(false)
		s.note(ctx, "info", "SIM 卡已解锁（手动输入 PIN）")
		return nil
	})
}

// EnterPUK unblocks a PUK-locked SIM and sets a new PIN.
func (s *Service) EnterPUK(ctx context.Context, puk, newPIN string) error {
	return s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		state, err := m.SIMState(ctx)
		if err != nil {
			return friendly(err)
		}
		if state != modem.SIMPUK {
			return fmt.Errorf("SIM 卡当前不需要 PUK（状态：%s）", state)
		}
		if err := m.EnterPUK(ctx, puk, newPIN); err != nil {
			s.note(ctx, "warn", "输入 PUK 失败")
			return friendly(err)
		}
		s.pinBlocked.Store(false)
		s.note(ctx, "info", "SIM 卡已用 PUK 解锁并设置了新 PIN")
		return nil
	})
}

// SetPINLock turns the power-up PIN requirement on or off.
func (s *Service) SetPINLock(ctx context.Context, enabled bool, pin string, force bool) error {
	return s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		if err := guardPIN(ctx, m, force); err != nil {
			return err
		}
		if err := m.SetPINLock(ctx, enabled, pin); err != nil {
			return friendly(err)
		}
		if enabled {
			s.note(ctx, "info", "已开启 SIM PIN 锁")
		} else {
			s.note(ctx, "info", "已关闭 SIM PIN 锁")
		}
		return nil
	})
}

// ChangePIN replaces the SIM PIN.
func (s *Service) ChangePIN(ctx context.Context, oldPIN, newPIN string, force bool) error {
	return s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		if err := guardPIN(ctx, m, force); err != nil {
			return err
		}
		if err := m.ChangePIN(ctx, oldPIN, newPIN); err != nil {
			return friendly(err)
		}
		s.note(ctx, "info", "已修改 SIM PIN")
		return nil
	})
}

// ResumeAutoUnlock re-enables automatic unlocking after the stored PIN was
// changed.
func (s *Service) ResumeAutoUnlock() {
	s.pinBlocked.Store(false)
	s.update(func(*Snapshot) {})
}

// Reboot restarts the module; the connection comes back on its own.
func (s *Service) Reboot(ctx context.Context) error {
	return s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		s.note(ctx, "info", "正在重启模组")
		return friendly(m.Reboot(ctx))
	})
}

// SetRadio switches between normal operation and airplane mode.
func (s *Service) SetRadio(ctx context.Context, on bool) error {
	fun, text := modem.FunAirplane, "已开启飞行模式（射频关闭，收不到短信）"
	if on {
		fun, text = modem.FunFull, "已关闭飞行模式"
	}
	return s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		if err := m.SetFunctionality(ctx, fun); err != nil {
			return friendly(err)
		}
		s.note(ctx, "info", text)
		return nil
	})
}

// SetScanMode limits the radio technologies the module may use.
func (s *Service) SetScanMode(ctx context.Context, mode int) error {
	return s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		if err := m.SetScanMode(ctx, mode); err != nil {
			return friendly(err)
		}
		s.note(ctx, "info", "网络制式已设为："+modem.ScanModes[mode])
		return nil
	})
}

// Console runs a command typed in the AT console.
func (s *Service) Console(ctx context.Context, cmd string) ([]string, error) {
	cmd = strings.TrimSpace(cmd)
	if err := modem.CheckConsole(cmd); err != nil {
		return nil, err
	}
	var lines []string
	err := s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		s.note(ctx, "info", "AT 控制台执行："+modem.Redact(cmd))
		var err error
		lines, err = m.Raw(ctx, cmd, modem.ConsoleTimeout)
		return err
	})
	return lines, err
}

// Refresh re-reads the modem status now instead of at the next poll.
func (s *Service) Refresh(ctx context.Context) error {
	return s.Do(ctx, func(context.Context, *modem.Modem) error { return nil })
}

// VoWiFiProbeReport summarizes an online VoWiFi ePDG/EAP-AKA + IMS SIP REGISTER diagnostic run.
type VoWiFiProbeReport struct {
	OK          bool                      `json:"ok"`
	IMSI        string                    `json:"imsi,omitempty"`
	MCC         string                    `json:"mcc,omitempty"`
	MNC         string                    `json:"mnc,omitempty"`
	EPDGHost    string                    `json:"epdgHost,omitempty"`
	ResolvedIPs []string                  `json:"resolvedIps,omitempty"`
	EPDGIP      string                    `json:"epdgIp,omitempty"`
	NATDetected bool                      `json:"natDetected,omitempty"`
	DHGroup     uint16                    `json:"dhGroup,omitempty"`
	EncrKeyBits int                       `json:"encrKeyBits,omitempty"`
	EAPMethod   string                    `json:"eapMethod,omitempty"`
	IMSIPv4     []string                  `json:"imsIpv4,omitempty"`
	IMSIPv6     []string                  `json:"imsIpv6,omitempty"`
	PCSCFv4     []string                  `json:"pcscfIpv4,omitempty"`
	PCSCFv6     []string                  `json:"pcscfIpv6,omitempty"`
	DNSv4       []string                  `json:"dnsIpv4,omitempty"`
	DNSv6       []string                  `json:"dnsIpv6,omitempty"`
	IMS         *vowifi.IMSRegisterResult `json:"ims,omitempty"`
	IMSError    string                    `json:"imsError,omitempty"`
	Logs        []string                  `json:"logs"`
	Error       string                    `json:"error,omitempty"`
}

type modemATRunner struct{ m *modem.Modem }

func (a modemATRunner) RunAT(ctx context.Context, cmd string, timeout time.Duration) ([]string, error) {
	return a.m.Raw(ctx, cmd, timeout)
}

func ipStrings(ips []net.IP) []string {
	if len(ips) == 0 {
		return nil
	}
	out := make([]string, len(ips))
	for i, ip := range ips {
		out[i] = ip.String()
	}
	return out
}

// ProbeVoWiFi runs a non-destructive Phase 1 ePDG + USIM EAP-AKA probe on the active modem.
func (s *Service) ProbeVoWiFi(ctx context.Context, epdgOverride string, akaPrime bool) (*VoWiFiProbeReport, error) {
	report := &VoWiFiProbeReport{Logs: []string{}}
	logf := func(format string, args ...any) {
		report.Logs = append(report.Logs, fmt.Sprintf(format, args...))
	}

	err := s.Do(ctx, func(ctx context.Context, m *modem.Modem) error {
		at := modemATRunner{m: m}
		id, err := vowifi.ReadSIMIdentity(ctx, at)
		if err != nil {
			return err
		}
		report.IMSI = id.IMSI
		report.MCC = id.MCC
		report.MNC = id.MNC
		logf("读取 SIM 身份成功: IMSI=%s (MCC=%s, MNC=%s)", id.IMSI, id.MCC, id.MNC)

		host := id.EPDGHost
		if strings.TrimSpace(epdgOverride) != "" {
			host = strings.TrimSpace(epdgOverride)
		}
		report.EPDGHost = host

		var epdgIP net.IP
		if parsed := net.ParseIP(host); parsed != nil {
			epdgIP = parsed
			report.ResolvedIPs = []string{parsed.String()}
			logf("使用指定 ePDG IP: %s", epdgIP)
		} else {
			logf("正在解析 ePDG 域名: %s", host)
			ips, err := vowifi.ResolveEPDG(ctx, host)
			if err != nil {
				return err
			}
			report.ResolvedIPs = ipStrings(ips)
			epdgIP = ips[0]
			logf("DNS 解析成功: %v（选用 %s）", report.ResolvedIPs, epdgIP)
		}

		usim, err := vowifi.OpenUSIM(ctx, at)
		if err != nil {
			return err
		}
		defer usim.Close(ctx)
		logf("已打开 USIM 逻辑通道 (AID=%s)", usim.AID())

		sa, err := vowifi.EstablishTunnel(ctx, vowifi.ProbeConfig{
			EPDGIP:   epdgIP,
			Identity: id,
			SIM:      usim,
			UsePrime: akaPrime,
			Timeout:  25 * time.Second,
			Logf: func(format string, args ...any) {
				logf("[IKEv2] "+format, args...)
			},
		})
		if err != nil {
			return err
		}
		res := sa.Result

		report.OK = true
		report.EPDGIP = res.EPDGIP.String()
		report.NATDetected = res.NATDetected
		report.DHGroup = res.DHGroup
		report.EncrKeyBits = res.EncrKeyBits
		report.EAPMethod = res.EAPMethod
		report.IMSIPv4 = ipStrings(res.IMSIPv4)
		report.IMSIPv6 = ipStrings(res.IMSIPv6)
		report.PCSCFv4 = ipStrings(res.PCSCFv4)
		report.PCSCFv6 = ipStrings(res.PCSCFv6)
		report.DNSv4 = ipStrings(res.DNSv4)
		report.DNSv6 = ipStrings(res.DNSv6)
		logf("VoWiFi ePDG 建链成功！认证=%s, IMS IPv4=%v, IMS IPv6=%v, P-CSCF v4=%v, P-CSCF v6=%v",
			report.EAPMethod, report.IMSIPv4, report.IMSIPv6, report.PCSCFv4, report.PCSCFv6)

		// Phase 2: Bring up user-space ESP tunnel and attempt IMS SIP REGISTER.
		tun, err := vowifi.NewESPTunnel(sa, func(format string, args ...any) {
			logf("[ESP] "+format, args...)
		})
		if err != nil {
			_ = sa.Close()
			report.IMSError = err.Error()
			logf("[ESP] 启动失败: %v", err)
			return nil
		}
		defer tun.Close()

		imsID := vowifi.ReadIMSIdentity(ctx, at, id)
		logf("[IMS] 身份 (%s): IMPI=%s, Domain=%s", imsID.Source, imsID.IMPI, imsID.Domain)
		var imsAuth vowifi.SIMAuthBackend = usim
		if imsID.Source == "isim" {
			if isim, err := vowifi.OpenISIM(ctx, at); err == nil {
				defer isim.Close(ctx)
				imsAuth = isim
				logf("[IMS] 已打开 ISIM 鉴权通道 (AID=%s)", isim.AID())
			}
		}
		imsCtx, imsCancel := context.WithTimeout(ctx, 20*time.Second)
		defer imsCancel()
		imsRes, imsErr := vowifi.ProbeIMSRegister(imsCtx, tun, imsID, imsAuth, func(format string, args ...any) {
			logf("[IMS] "+format, args...)
		})
		report.IMS = imsRes
		if imsErr != nil {
			report.IMSError = imsErr.Error()
			logf("[IMS] 注册未通过: %v", imsErr)
		}
		return nil
	})
	if err != nil {
		report.Error = friendly(err).Error()
		logf("探测失败: %s", report.Error)
		s.note(ctx, "warn", "VoWiFi 探测失败："+report.Error)
		return report, nil
	}
	s.note(ctx, "info", fmt.Sprintf("VoWiFi 探测成功：%s (%s)", report.EPDGHost, report.EAPMethod))
	return report, nil
}

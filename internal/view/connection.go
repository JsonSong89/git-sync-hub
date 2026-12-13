package view

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"git-sync-hub/internal/agent"
)

// SettingsPage holds the editable fields for the 连接与设置 screen.
type SettingsPage struct {
	ClientID        string
	ServerURL       string
	WSToken         string
	ShowToken       bool
	LogLevel        string
	FallbackPollSec string
	SyncOnReconnect bool
	AutoConnect     bool
	MinimizeToTray  bool
	OpenAtLogin     bool
}

func (a *App) loadSettingsForm(cfg agent.Config) {
	a.Settings.ClientID = cfg.ClientID
	a.Settings.ServerURL = cfg.ServerURL
	a.Settings.WSToken = cfg.WSToken
	a.Settings.LogLevel = cfg.LogLevel
	if a.Settings.LogLevel == "" {
		a.Settings.LogLevel = "info"
	}
	a.Settings.FallbackPollSec = strconv.Itoa(cfg.FallbackPollSec)
	a.Settings.SyncOnReconnect = cfg.SyncOnReconnect
	a.Settings.AutoConnect = cfg.AutoConnect
	a.Settings.MinimizeToTray = cfg.MinimizeToTray
}

func (a *App) settingsPage(c *ui.Context) {
	t := c.Theme()
	cfgPath := a.snap.ConfigPath
	desc := "配置公网中继服务端 WebSocket 连接、保活与桌面常驻行为。"
	if cfgPath != "" {
		desc = fmt.Sprintf("配置文件：%s", cfgPath)
	}

	page(c, "连接与设置", desc, func() {
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(t.Space(4)).Children(func() {
				// Relay Connection card
				card(c, func() {
					section(c, "中继服务端连接", "客户端通过主动外连 WSS 穿透 NAT，鉴权采用 Authorization: Bearer 令牌。")

					ui.Row(c).FillWidth().Gap(t.Space(3)).Children(func() {
						ui.Column(c).Grow(2).Children(func() {
							ui.Field(c, "服务端 WebSocket 地址 (server_url)", func() {
								ui.TextInput(c, &a.Settings.ServerURL).FillWidth().Placeholder("wss://sync.yourdomain.com/ws")
							})
						})
						ui.Column(c).Grow(1).Children(func() {
							ui.Field(c, "客户端标识 (client_id)", func() {
								ui.TextInput(c, &a.Settings.ClientID).FillWidth().Placeholder("dev-win-01")
							})
						})
					})

					ui.Field(c, "连接鉴权令牌 (ws_token)", func() {
						ui.Row(c).FillWidth().Gap(t.Space(2)).Children(func() {
							inp := ui.TextInput(c, &a.Settings.WSToken).Grow(1).Placeholder("与服务端 auth.ws_token 保持一致")
							if !a.Settings.ShowToken {
								inp.Password()
							}
							btnLabel := "显示"
							if a.Settings.ShowToken {
								btnLabel = "隐藏"
							}
							ui.Button(c, btnLabel).OnClick(func() {
								a.Settings.ShowToken = !a.Settings.ShowToken
								a.refresh()
							})
						})
					})

					ui.Row(c).FillWidth().Gap(t.Space(3)).Children(func() {
						ui.Column(c).Grow(1).Children(func() {
							ui.Field(c, "兜底低频轮询间隔（秒，0 表示关闭）", func() {
								ui.TextInput(c, &a.Settings.FallbackPollSec).FillWidth().Placeholder("600")
							})
						})
						ui.Column(c).Grow(1).Children(func() {
							ui.Field(c, "日志级别", func() {
								ui.Select(c, &a.Settings.LogLevel, []string{"debug", "info", "warn", "error"}).FillWidth()
							})
						})
					})

					ui.Checkbox(c, &a.Settings.SyncOnReconnect, "断线重连成功后自动执行一次本地安全同步检查")
				})

				// Desktop Behavior card
				card(c, func() {
					section(c, "桌面端与常驻行为", "配合系统托盘与单实例锁，适合长期在后台无感同步。")

					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space(6)).Children(func() {
						ui.Checkbox(c, &a.Settings.AutoConnect, "启动时自动连接中继服务端")
						ui.Checkbox(c, &a.Settings.MinimizeToTray, "点击关闭窗口时最小化到系统托盘")
					})

					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space(3)).Children(func() {
						sw := ui.Switch(c, &a.Settings.OpenAtLogin)
						if sw.Changed() {
							a.toggleOpenAtLogin(a.Settings.OpenAtLogin)
						}
						ui.Text(c, "开机自动启动（登录系统时在托盘静默运行）")
					})
				})

				// Actions row
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space(2)).Children(func() {
					ui.PrimaryButton(c, "保存并应用配置").OnClick(func() {
						a.saveSettingsForm()
					})
					if a.snap.Running {
						ui.Button(c, "重新连接").OnClick(func() {
							a.saveSettingsForm()
						})
					} else {
						ui.Button(c, "保存并连接").OnClick(func() {
							a.saveAndConnect()
						})
					}
					ui.Spacer(c)
					ui.Button(c, "打开配置目录").Disabled(cfgPath == "").OnClick(func() {
						if cfgPath != "" && a.OpenPath != nil {
							if err := a.OpenPath(filepath.Dir(cfgPath)); err != nil {
								a.toast("打开配置目录失败", err.Error(), "error")
								a.refresh()
							}
						}
					})
				})
			})
		})
	})
}

func (a *App) buildConfigFromSettings() (agent.Config, bool) {
	pollSec := 0
	if raw := strings.TrimSpace(a.Settings.FallbackPollSec); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			a.Notify(Warning, "轮询间隔无效", "兜底轮询间隔必须为非负整数（0 表示关闭）。")
			return agent.Config{}, false
		}
		pollSec = v
	}

	cfg := a.snap.Config.Clone()
	cfg.ClientID = strings.TrimSpace(a.Settings.ClientID)
	cfg.ServerURL = strings.TrimSpace(a.Settings.ServerURL)
	cfg.WSToken = strings.TrimSpace(a.Settings.WSToken)
	cfg.LogLevel = strings.TrimSpace(a.Settings.LogLevel)
	cfg.FallbackPollSec = pollSec
	cfg.SyncOnReconnect = a.Settings.SyncOnReconnect
	cfg.AutoConnect = a.Settings.AutoConnect
	cfg.MinimizeToTray = a.Settings.MinimizeToTray
	cfg.ApplyDefaults()
	return cfg, true
}

func (a *App) saveSettingsForm() {
	cfg, ok := a.buildConfigFromSettings()
	if !ok {
		return
	}
	a.applyConfig(cfg, "配置已保存", "新连接与同步参数已生效")
}

func (a *App) saveAndConnect() {
	cfg, ok := a.buildConfigFromSettings()
	if !ok {
		return
	}
	if cfg.ServerURL == "" {
		a.Notify(Warning, "缺少服务端地址", "请先填写中继服务端 WebSocket 地址（例如 wss://sync.yourdomain.com/ws）。")
		return
	}
	if a.svc == nil {
		a.snap.Config = cfg
		a.toast("配置已保存", cfg.ServerURL, "")
		a.refresh()
		return
	}
	go func() {
		err := a.svc.ApplyConfig(cfg, true)
		if err == nil {
			a.svc.Start()
		}
		a.post(func() {
			a.syncFromService()
			if err != nil {
				a.toast("保存配置失败", err.Error(), "error")
			} else {
				a.toast("配置已保存并开始连接", cfg.ServerURL, "")
			}
			if a.OnTrayRefresh != nil {
				a.OnTrayRefresh()
			}
			a.refresh()
		})
	}()
}

func (a *App) toggleOpenAtLogin(enabled bool) {
	if a.SetOpenAtLogin == nil {
		return
	}
	if err := a.SetOpenAtLogin(enabled); err != nil {
		a.Settings.OpenAtLogin = !enabled
		log.Warn("设置开机自启失败: %v", err)
		a.toast("设置开机自启失败", err.Error(), "error")
		a.refresh()
		return
	}
	stateText := "已关闭开机自启"
	if enabled {
		stateText = "已开启开机自启"
	}
	a.toast(stateText, "", "")
	a.refresh()
}

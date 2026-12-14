// Command git-sync-hub is the native MyGo desktop client for Git-Sync-Relay:
// single-window native UI (no WebView, no cgo), system tray resident mode,
// single-instance lock, open-at-login support, and shared safe Git DAG agent.
package main

import (
	_ "embed"
	"flag"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"git-sync-hub/internal/agent"
	"git-sync-hub/internal/applog"
	"git-sync-hub/internal/view"
)

//go:embed resources/icon.png
var appIcon []byte

// buildTime is injected via MYGO_LDFLAGS=-X main.buildTime=... during packaging.
var buildTime string

func main() {
	configFlag := flag.String("config", "", "optional path to agent.yaml (defaults to user data dir)")
	flag.Parse()

	// Single-instance lock: a second launch focuses the running window instead.
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}

	logDir := applog.DirName
	if dir, err := mygo.App.Path(mygo.PathLogs); err == nil && dir != "" {
		logDir = dir
	}
	if err := applog.Init(logDir); err != nil {
		log.Printf("open log dir %s: %v", logDir, err)
	}
	defer applog.Close()
	applog.New("app").Info("Git-Sync-Hub desktop client started")

	var (
		mu       sync.Mutex
		win      *mygo.Window
		tray     *mygo.Tray
		svc      *agent.Service
		appView  *view.App
		quitting atomic.Bool

		trayStatusItem  *mygo.MenuItem
		trayPauseItem   *mygo.MenuItem
		trayConnectItem *mygo.MenuItem
	)

	showWindow := func() {
		mu.Lock()
		w := win
		mu.Unlock()
		if w != nil {
			w.Show()
		}
	}

	updateTray := func() {
		mu.Lock()
		tr := tray
		s := svc
		stItem := trayStatusItem
		pItem := trayPauseItem
		connItem := trayConnectItem
		mu.Unlock()
		if tr == nil || s == nil {
			return
		}
		snap := s.Snapshot()
		statusLabel := "未连接"
		switch snap.Conn.State {
		case agent.ConnConnected:
			statusLabel = "已连接"
		case agent.ConnConnecting:
			statusLabel = "连接中..."
		case agent.ConnReconnecting:
			statusLabel = fmt.Sprintf("重连中 (#%d)", snap.Conn.Attempts)
		}
		if snap.Paused {
			statusLabel += " · 已暂停"
		}
		tip := fmt.Sprintf("Git-Sync-Hub · %s (%d 个仓库)", statusLabel, len(snap.Repos))
		tr.SetToolTip(tip)
		if stItem != nil {
			stItem.SetLabel(fmt.Sprintf("状态：%s（%d 个仓库）", statusLabel, len(snap.Repos)))
		}
		if pItem != nil {
			if snap.Paused {
				pItem.SetLabel("恢复全部同步")
			} else {
				pItem.SetLabel("暂停全部同步")
			}
		}
		if connItem != nil {
			if snap.Running {
				connItem.SetLabel("断开中继连接")
			} else {
				connItem.SetLabel("连接中继服务端")
			}
		}
	}

	mygo.App.OnSecondInstance(func(_ []string, _ string) {
		showWindow()
	})

	// Keep the process alive in the system tray when the window is hidden.
	mygo.App.OnWindowAllClosed(func() {
		mu.Lock()
		hasTray := tray != nil
		mu.Unlock()
		if !hasTray || quitting.Load() {
			mygo.App.Quit()
		}
	})

	mygo.App.OnBeforeQuit(func(_ *mygo.QuitEvent) {
		quitting.Store(true)
		mu.Lock()
		av := appView
		s := svc
		tr := tray
		tray = nil
		mu.Unlock()

		if av != nil {
			av.Shutdown()
		}
		if s != nil {
			s.Stop()
		}
		if tr != nil {
			tr.Destroy()
		}
		applog.New("app").Info("Git-Sync-Hub stopped")
	})

	mygo.App.WhenReady(func() {
		cfgPath := *configFlag
		if cfgPath == "" {
			if userDataDir, err := mygo.App.Path(mygo.PathUserData); err == nil && userDataDir != "" {
				cfgPath = filepath.Join(userDataDir, "agent.yaml")
			} else {
				cfgPath = "agent.yaml"
			}
		}

		cfg, existed, err := agent.LoadOrDefault(cfgPath)
		if err != nil {
			applog.New("app").Error("读取配置失败 (%s): %v", cfgPath, err)
		} else if !existed {
			// Fresh desktop install: do not auto-connect to placeholder URL until configured.
			cfg.ServerURL = ""
			cfg.AutoConnect = false
			if saveErr := agent.SaveConfig(cfgPath, cfg); saveErr != nil {
				applog.New("app").Warn("初始化默认配置失败: %v", saveErr)
			}
		}

		slogLogger := applog.NewSlogLogger("agent", applog.ParseSlogLevel(cfg.LogLevel))
		service := agent.NewService(cfg, cfgPath, slogLogger)
		av := view.New(service)
		av.BuildTime = buildTime
		av.OnTrayRefresh = updateTray

		service.SetOnChange(func() {
			av.NotifyServiceChanged()
		})

		w := mygo.NewWindow(mygo.WindowOptions{
			Title:     "Git-Sync-Hub",
			Width:     1080,
			Height:    720,
			MinWidth:  960,
			MinHeight: 640,
			StateKey:  "main",
			Content:   ui.View(av.View),
		})
		if err := w.SetIcon(appIcon); err != nil {
			log.Printf("set window icon: %v", err)
		}
		av.AttachWindow(w)
		mygo.App.SetMenu(nil)

		// Setup system tray with live connection status and quick actions.
		stItem := &mygo.MenuItem{
			ID:       "status",
			Label:    "状态：未连接",
			Disabled: true,
		}
		pauseItem := &mygo.MenuItem{
			ID:    "toggle-pause",
			Label: "暂停全部同步",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				nextPaused := !service.IsPaused()
				go func() {
					service.SetPaused(nextPaused)
					updateTray()
				}()
			},
		}
		connItem := &mygo.MenuItem{
			ID:    "toggle-conn",
			Label: "连接中继服务端",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				if service.Snapshot().Running {
					go func() {
						service.StopRelay()
						updateTray()
					}()
				} else if service.Config().ServerURL != "" {
					service.Start()
					updateTray()
				} else {
					showWindow()
					w.Update(func() {
						av.Show(view.PageSettings)
					})
				}
			},
		}
		trayMenu := mygo.NewMenu([]*mygo.MenuItem{
			stItem,
			mygo.Separator(),
			{
				ID:    "open",
				Label: "打开主窗口",
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					showWindow()
				},
			},
			{
				ID:    "sync-all",
				Label: "立即同步全部仓库",
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					service.SyncAll()
				},
			},
			pauseItem,
			connItem,
			mygo.Separator(),
			{
				ID:    "quit",
				Label: "退出 Git-Sync-Hub",
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					quitting.Store(true)
					mygo.App.Quit()
				},
			},
		})

		tr, trayErr := mygo.NewTray(mygo.TrayOptions{
			ID:      "git-sync-hub-tray",
			Icon:    appIcon,
			ToolTip: "Git-Sync-Hub",
			Menu:    trayMenu,
		})
		if trayErr != nil {
			applog.New("app").Warn("创建系统托盘失败（窗口关闭将直接退出）: %v", trayErr)
		} else {
			tr.OnClick(func() {
				showWindow()
			})
		}

		mu.Lock()
		win = w
		tray = tr
		svc = service
		appView = av
		trayStatusItem = stItem
		trayPauseItem = pauseItem
		trayConnectItem = connItem
		mu.Unlock()

		// Close button minimizes to tray when enabled and tray is active.
		// When the OS ends the session, MyGo closes the window regardless of PreventDefault.
		w.OnClose(func(e *mygo.CloseEvent) {
			if quitting.Load() {
				return
			}
			mu.Lock()
			hasTray := tray != nil
			mu.Unlock()
			if hasTray && service.Config().MinimizeToTray {
				e.PreventDefault()
				w.Hide()
			}
		})

		// If launched silently at OS login with tray enabled, stay hidden in tray.
		if mygo.App.WasOpenedAtLogin() && tr != nil && cfg.MinimizeToTray {
			w.Hide()
		}

		av.Show(view.PageRepos)
		service.StartAutoPush()
		if cfg.AutoConnect && cfg.ServerURL != "" {
			service.Start()
		}
		updateTray()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

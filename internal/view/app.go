// Package view builds the Git-Sync-Hub desktop window using MyGo native UI
// (no WebView, no cgo). It is the ONLY package that imports github.com/egoist/mygo/ui.
package view

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"git-sync-hub/internal/agent"
	"git-sync-hub/internal/applog"
)

var log = applog.New("view")

// Page identifies the active content screen.
type Page int

const (
	PageRepos Page = iota
	PageSettings
	PageLogs
)

// Kind describes a modal message dialog severity.
type Kind int

const (
	Info Kind = iota
	Warning
	Error
)

// App holds the desktop window state across frames.
type App struct {
	Page     Page
	navIndex int

	Win *mygo.Window

	// Desktop hooks (replaceable in headless tests).
	Notify         func(kind Kind, title, message string)
	PickDir        func() string
	OpenPath       func(path string) error
	Version        func() string
	BuildTime      string
	GetOpenAtLogin func() bool
	SetOpenAtLogin func(enabled bool) error
	OnTrayRefresh  func()
	Post           func(fn func())

	Repos    ReposPage
	Settings SettingsPage
	Logs     LogsPage

	svc *agent.Service

	// Latest immutable snapshot synced onto the UI thread.
	snap agent.ServiceSnapshot

	// Toast queue drained inside View(c) so background goroutines never touch Context.
	pendingToasts []ui.Toast

	onLogsPage   atomic.Bool
	shuttingDown atomic.Bool
	unsubLog     func()
	lastPickMu   sync.Mutex
	lastPickDir  string
}

// New creates a desktop App bound to svc (svc may be nil in isolated UI tests).
func New(svc *agent.Service) *App {
	a := &App{
		svc: svc,
		Version: func() string {
			if v := mygo.App.Version(); v != "" {
				return v
			}
			return "dev"
		},
		OpenPath: func(path string) error {
			return mygo.Shell.OpenPath(path)
		},
		GetOpenAtLogin: func() bool {
			return mygo.App.OpenAtLogin()
		},
		SetOpenAtLogin: func(enabled bool) error {
			return mygo.App.SetOpenAtLogin(enabled)
		},
	}
	a.Notify = func(kind Kind, title, message string) {
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{
			Parent:  a.Win,
			Type:    messageType(kind),
			Title:   title,
			Message: message,
		})
	}
	a.PickDir = a.pickDir

	a.initReposPage()
	a.Logs.list = &ui.ListState{
		FollowEnd: true,
		Key: func(i int) any {
			if i >= 0 && i < len(a.Logs.Entries) {
				return a.Logs.Entries[i].ID
			}
			return i
		},
	}

	if svc != nil {
		a.syncFromService()
		a.loadSettingsForm(a.snap.Config)
	} else {
		cfg := agent.DefaultConfig()
		a.snap = agent.ServiceSnapshot{
			Config: cfg,
			Conn: agent.ConnSnapshot{
				State:     agent.ConnDisconnected,
				ServerURL: cfg.ServerURL,
			},
		}
		a.loadSettingsForm(cfg)
	}
	return a
}

// AttachWindow connects the native window and subscribes to live log and service updates.
func (a *App) AttachWindow(win *mygo.Window) {
	a.Win = win
	if a.unsubLog != nil {
		a.unsubLog()
		a.unsubLog = nil
	}
	if win != nil {
		a.unsubLog = applog.Subscribe(func() {
			if a.shuttingDown.Load() {
				return
			}
			if a.onLogsPage.Load() {
				win.Invalidate()
			}
		})
	}
	if a.GetOpenAtLogin != nil {
		a.Settings.OpenAtLogin = a.GetOpenAtLogin()
	}
}

// NotifyServiceChanged schedules a UI-thread refresh when the background
// agent.Service changes connection state or finishes a repository sync.
func (a *App) NotifyServiceChanged() {
	a.post(func() {
		a.syncFromService()
		if a.OnTrayRefresh != nil {
			a.OnTrayRefresh()
		}
		a.refresh()
	})
}

// Show switches the active page and updates page-specific state.
func (a *App) Show(p Page) {
	a.Page = p
	a.navIndex = int(p)
	a.onLogsPage.Store(p == PageLogs)
	switch p {
	case PageRepos:
		a.syncFromService()
	case PageSettings:
		a.syncFromService()
		a.loadSettingsForm(a.snap.Config)
		if a.GetOpenAtLogin != nil {
			a.Settings.OpenAtLogin = a.GetOpenAtLogin()
		}
	case PageLogs:
		a.Logs.Entries = applog.Entries()
		a.Logs.Text = applog.Text()
	}
}

// Shutdown marks the UI as shutting down and unsubscribes from live log events.
func (a *App) Shutdown() {
	a.shuttingDown.Store(true)
	if a.unsubLog != nil {
		a.unsubLog()
		a.unsubLog = nil
	}
}

func (a *App) syncFromService() {
	if a.svc == nil {
		return
	}
	a.snap = a.svc.Snapshot()
	if a.Repos.Selected >= len(a.snap.Repos) {
		a.Repos.Selected = len(a.snap.Repos) - 1
	}
}

func (a *App) toast(title, desc, kind string) {
	a.pendingToasts = append(a.pendingToasts, ui.Toast{
		Title:       title,
		Description: desc,
		Type:        kind,
	})
}

func (a *App) post(fn func()) {
	if a.shuttingDown.Load() {
		return
	}
	if a.Win != nil {
		a.Win.Update(fn)
		return
	}
	if a.Post != nil {
		a.Post(fn)
		return
	}
	fn()
}

func (a *App) refresh() {
	if a.Win != nil {
		a.Win.Invalidate()
	}
}

func (a *App) pickDir() string {
	a.lastPickMu.Lock()
	def := a.lastPickDir
	a.lastPickMu.Unlock()

	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:      a.Win,
		Title:       "选择本地 Git 仓库目录",
		DefaultPath: def,
		Directory:   true,
	})
	if err != nil || len(paths) == 0 {
		return ""
	}
	a.lastPickMu.Lock()
	a.lastPickDir = filepath.Dir(paths[0])
	a.lastPickMu.Unlock()
	return paths[0]
}

// Brand mark matching resources/icon.png.
var (
	brand    = ui.Hex("#4F46E5")
	brandInk = ui.Hex("#FFFFFF")
	logoSVG  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="6" r="3"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M6 9v6"/><path d="M18 9a9 9 0 0 1-9 9"/></svg>`))
)

// View renders the entire desktop window: header bar + active page + overlays.
func (a *App) View(c *ui.Context) {
	if len(a.pendingToasts) > 0 {
		for _, toast := range a.pendingToasts {
			c.AddToast(toast)
		}
		a.pendingToasts = nil
	}

	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		a.header(c)
		ui.Divider(c)
		ui.Box(c).Grow(1).FillWidth().Children(func() {
			switch a.Page {
			case PageRepos:
				a.reposPage(c)
			case PageSettings:
				a.settingsPage(c)
			case PageLogs:
				a.logsPage(c)
			}
		})
	})

	// Modal overlays rendered at the root of the frame.
	a.repoEditModal(c)
	a.repoDeleteAlert(c)
}

func (a *App) header(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space(3)).
		Padding(t.Space(2), t.Space(4)).
		Background(t.Surface).
		Children(func() {
			ui.Box(c).Size(t.Space(8), t.Space(8)).Radius(t.Space(2)).
				Background(brand).AlignItems(ui.Center).Justify(ui.Center).
				Children(func() {
					ui.Icon(c, logoSVG).FontSize(t.Space(5)).TextColor(brandInk)
				})
			ui.Text(c, "Git-Sync-Hub").Bold()

			seg := ui.Segmented(c, &a.navIndex, "仓库管理", "连接与设置", "运行日志").Label("页面导航")
			if seg.Changed() {
				a.Show(Page(a.navIndex))
			}

			ui.Spacer(c)

			if a.snap.Paused {
				ui.Badge(c, "已暂停").Background(t.Warning).TextColor(t.Text)
			}

			// Live relay connection status pill.
			label, bg, fg := connStatusStyle(t, a.snap.Conn)
			ui.Badge(c, label).Background(bg).TextColor(fg)

			if a.snap.Paused {
				ui.PrimaryButton(c, "恢复同步").OnClick(func() {
					a.toggleGlobalPause(false)
				})
			} else {
				ui.Button(c, "暂停同步").OnClick(func() {
					a.toggleGlobalPause(true)
				})
			}

			if a.snap.Running {
				ui.Button(c, "断开").OnClick(func() {
					a.disconnectService()
				})
			} else {
				ui.PrimaryButton(c, "连接中继").OnClick(func() {
					a.connectService()
				})
			}

			ui.Button(c, "关于").OnClick(func() {
				a.about()
			})
			ui.Text(c, a.versionLabel()).TextColor(t.TextMuted)
		})
}

func (a *App) connectService() {
	if a.svc == nil {
		a.toast("无法连接", "未挂载 Agent 服务", "error")
		a.refresh()
		return
	}
	cfg := a.svc.Config()
	if cfg.ServerURL == "" {
		a.toast("请先配置中继地址", "请在「连接与设置」中填写服务端 WebSocket URL", "warning")
		a.Show(PageSettings)
		a.refresh()
		return
	}
	a.svc.Start()
	a.syncFromService()
	a.toast("正在连接中继", cfg.ServerURL, "")
	if a.OnTrayRefresh != nil {
		a.OnTrayRefresh()
	}
	a.refresh()
}

func (a *App) disconnectService() {
	if a.svc == nil {
		return
	}
	go func() {
		a.svc.StopRelay()
		a.post(func() {
			a.syncFromService()
			a.toast("已断开中继连接", "远端实时拉取通知已停止", "")
			if a.OnTrayRefresh != nil {
				a.OnTrayRefresh()
			}
			a.refresh()
		})
	}()
}

func (a *App) toggleGlobalPause(paused bool) {
	if a.svc == nil {
		a.snap.Paused = paused
		if paused {
			a.toast("已暂停全部同步", "自动拉取与自动推送均已暂停", "")
		} else {
			a.toast("已恢复全部同步", "自动拉取与自动推送已恢复", "")
		}
		a.refresh()
		return
	}
	go func() {
		a.svc.SetPaused(paused)
		a.post(func() {
			a.syncFromService()
			if paused {
				a.toast("已暂停全部同步", "自动拉取与自动推送均已暂停", "")
			} else {
				a.toast("已恢复全部同步", "自动拉取与自动推送已恢复", "")
			}
			if a.OnTrayRefresh != nil {
				a.OnTrayRefresh()
			}
			a.refresh()
		})
	}()
}

func (a *App) versionLabel() string {
	v := a.Version()
	if v == "" || (v[0] < '0' || v[0] > '9') {
		return v
	}
	return "v" + v
}

func (a *App) about() {
	a.Notify(Info, "关于 Git-Sync-Hub",
		fmt.Sprintf("Git-Sync-Hub 桌面同步客户端 (SPEC v1.0)\n版本: %s\n构建时间: %s\n\n采用「服务端时间戳 + 客户端 Git DAG 仲裁」双层安全拉取协议，绝不执行 reset --hard 或破坏性操作。",
			a.Version(), a.localBuildTime()))
}

func (a *App) localBuildTime() string {
	if a.BuildTime == "" || a.BuildTime == "-" {
		return "-"
	}
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339} {
		if utc, err := time.ParseInLocation(layout, a.BuildTime, time.UTC); err == nil {
			return utc.Local().Format("2006-01-02 15:04:05")
		}
	}
	return a.BuildTime
}

func connStatusStyle(t *ui.Theme, snap agent.ConnSnapshot) (label string, bg, fg ui.Color) {
	switch snap.State {
	case agent.ConnConnected:
		return "已连接", t.Success, t.AccentText
	case agent.ConnConnecting:
		return "连接中...", t.Warning, t.Text
	case agent.ConnReconnecting:
		return fmt.Sprintf("重连中 (#%d)", snap.Attempts), t.Warning, t.Text
	default:
		return "未连接", t.SurfacePressed, t.TextMuted
	}
}

func messageType(kind Kind) mygo.MessageType {
	switch kind {
	case Warning:
		return mygo.MessageWarning
	case Error:
		return mygo.MessageError
	default:
		return mygo.MessageInfo
	}
}

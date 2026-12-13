package view

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"git-sync-hub/internal/applog"
)

// LogsPage renders a live, bounded ring-buffer view of agent logs backed by
// ui.List with FollowEnd, matching afile-tidying's live log screen.
type LogsPage struct {
	Entries []applog.Entry
	Text    string

	list *ui.ListState
}

func (a *App) logsPage(c *ui.Context) {
	t := c.Theme()
	services := c.Services()
	a.Logs.Entries = applog.Entries()
	a.Logs.Text = applog.Text()

	logDir := applog.Dir()
	desc := "日志按天滚动，保留 30 天"
	if logDir != "" {
		desc = fmt.Sprintf("日志目录：%s（按天滚动，保留 30 天）", logDir)
	}

	page(c, "运行日志", desc, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space(2)).Children(func() {
			ui.Textf(c, "共 %d / %d 条", len(a.Logs.Entries), applog.DefaultMaxLines).TextColor(t.TextMuted)
			ui.Spacer(c)
			if !a.Logs.list.AtEnd() && len(a.Logs.Entries) > 0 {
				ui.Button(c, "跳到最新").OnClick(func() {
					a.Logs.list.ScrollToEnd()
				})
			}
			ui.Button(c, "复制日志").Disabled(len(a.Logs.Entries) == 0).OnClick(func() {
				services.WriteClipboard(applog.Text())
				a.toast("已复制日志", fmt.Sprintf("已复制 %d 条日志", len(a.Logs.Entries)), "")
				a.refresh()
			})
			ui.Button(c, "清空显示").Disabled(len(a.Logs.Entries) == 0).OnClick(func() {
				applog.Clear()
				a.Logs.Entries = nil
				a.Logs.Text = ""
				a.refresh()
			})
			ui.Button(c, "打开日志目录").Disabled(logDir == "").OnClick(func() {
				if logDir == "" || a.OpenPath == nil {
					return
				}
				if err := a.OpenPath(logDir); err != nil {
					a.toast("打开日志目录失败", err.Error(), "error")
					a.refresh()
				}
			})
		})

		entries := a.Logs.Entries
		ui.Column(c).Grow(1).FillWidth().
			Padding(t.Space(2)).
			Radius(t.Radius*2).
			Background(t.Surface).
			Border(1, t.Border).
			Children(func() {
				ui.List(c, a.Logs.list, len(entries), func(i int) {
					e := entries[i]
					txt := ui.Text(c, e.Text).Padding(t.Space(1), t.Space(2))
					switch e.Level {
					case "ERROR":
						txt.TextColor(t.Danger)
					case "WARN":
						txt.TextColor(t.Warning)
					}
				}).Grow(1).Children(func() {
					if len(entries) == 0 {
						ui.Text(c, "暂无运行日志").TextColor(t.TextMuted).Padding(t.Space(4))
					}
				})
			})
	})
}

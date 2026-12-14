package view

import (
	"github.com/egoist/mygo/ui"

	"git-sync-hub/pkg/protocol"
)

// page lays out a screen with a title, explanatory subtitle, and body filling
// the remaining space.
func page(c *ui.Context, title, description string, body func()) {
	t := c.Theme()
	ui.Column(c).Fill().Padding(t.Space(5), t.Space(6)).Gap(t.Space(4)).Children(func() {
		ui.Column(c).Gap(t.Space(1)).Children(func() {
			ui.Text(c, title).FontSize(t.FontSize * 1.4).Bold()
			if description != "" {
				ui.Text(c, description).TextColor(t.TextMuted).MaxWidth(920)
			}
		})
		body()
	})
}

// card draws a bordered surface block for forms or detail strips.
func card(c *ui.Context, fn func()) {
	t := c.Theme()
	ui.Column(c).
		FillWidth().
		Gap(t.Space(3)).
		Padding(t.Space(4)).
		Radius(t.Radius*2).
		Background(t.Surface).
		Border(1, t.Border).
		Children(fn)
}

// section prints a bold sub-heading with optional muted description.
func section(c *ui.Context, title, text string) {
	t := c.Theme()
	ui.Column(c).Gap(t.Space(1)).Children(func() {
		ui.Text(c, title).Bold()
		if text != "" {
			ui.Text(c, text).TextColor(t.TextMuted)
		}
	})
}

// dirField draws a text input paired with a native folder picker button.
func (a *App) dirField(c *ui.Context, label string, path *string, placeholder string) {
	t := c.Theme()
	ui.Field(c, label, func() {
		ui.Row(c).Gap(t.Space(2)).FillWidth().Children(func() {
			ui.TextInput(c, path).Grow(1).MinWidth(140).Placeholder(placeholder)
			ui.Button(c, "选择目录").OnClick(func() {
				if picked := a.PickDir(); picked != "" {
					*path = picked
					a.refresh()
				}
			})
		})
	})
}

func repoStatusBadge(c *ui.Context, syncing, paused bool, status string) {
	t := c.Theme()
	if syncing {
		ui.Badge(c, "同步中").Background(t.Accent).TextColor(t.AccentText)
		return
	}
	if paused {
		ui.Badge(c, "已暂停").Background(t.SurfacePressed).TextColor(t.TextMuted)
		return
	}
	switch status {
	case protocol.StatusSynced:
		ui.Badge(c, "已同步").Background(t.Success).TextColor(t.AccentText)
	case protocol.StatusUpToDate:
		ui.Badge(c, "最新").Background(t.Success).TextColor(t.AccentText)
	case protocol.StatusSkipped:
		ui.Badge(c, "已跳过").Background(t.Warning).TextColor(t.Text)
	case protocol.StatusConflictAborted:
		ui.Badge(c, "冲突已回滚").Background(t.Danger).TextColor(t.AccentText)
	case protocol.StatusError:
		ui.Badge(c, "异常").Background(t.Danger).TextColor(t.AccentText)
	default:
		ui.Badge(c, "等待中").Background(t.SurfacePressed).TextColor(t.TextMuted)
	}
}

func shortHash(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	if h == "" {
		return "-"
	}
	return h
}

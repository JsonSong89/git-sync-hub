package view

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"git-sync-hub/internal/agent"
	"git-sync-hub/pkg/protocol"
)

// ReposPage holds state for the 仓库管理 screen, including the table,
// Add/Edit repository modal, and delete confirmation dialog.
type ReposPage struct {
	Selected int
	table    ui.ListState

	// Add / Edit modal state
	editOpen        bool
	editIndex       int // -1 for new repo
	formName        string
	formPath        string
	formBranch      string
	formRemote      string
	formMode        string
	formTimeout     string
	formPostCmd     string
	formPaused      bool
	formAutoPush    bool
	formDelayPreset string
	formDelaySec    string
	formCommitMsg   string
	inspectMsg      string

	// Delete confirmation
	confirmDelete bool
	deleteIndex   int
}

const delayPresetCustom = "自定义"

var autoPushDelayPresets = []struct {
	label string
	sec   int
}{
	{"30秒", 30},
	{"1分钟", 60},
	{"3分钟", 180},
	{"5分钟", 300},
	{"10分钟", 600},
	{"30分钟", 1800},
}

var autoPushDelayOptions = []string{"30秒", "1分钟", "3分钟", "5分钟", "10分钟", "30分钟", delayPresetCustom}

func presetToSec(label string) (int, bool) {
	for _, p := range autoPushDelayPresets {
		if p.label == label {
			return p.sec, true
		}
	}
	return 0, false
}

func secToPreset(secStr string) string {
	v, err := strconv.Atoi(strings.TrimSpace(secStr))
	if err != nil {
		return delayPresetCustom
	}
	for _, p := range autoPushDelayPresets {
		if p.sec == v {
			return p.label
		}
	}
	return delayPresetCustom
}

func formatDelaySec(sec int) string {
	if sec <= 0 {
		sec = agent.DefaultAutoPushDelaySec
	}
	if sec%3600 == 0 {
		return fmt.Sprintf("%d小时", sec/3600)
	}
	if sec%60 == 0 {
		return fmt.Sprintf("%d分钟", sec/60)
	}
	return fmt.Sprintf("%d秒", sec)
}

func (a *App) initReposPage() {
	a.Repos.Selected = -1
	a.Repos.editIndex = -1
	a.Repos.deleteIndex = -1
	a.Repos.table.Selected = &a.Repos.Selected
	a.Repos.table.KeepOffset = true
	a.Repos.table.Key = func(i int) any {
		if i >= 0 && i < len(a.snap.Repos) {
			r := a.snap.Repos[i]
			// Do not include the row index: when repos are reordered or edited
			// the key must follow the repo itself, or the list treats the
			// selected row as gone and writes Selected = -1 mid-frame.
			return fmt.Sprintf("%s:%s", r.Config.Path, r.Config.Branch)
		}
		return i
	}
}

func (a *App) openAddRepoModal() {
	a.Repos.editIndex = -1
	a.Repos.formName = ""
	a.Repos.formPath = ""
	a.Repos.formBranch = "main"
	a.Repos.formRemote = "origin"
	a.Repos.formMode = agent.MergeModeFFOnly
	a.Repos.formTimeout = "60"
	a.Repos.formPostCmd = ""
	a.Repos.formPaused = false
	a.Repos.formAutoPush = false
	a.Repos.formDelaySec = strconv.Itoa(agent.DefaultAutoPushDelaySec)
	a.Repos.formDelayPreset = secToPreset(a.Repos.formDelaySec)
	a.Repos.formCommitMsg = ""
	a.Repos.inspectMsg = ""
	a.Repos.editOpen = true
	a.refresh()
}

func (a *App) openEditRepoModal(idx int) {
	if idx < 0 || idx >= len(a.snap.Repos) {
		return
	}
	rc := a.snap.Repos[idx].Config
	a.Repos.editIndex = idx
	a.Repos.formName = rc.Name
	a.Repos.formPath = rc.Path
	a.Repos.formBranch = rc.Branch
	a.Repos.formRemote = rc.Remote
	a.Repos.formMode = rc.MergeMode
	if a.Repos.formMode == "" {
		a.Repos.formMode = agent.MergeModeFFOnly
	}
	timeout := rc.GitTimeoutSec
	if timeout <= 0 {
		timeout = 60
	}
	a.Repos.formTimeout = strconv.Itoa(timeout)
	a.Repos.formPostCmd = rc.PostSyncCmd
	a.Repos.formPaused = rc.Paused
	a.Repos.formAutoPush = rc.AutoPush
	delaySec := rc.AutoPushDelaySec
	if delaySec <= 0 {
		delaySec = agent.DefaultAutoPushDelaySec
	}
	a.Repos.formDelaySec = strconv.Itoa(delaySec)
	a.Repos.formDelayPreset = secToPreset(a.Repos.formDelaySec)
	a.Repos.formCommitMsg = rc.CommitMessage
	a.Repos.inspectMsg = ""
	a.Repos.editOpen = true
	a.refresh()
}

func (a *App) reposPage(c *ui.Context) {
	t := c.Theme()
	services := c.Services()
	repos := a.snap.Repos
	// The table build below may reset a.Repos.Selected to -1 when the chosen
	// row's key is no longer present (e.g. after editing a repo). Re-check
	// bounds at use time instead of trusting a value read before the table.
	selIndex := func() int {
		if idx := a.Repos.Selected; idx >= 0 && idx < len(repos) {
			return idx
		}
		return -1
	}

	var healthyCount, syncingCount, pausedCount, attentionCount int
	for _, r := range repos {
		if r.Syncing {
			syncingCount++
		} else if r.Config.Paused {
			pausedCount++
		} else if r.Status == protocol.StatusSynced || r.Status == protocol.StatusUpToDate {
			healthyCount++
		} else if r.Status == protocol.StatusError || r.Status == protocol.StatusConflictAborted || r.Status == protocol.StatusSkipped {
			attentionCount++
		}
	}

	desc := fmt.Sprintf("共 %d 个仓库 · 正常 %d · 同步中 %d · 需关注 %d", len(repos), healthyCount, syncingCount, attentionCount)
	if pausedCount > 0 {
		desc += fmt.Sprintf(" · 已暂停 %d", pausedCount)
	}
	if a.snap.Paused {
		desc += " · 全局同步已暂停"
	}
	if a.snap.Conn.LastError != "" && a.snap.Conn.State != agent.ConnConnected {
		desc += " · 最近连接异常：" + a.snap.Conn.LastError
	}

	page(c, "仓库管理", desc, func() {
		// Action toolbar
		hasSel := a.Repos.Selected >= 0 && a.Repos.Selected < len(repos)
		selPaused := hasSel && repos[a.Repos.Selected].Config.Paused
		pauseBtnLabel := "暂停所选"
		if selPaused {
			pauseBtnLabel = "恢复所选"
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space(2)).Children(func() {
			ui.PrimaryButton(c, "添加仓库").OnClick(func() {
				a.openAddRepoModal()
			})
			ui.Button(c, "立即同步全部").Disabled(len(repos) == 0).OnClick(func() {
				if a.svc != nil {
					a.svc.SyncAll()
					a.toast("已触发全部同步", fmt.Sprintf("正在安全检查 %d 个仓库", len(repos)), "")
					a.refresh()
				}
			})
			ui.Button(c, "同步所选").Disabled(!hasSel).OnClick(func() {
				if idx := selIndex(); a.svc != nil && idx >= 0 {
					a.svc.SyncRepo(idx)
					a.toast("已触发单仓同步", repos[idx].Config.DisplayName(), "")
					a.refresh()
				}
			})
			ui.Button(c, "立即提交推送").Disabled(!hasSel).OnClick(func() {
				if idx := selIndex(); a.svc != nil && idx >= 0 {
					a.svc.PushRepo(idx)
					a.toast("已触发提交推送", repos[idx].Config.DisplayName(), "")
					a.refresh()
				}
			})
			ui.Button(c, pauseBtnLabel).Disabled(!hasSel).OnClick(func() {
				if idx := selIndex(); idx >= 0 {
					a.toggleRepoPaused(idx, !selPaused)
				}
			})
			ui.Button(c, "编辑").Disabled(!hasSel).OnClick(func() {
				a.openEditRepoModal(a.Repos.Selected)
			})
			ui.Button(c, "打开目录").Disabled(!hasSel).OnClick(func() {
				if idx, open := selIndex(), a.OpenPath; idx >= 0 && open != nil {
					if err := open(repos[idx].Config.Path); err != nil {
						a.toast("打开目录失败", err.Error(), "error")
						a.refresh()
					}
				}
			})
			ui.Spacer(c)
			ui.Button(c, "移除").Disabled(!hasSel).OnClick(func() {
				if idx := selIndex(); idx >= 0 {
					a.Repos.deleteIndex = idx
					a.Repos.confirmDelete = true
					a.refresh()
				}
			})
		})

		// Main repo list surface
		ui.Column(c).Grow(1).FillWidth().
			Radius(t.Radius*2).
			Background(t.Surface).
			Border(1, t.Border).
			Children(func() {
				if len(repos) == 0 {
					ui.Column(c).Fill().AlignItems(ui.Center).Justify(ui.Center).Gap(t.Space(3)).Padding(t.Space(6)).Children(func() {
						ui.Text(c, "尚未配置任何本地 Git 仓库").FontSize(t.FontSize * 1.15).Bold()
						ui.Text(c, "添加本地仓库后，客户端会自动读取其 Remote URL 计算 RepoKey，并在收到服务端推送通知时执行安全快进拉取。").
							TextColor(t.TextMuted).MaxWidth(520)
						ui.PrimaryButton(c, "添加第一个仓库").OnClick(func() {
							a.openAddRepoModal()
						})
					})
					return
				}

				cols := []ui.TableColumn{
					{Title: "仓库", Width: 155, MinWidth: 100},
					{Title: "目标分支", Width: 95, MinWidth: 75},
					{Title: "自动推送", Width: 110, MinWidth: 85},
					{Title: "当前提交", Width: 85, MinWidth: 70},
					{Title: "状态", Width: 90, MinWidth: 75},
					{Title: "最近同步", Width: 85, MinWidth: 70},
					{Title: "说明", MinWidth: 170},
				}

				tbl := ui.Table(c, &a.Repos.table, cols, len(repos), func(row, col int) {
					r := repos[row]
					isPaused := r.Config.Paused || a.snap.Paused
					switch col {
					case 0:
						ui.Text(c, r.Config.DisplayName()).SingleLine().Bold()
					case 1:
						branchText := r.Config.Branch
						if r.CurrentBranch != "" && r.CurrentBranch != r.Config.Branch {
							branchText = fmt.Sprintf("%s (现:%s)", r.Config.Branch, r.CurrentBranch)
						}
						ui.Text(c, branchText).SingleLine()
					case 2:
						switch {
						case !r.Config.AutoPush:
							ui.Text(c, "关闭").SingleLine().TextColor(t.TextMuted)
						case isPaused:
							ui.Text(c, "已暂停").SingleLine().TextColor(t.TextMuted)
						case !r.NextPushAt.IsZero():
							ui.Textf(c, "待推 %s", r.NextPushAt.Format("15:04:05")).SingleLine().TextColor(t.Accent)
						default:
							ui.Textf(c, "开启 (%s)", formatDelaySec(r.Config.AutoPushDelaySec)).SingleLine()
						}
					case 3:
						ui.Text(c, shortHash(r.Hash)).SingleLine()
					case 4:
						repoStatusBadge(c, r.Syncing, isPaused, r.Status)
					case 5:
						ts := "-"
						if !r.LastSyncAt.IsZero() {
							ts = r.LastSyncAt.Format("15:04:05")
						}
						ui.Text(c, ts).SingleLine().TextColor(t.TextMuted)
					case 6:
						msg := r.Message
						if msg == "" {
							msg = "-"
						}
						ui.Text(c, msg).SingleLine().TextColor(t.TextMuted)
					}
				}).Grow(1)

				if tbl.Submitted() && a.Repos.Selected >= 0 && a.Repos.Selected < len(repos) {
					a.openEditRepoModal(a.Repos.Selected)
				}
			})

		// Selected repo detail footer
		if idx := selIndex(); idx >= 0 {
			sel := repos[idx]
			card(c, func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space(3)).Children(func() {
					ui.Column(c).Grow(1).Gap(t.Space(1)).Children(func() {
						ui.Textf(c, "本地路径：%s", sel.Config.Path).SingleLine()
						remoteLine := sel.NormalizedURL
						if remoteLine == "" {
							remoteLine = sel.RemoteURL
						}
						if remoteLine == "" {
							remoteLine = "(未检测到 Remote URL)"
						}
						ui.Textf(c, "远端 (%s)：%s  |  策略：%s  |  RepoKey：%s",
							sel.Config.Remote, remoteLine, sel.Config.MergeMode, emptyDash(sel.RepoKey)).
							SingleLine().TextColor(t.TextMuted)
						if sel.Config.AutoPush {
							pushLine := fmt.Sprintf("自动提交推送：开启（编辑停止 %s 后自动 commit & push）", formatDelaySec(sel.Config.AutoPushDelaySec))
							if sel.Config.Paused || a.snap.Paused {
								pushLine = fmt.Sprintf("自动提交推送：已暂停（设定延迟 %s）", formatDelaySec(sel.Config.AutoPushDelaySec))
							}
							if !sel.LastPushAt.IsZero() {
								pushLine += "  |  最近推送：" + sel.LastPushAt.Format("15:04:05")
							}
							ui.Text(c, pushLine).SingleLine().TextColor(t.TextMuted)
						}
						if sel.Config.PostSyncCmd != "" {
							ui.Textf(c, "同步后回调命令：%s", sel.Config.PostSyncCmd).
								SingleLine().TextColor(t.TextMuted)
						}
					})
					ui.Button(c, "复制 RepoKey").Disabled(sel.RepoKey == "").OnClick(func() {
						services.WriteClipboard(sel.RepoKey)
						a.toast("已复制 RepoKey", sel.RepoKey, "")
						a.refresh()
					})
				})
			})
		}
	})
}

func (a *App) repoEditModal(c *ui.Context) {
	t := c.Theme()
	ui.Modal(c, &a.Repos.editOpen, func() {
		title := "添加本地仓库"
		if a.Repos.editIndex >= 0 {
			title = "编辑本地仓库"
		}
		ui.Column(c).Width(580).Gap(t.Space(3)).Padding(t.Space(5)).Children(func() {
			ui.Text(c, title).FontSize(t.FontSize * 1.25).Bold()
			ui.Text(c, "客户端会自动执行 git remote get-url 计算 RepoKey，无需手动填写 URL 或 MD5。").
				TextColor(t.TextMuted)

			ui.Scroll(c).MaxHeight(420).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Gap(t.Space(3)).Children(func() {
					ui.Field(c, "显示名称（可选，留空自动取目录名）", func() {
						ui.TextInput(c, &a.Repos.formName).FillWidth().Placeholder("例如：bruno-docs")
					})

					a.dirField(c, "本地仓库路径", &a.Repos.formPath, "例如：D:\\workspace\\bruno-docs")

					ui.Row(c).FillWidth().Gap(t.Space(3)).Children(func() {
						ui.Column(c).Grow(1).Children(func() {
							ui.Field(c, "目标分支", func() {
								ui.TextInput(c, &a.Repos.formBranch).FillWidth().Placeholder("main")
							})
						})
						ui.Column(c).Grow(1).Children(func() {
							ui.Field(c, "远端名称 (Remote)", func() {
								ui.TextInput(c, &a.Repos.formRemote).FillWidth().Placeholder("origin")
							})
						})
					})

					ui.Row(c).FillWidth().Gap(t.Space(3)).Children(func() {
						ui.Column(c).Grow(1).Children(func() {
							ui.Field(c, "拉取合并策略", func() {
								ui.Select(c, &a.Repos.formMode, []string{agent.MergeModeFFOnly, agent.MergeModeAutoMerge}).FillWidth()
							})
						})
						ui.Column(c).Grow(1).Children(func() {
							ui.Field(c, "Git 超时 (秒)", func() {
								ui.TextInput(c, &a.Repos.formTimeout).FillWidth().Placeholder("60")
							})
						})
					})

					ui.Field(c, "同步后回调命令 post_sync_cmd（可选）", func() {
						ui.TextInput(c, &a.Repos.formPostCmd).FillWidth().Placeholder("仅在拉取同步成功时在仓库目录执行")
					})

					ui.Divider(c)

					ui.Column(c).FillWidth().Gap(t.Space(2)).Children(func() {
						ui.Text(c, "自动提交与推送（Auto Commit & Push）").Bold()
						ui.Checkbox(c, &a.Repos.formAutoPush, "开启自动提交并推送（仅监听文件变更，空闲零磁盘 IO）")
						ui.Checkbox(c, &a.Repos.formPaused, "暂停此仓库同步（暂不自动拉取和自动推送）")

						if a.Repos.formAutoPush {
							ui.Row(c).FillWidth().Gap(t.Space(3)).Children(func() {
								ui.Column(c).Grow(1).Children(func() {
									ui.Field(c, "编辑后静默延迟（预设）", func() {
										sel := ui.Select(c, &a.Repos.formDelayPreset, autoPushDelayOptions).FillWidth()
										if sel.Changed() {
											if sec, ok := presetToSec(a.Repos.formDelayPreset); ok {
												a.Repos.formDelaySec = strconv.Itoa(sec)
											}
										}
									})
								})
								ui.Column(c).Grow(1).Children(func() {
									ui.Field(c, "自定义延迟时间（秒，最小 5）", func() {
										inp := ui.TextInput(c, &a.Repos.formDelaySec).FillWidth().Placeholder("60")
										if inp.Changed() {
											a.Repos.formDelayPreset = secToPreset(a.Repos.formDelaySec)
										}
									})
								})
							})

							ui.Field(c, "自动提交信息（可选，支持 {time} 占位符）", func() {
								ui.TextInput(c, &a.Repos.formCommitMsg).FillWidth().Placeholder("留空默认：chore(auto-sync): YYYY-MM-DD HH:MM:SS")
							})
						}
					})

					if a.Repos.inspectMsg != "" {
						ui.Text(c, a.Repos.inspectMsg).TextColor(t.TextMuted).MaxWidth(520)
					}
				})
			})

			ui.Divider(c)
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space(2)).Children(func() {
				ui.Button(c, "检测 Git 信息").OnClick(func() {
					a.inspectRepoForm()
				})
				ui.Spacer(c)
				ui.Button(c, "取消").OnClick(func() {
					a.Repos.editOpen = false
					a.refresh()
				})
				ui.PrimaryButton(c, "保存").OnClick(func() {
					a.saveRepoForm()
				})
			})
		})
	})
}

func (a *App) inspectRepoForm() {
	path := strings.TrimSpace(a.Repos.formPath)
	if path == "" {
		a.Repos.inspectMsg = "请先选择本地仓库目录"
		a.refresh()
		return
	}
	rc := agent.RepoConfig{
		Path:   path,
		Branch: strings.TrimSpace(a.Repos.formBranch),
		Remote: strings.TrimSpace(a.Repos.formRemote),
	}
	rc.ApplyDefaults()

	runner := agent.NewGitRunner(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	info, err := runner.Inspect(ctx, rc)
	if err != nil {
		a.Repos.inspectMsg = "检测失败：" + err.Error()
		a.refresh()
		return
	}
	if a.Repos.formBranch == "" || a.Repos.formBranch == "main" {
		if info.CurrentBranch != "" && info.CurrentBranch != "HEAD" {
			a.Repos.formBranch = info.CurrentBranch
			// Recompute RepoKey for detected branch.
			rc.Branch = info.CurrentBranch
			if info2, err2 := runner.Inspect(ctx, rc); err2 == nil {
				info = info2
			}
		}
	}
	a.Repos.inspectMsg = fmt.Sprintf("检测成功 · 当前分支: %s · 远端: %s · RepoKey: %s",
		info.CurrentBranch, info.NormalizedURL, info.RepoKey)
	a.refresh()
}

func (a *App) saveRepoForm() {
	path := strings.TrimSpace(a.Repos.formPath)
	if path == "" {
		a.Notify(Warning, "缺少路径", "请先填写或选择本地 Git 仓库目录。")
		return
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		a.Notify(Warning, "目录无效", "所选路径不存在或不是文件夹：\n"+path)
		return
	}

	timeout := 60
	if raw := strings.TrimSpace(a.Repos.formTimeout); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			a.Notify(Warning, "超时无效", "Git 超时时间必须为正整数（秒）。")
			return
		}
		timeout = v
	}

	delaySec := 0
	if a.Repos.formAutoPush {
		delaySec = agent.DefaultAutoPushDelaySec
		if raw := strings.TrimSpace(a.Repos.formDelaySec); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < agent.MinAutoPushDelaySec {
				a.Notify(Warning, "延迟时间无效", fmt.Sprintf("自动推送延迟时间必须为不小于 %d 的整数（秒）。", agent.MinAutoPushDelaySec))
				return
			}
			delaySec = v
		}
	}

	rc := agent.RepoConfig{
		Name:             strings.TrimSpace(a.Repos.formName),
		Path:             path,
		Branch:           strings.TrimSpace(a.Repos.formBranch),
		Remote:           strings.TrimSpace(a.Repos.formRemote),
		MergeMode:        strings.TrimSpace(a.Repos.formMode),
		GitTimeoutSec:    timeout,
		PostSyncCmd:      strings.TrimSpace(a.Repos.formPostCmd),
		Paused:           a.Repos.formPaused,
		AutoPush:         a.Repos.formAutoPush,
		AutoPushDelaySec: delaySec,
		CommitMessage:    strings.TrimSpace(a.Repos.formCommitMsg),
	}
	rc.ApplyDefaults()

	cfg := a.snap.Config.Clone()
	if a.Repos.editIndex >= 0 && a.Repos.editIndex < len(cfg.Repos) {
		cfg.Repos[a.Repos.editIndex] = rc
	} else {
		cfg.Repos = append(cfg.Repos, rc)
		a.Repos.Selected = len(cfg.Repos) - 1
	}

	a.Repos.editOpen = false
	a.applyConfig(cfg, "仓库配置已保存", rc.DisplayName())
}

func (a *App) toggleRepoPaused(idx int, paused bool) {
	if idx < 0 || idx >= len(a.snap.Repos) {
		return
	}
	name := a.snap.Repos[idx].Config.DisplayName()
	if a.svc == nil {
		if idx < len(a.snap.Config.Repos) {
			a.snap.Config.Repos[idx].Paused = paused
		}
		a.snap.Repos[idx].Config.Paused = paused
		if paused {
			a.toast("已暂停仓库同步", name, "")
		} else {
			a.toast("已恢复仓库同步", name, "")
		}
		a.refresh()
		return
	}
	go func() {
		err := a.svc.SetRepoPaused(idx, paused)
		a.post(func() {
			a.syncFromService()
			if err != nil {
				log.Error("切换仓库启停失败: %v", err)
				a.toast("操作失败", err.Error(), "error")
			} else if paused {
				a.toast("已暂停仓库同步", name, "")
			} else {
				a.toast("已恢复仓库同步", name, "")
			}
			if a.OnTrayRefresh != nil {
				a.OnTrayRefresh()
			}
			a.refresh()
		})
	}()
}

func (a *App) repoDeleteAlert(c *ui.Context) {
	if !a.Repos.confirmDelete {
		return
	}
	name := "所选仓库"
	if a.Repos.deleteIndex >= 0 && a.Repos.deleteIndex < len(a.snap.Repos) {
		name = a.snap.Repos[a.Repos.deleteIndex].Config.DisplayName()
	}
	choice := ui.AlertDialog(c, &a.Repos.confirmDelete,
		"移除仓库监听？",
		fmt.Sprintf("确定将「%s」从同步列表移除吗？此操作仅修改配置，不会删除本地磁盘上的任何文件。", name),
		"取消", "移除")
	if choice == 1 {
		idx := a.Repos.deleteIndex
		cfg := a.snap.Config.Clone()
		if idx >= 0 && idx < len(cfg.Repos) {
			cfg.Repos = append(cfg.Repos[:idx], cfg.Repos[idx+1:]...)
			if a.Repos.Selected >= len(cfg.Repos) {
				a.Repos.Selected = len(cfg.Repos) - 1
			}
			a.applyConfig(cfg, "已移除仓库", name)
		}
	}
}

func (a *App) applyConfig(cfg agent.Config, toastTitle, toastDesc string) {
	if a.svc == nil {
		a.snap.Config = cfg
		a.toast(toastTitle, toastDesc, "")
		a.refresh()
		return
	}
	go func() {
		err := a.svc.ApplyConfig(cfg, true)
		a.post(func() {
			a.syncFromService()
			if err != nil {
				log.Error("保存配置失败: %v", err)
				a.toast("保存配置失败", err.Error(), "error")
			} else {
				a.toast(toastTitle, toastDesc, "")
			}
			if a.OnTrayRefresh != nil {
				a.OnTrayRefresh()
			}
			a.refresh()
		})
	}()
}

func emptyDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

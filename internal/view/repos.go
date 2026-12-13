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
	editOpen    bool
	editIndex   int // -1 for new repo
	formName    string
	formPath    string
	formBranch  string
	formRemote  string
	formMode    string
	formTimeout string
	formPostCmd string
	inspectMsg  string

	// Delete confirmation
	confirmDelete bool
	deleteIndex   int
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
			return fmt.Sprintf("%d:%s:%s", i, r.Config.Path, r.Config.Branch)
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
	a.Repos.inspectMsg = ""
	a.Repos.editOpen = true
	a.refresh()
}

func (a *App) reposPage(c *ui.Context) {
	t := c.Theme()
	services := c.Services()
	repos := a.snap.Repos

	var healthyCount, syncingCount, attentionCount int
	for _, r := range repos {
		if r.Syncing {
			syncingCount++
		} else if r.Status == protocol.StatusSynced || r.Status == protocol.StatusUpToDate {
			healthyCount++
		} else if r.Status == protocol.StatusError || r.Status == protocol.StatusConflictAborted || r.Status == protocol.StatusSkipped {
			attentionCount++
		}
	}

	desc := fmt.Sprintf("共 %d 个仓库 · 正常 %d · 同步中 %d · 需关注 %d", len(repos), healthyCount, syncingCount, attentionCount)
	if a.snap.Conn.LastError != "" && a.snap.Conn.State != agent.ConnConnected {
		desc += " · 最近连接异常：" + a.snap.Conn.LastError
	}

	page(c, "仓库管理", desc, func() {
		// Action toolbar
		hasSel := a.Repos.Selected >= 0 && a.Repos.Selected < len(repos)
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
				if a.svc != nil && hasSel {
					a.svc.SyncRepo(a.Repos.Selected)
					a.toast("已触发单仓同步", repos[a.Repos.Selected].Config.DisplayName(), "")
					a.refresh()
				}
			})
			ui.Button(c, "编辑").Disabled(!hasSel).OnClick(func() {
				a.openEditRepoModal(a.Repos.Selected)
			})
			ui.Button(c, "打开目录").Disabled(!hasSel).OnClick(func() {
				if hasSel && a.OpenPath != nil {
					if err := a.OpenPath(repos[a.Repos.Selected].Config.Path); err != nil {
						a.toast("打开目录失败", err.Error(), "error")
						a.refresh()
					}
				}
			})
			ui.Spacer(c)
			ui.Button(c, "移除").Disabled(!hasSel).OnClick(func() {
				if hasSel {
					a.Repos.deleteIndex = a.Repos.Selected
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
					{Title: "仓库", Width: 170, MinWidth: 110},
					{Title: "目标分支", Width: 110, MinWidth: 80},
					{Title: "合并策略", Width: 95, MinWidth: 80},
					{Title: "当前提交", Width: 90, MinWidth: 75},
					{Title: "状态", Width: 95, MinWidth: 80},
					{Title: "最近同步", Width: 90, MinWidth: 75},
					{Title: "说明", MinWidth: 180},
				}

				tbl := ui.Table(c, &a.Repos.table, cols, len(repos), func(row, col int) {
					r := repos[row]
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
						ui.Text(c, r.Config.MergeMode).SingleLine().TextColor(t.TextMuted)
					case 3:
						ui.Text(c, shortHash(r.Hash)).SingleLine()
					case 4:
						repoStatusBadge(c, r.Syncing, r.Status)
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
		if hasSel {
			sel := repos[a.Repos.Selected]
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
						ui.Textf(c, "远端 (%s)：%s  |  RepoKey：%s", sel.Config.Remote, remoteLine, emptyDash(sel.RepoKey)).
							SingleLine().TextColor(t.TextMuted)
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
		ui.Column(c).Width(560).Gap(t.Space(3)).Padding(t.Space(5)).Children(func() {
			ui.Text(c, title).FontSize(t.FontSize * 1.25).Bold()
			ui.Text(c, "客户端会自动执行 git remote get-url 计算 RepoKey，无需手动填写 URL 或 MD5。").
				TextColor(t.TextMuted)

			ui.Field(c, "显示名称（可选，留空自动取目录名）", func() {
				ui.TextInput(c, &a.Repos.formName).FillWidth().Placeholder("例如：docs-site")
			})

			a.dirField(c, "本地仓库路径", &a.Repos.formPath, "例如：D:\\workspace\\my-project")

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
					ui.Field(c, "合并策略", func() {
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
				ui.TextInput(c, &a.Repos.formPostCmd).FillWidth().Placeholder("仅在同步成功时在仓库目录执行，例如：npm run build")
			})

			if a.Repos.inspectMsg != "" {
				ui.Text(c, a.Repos.inspectMsg).TextColor(t.TextMuted).MaxWidth(520)
			}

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

	rc := agent.RepoConfig{
		Name:          strings.TrimSpace(a.Repos.formName),
		Path:          path,
		Branch:        strings.TrimSpace(a.Repos.formBranch),
		Remote:        strings.TrimSpace(a.Repos.formRemote),
		MergeMode:     strings.TrimSpace(a.Repos.formMode),
		GitTimeoutSec: timeout,
		PostSyncCmd:   strings.TrimSpace(a.Repos.formPostCmd),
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

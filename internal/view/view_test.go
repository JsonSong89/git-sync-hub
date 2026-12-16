package view

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"git-sync-hub/internal/agent"
	"git-sync-hub/internal/applog"
)

type recordedMsg struct {
	kind    Kind
	title   string
	message string
}

func newTestApp(t *testing.T) (*App, *[]recordedMsg) {
	t.Helper()
	a := New(nil)
	var msgs []recordedMsg
	a.Notify = func(kind Kind, title, text string) {
		msgs = append(msgs, recordedMsg{kind, title, text})
	}
	a.GetOpenAtLogin = func() bool { return false }
	a.SetOpenAtLogin = func(bool) error { return nil }
	a.OpenPath = func(string) error { return nil }
	return a, &msgs
}

func clickButton(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleButton, name)
	if !ok {
		t.Fatalf("no button named %q; texts=%q", name, tt.Texts())
	}
	b := info.Bounds
	tt.ClickAt(b.X+b.W/2, b.Y+b.H/2)
	tt.Frame()
}

func TestEveryPageRendersAndSettles(t *testing.T) {
	cases := []struct {
		page Page
		want string
	}{
		{PageRepos, "尚未配置任何本地 Git 仓库"},
		{PageSettings, "中继服务端连接"},
		{PageLogs, "运行日志"},
	}

	sizes := [][2]int{
		{1080, 720},
		{960, 640}, // minimum window size
	}

	for _, sz := range sizes {
		for _, tc := range cases {
			a, _ := newTestApp(t)
			a.Show(tc.page)
			tt := ui.NewTester(a.View, sz[0], sz[1])
			if !tt.HasText(tc.want) {
				t.Errorf("page %v at %dx%d missing %q; texts=%q", tc.page, sz[0], sz[1], tc.want, tt.Texts())
			}
			if tt.FramePending() {
				t.Errorf("page %v at %dx%d keeps asking for frames", tc.page, sz[0], sz[1])
			}
		}
	}
}

func TestAddRepoModalValidationAndSave(t *testing.T) {
	a, msgs := newTestApp(t)
	tt := ui.NewTester(a.View, 1080, 720)

	clickButton(t, tt, "添加仓库")
	if !a.Repos.editOpen {
		t.Fatalf("expected add repo modal to open")
	}
	if !tt.HasText("添加本地仓库") {
		t.Fatalf("modal title missing; texts=%q", tt.Texts())
	}

	// Saving with empty path warns user.
	clickButton(t, tt, "保存")
	if len(*msgs) != 1 || (*msgs)[0].kind != Warning || (*msgs)[0].title != "缺少路径" {
		t.Fatalf("expected missing path warning, got %+v", *msgs)
	}

	// Fill valid directory and save.
	repoDir := t.TempDir()
	a.Repos.formName = "demo-repo"
	a.Repos.formPath = repoDir
	a.Repos.formBranch = "main"
	a.Repos.formPostCmd = "echo done"
	tt.Frame()

	clickButton(t, tt, "保存")
	if a.Repos.editOpen {
		t.Fatalf("modal should close after valid save")
	}
	if len(a.snap.Config.Repos) != 1 {
		t.Fatalf("expected 1 repo in config, got %d", len(a.snap.Config.Repos))
	}
	got := a.snap.Config.Repos[0]
	if got.Name != "demo-repo" || got.Path != repoDir || got.PostSyncCmd != "echo done" {
		t.Fatalf("unexpected saved repo config: %+v", got)
	}
}

func TestReposPageSurvivesSelectedRowGoneMidFrame(t *testing.T) {
	a, _ := newTestApp(t)
	rc := agent.RepoConfig{Path: `C:\one`, Branch: "master"}
	a.snap.Config.Repos = []agent.RepoConfig{rc}
	a.snap.Repos = []agent.RepoStatus{{Config: rc}}
	a.Show(PageRepos)
	tt := ui.NewTester(a.View, 1080, 720)

	// Choose row 0 so the table remembers its key.
	a.Repos.Selected = 0
	tt.Frame()

	// Editing the repo changes its key; the table resets Selected to -1 while
	// building. Rendering must not index repos[-1] in the same frame.
	rc.Path = `C:\two`
	a.snap.Config.Repos = []agent.RepoConfig{rc}
	a.snap.Repos = []agent.RepoStatus{{Config: rc}}
	a.Repos.Selected = 0
	tt.Frame()
	if a.Repos.Selected != -1 {
		t.Fatalf("expected selection cleared after repo identity changed, got %d", a.Repos.Selected)
	}
}

func TestSettingsSaveAndOpenAtLogin(t *testing.T) {
	a, _ := newTestApp(t)
	var loginSet bool
	var loginVal bool
	a.SetOpenAtLogin = func(v bool) error {
		loginSet = true
		loginVal = v
		return nil
	}
	a.Show(PageSettings)
	a.Settings.ClientID = "win-dev-01"
	a.Settings.ServerURL = "wss://relay.example.com/ws"
	a.Settings.WSToken = "tok-123"
	a.Settings.FallbackPollSec = "300"

	tt := ui.NewTester(a.View, 1080, 720)
	clickButton(t, tt, "保存并应用配置")

	if a.snap.Config.ClientID != "win-dev-01" || a.snap.Config.FallbackPollSec != 300 {
		t.Fatalf("settings not applied: %+v", a.snap.Config)
	}

	a.toggleOpenAtLogin(true)
	if !loginSet || !loginVal {
		t.Fatalf("expected SetOpenAtLogin(true) called")
	}
}

func TestLogsPageCopyAndClear(t *testing.T) {
	applog.Clear()
	t.Cleanup(applog.Clear)

	applog.New("test").Info("sync completed for demo")
	a, _ := newTestApp(t)
	a.Show(PageLogs)

	tt := ui.NewTester(a.View, 1080, 720)
	if !tt.HasText("共 1 / 5000 条") {
		t.Fatalf("missing log count; texts=%q", tt.Texts())
	}

	clickButton(t, tt, "复制日志")
	if !strings.Contains(tt.Clipboard(), "sync completed for demo") {
		t.Fatalf("clipboard missing log text: %q", tt.Clipboard())
	}

	clickButton(t, tt, "清空显示")
	if len(applog.Entries()) != 0 {
		t.Fatalf("expected logs cleared")
	}
}

func TestAboutDialogAndInvalidDirWarning(t *testing.T) {
	a, msgs := newTestApp(t)
	a.BuildTime = "2026-12-13T09:00:00Z"
	tt := ui.NewTester(a.View, 1080, 720)
	clickButton(t, tt, "关于")

	if len(*msgs) != 1 || (*msgs)[0].title != "关于 Git-Sync-Hub" {
		t.Fatalf("unexpected about msg: %+v", *msgs)
	}

	// Non-directory path in modal warns properly.
	tmpFile := filepath.Join(t.TempDir(), "not-a-dir.txt")
	if err := os.WriteFile(tmpFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.openAddRepoModal()
	a.Repos.formPath = tmpFile
	tt.Frame()
	clickButton(t, tt, "保存")
	if len(*msgs) != 2 || (*msgs)[1].title != "目录无效" {
		t.Fatalf("expected invalid dir warning, got %+v", *msgs)
	}
}

func TestAutoPushFormValidationAndGlobalPause(t *testing.T) {
	a, msgs := newTestApp(t)
	tt := ui.NewTester(a.View, 1080, 720)

	// Toggle global pause from header button.
	clickButton(t, tt, "暂停同步")
	if !a.snap.Paused {
		t.Fatalf("expected global pause active after clicking 暂停同步")
	}
	if !tt.HasText("恢复同步") {
		t.Fatalf("expected 恢复同步 button when paused; texts=%q", tt.Texts())
	}
	clickButton(t, tt, "恢复同步")
	if a.snap.Paused {
		t.Fatalf("expected global pause cleared after clicking 恢复同步")
	}

	// Open add repo modal and validate invalid auto-push delay (< 5s).
	repoDir := t.TempDir()
	a.openAddRepoModal()
	a.Repos.formName = "bruno-docs"
	a.Repos.formPath = repoDir
	a.Repos.formAutoPush = true
	a.Repos.formDelaySec = "2"
	tt.Frame()

	clickButton(t, tt, "保存")
	if len(*msgs) != 1 || (*msgs)[0].title != "延迟时间无效" {
		t.Fatalf("expected invalid delay warning, got %+v", *msgs)
	}

	// Valid custom delay and commit message save cleanly.
	a.Repos.formDelaySec = "90"
	a.Repos.formCommitMsg = "docs(bruno): auto {time}"
	a.Repos.formPaused = true
	tt.Frame()

	clickButton(t, tt, "保存")
	if a.Repos.editOpen {
		t.Fatalf("modal should close after valid auto-push save")
	}
	if len(a.snap.Config.Repos) != 1 {
		t.Fatalf("expected 1 repo saved, got %d", len(a.snap.Config.Repos))
	}
	got := a.snap.Config.Repos[0]
	if !got.AutoPush || got.AutoPushDelaySec != 90 || !got.Paused || got.CommitMessage != "docs(bruno): auto {time}" {
		t.Fatalf("unexpected auto-push repo config: %+v", got)
	}
}

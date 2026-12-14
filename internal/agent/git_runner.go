package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"git-sync-hub/pkg/giturl"
	"git-sync-hub/pkg/protocol"
)

// RepoInfo captures the current Git metadata read from a local repository.
type RepoInfo struct {
	RemoteURL     string
	NormalizedURL string
	RepoKey       string
	CurrentBranch string
	Hash          string
	CommitTime    int64
}

// SyncResult is the outcome of one safe sync or auto-push pipeline execution.
type SyncResult struct {
	RepoKey        string
	CurrentBranch  string
	Hash           string
	CommitTime     int64
	Status         string
	Message        string
	PostSyncOutput string
	PostSyncErr    error
	Pushed         bool
}

// GitRunner executes safe, non-destructive Git operations via os/exec.
type GitRunner struct {
	logger *slog.Logger
}

// NewGitRunner returns a GitRunner using logger (or slog.Default when nil).
func NewGitRunner(logger *slog.Logger) *GitRunner {
	if logger == nil {
		logger = slog.Default()
	}
	return &GitRunner{logger: logger}
}

// Inspect reads the remote URL, computes RepoKey, and retrieves HEAD hash/branch/timestamp.
func (g *GitRunner) Inspect(ctx context.Context, cfg RepoConfig) (RepoInfo, error) {
	cfg.ApplyDefaults()
	timeout := time.Duration(cfg.GitTimeoutSec) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var info RepoInfo
	remoteURL, err := g.runGit(runCtx, cfg.Path, "remote", "get-url", cfg.Remote)
	if err != nil {
		return info, fmt.Errorf("git remote get-url %s: %w", cfg.Remote, err)
	}
	info.RemoteURL = strings.TrimSpace(remoteURL)
	info.NormalizedURL = giturl.Normalize(info.RemoteURL)
	info.RepoKey = giturl.RepoKey(info.RemoteURL, cfg.Branch)

	branch, err := g.runGit(runCtx, cfg.Path, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return info, fmt.Errorf("git rev-parse HEAD branch: %w", err)
	}
	info.CurrentBranch = strings.TrimSpace(branch)

	hash, err := g.runGit(runCtx, cfg.Path, "rev-parse", "HEAD")
	if err != nil {
		return info, fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	info.Hash = strings.TrimSpace(hash)

	ct, err := g.readCommitTime(runCtx, cfg.Path)
	if err != nil {
		return info, fmt.Errorf("git commit time: %w", err)
	}
	info.CommitTime = ct
	return info, nil
}

// Sync executes the SPEC v1.0 §4.2 safe DAG synchronization pipeline:
//   - Verify current branch matches configured target branch.
//   - Fetch target branch from remote (with timeout & GIT_TERMINAL_PROMPT=0).
//   - Compare HEAD vs <remote>/<branch>.
//   - Arbitrate via `git merge-base --is-ancestor` (never trusts timestamps).
//   - Prefer `git merge --ff-only`; optionally `git merge --no-edit` + `git merge --abort` on conflict.
//   - Never runs destructive commands (`reset --hard`, `clean -fd`, `checkout -f`).
//   - Optionally runs `post_sync_cmd` after a successful sync.
func (g *GitRunner) Sync(ctx context.Context, cfg RepoConfig, repoKey string) SyncResult {
	cfg.ApplyDefaults()
	res := SyncResult{RepoKey: repoKey}

	timeout := time.Duration(cfg.GitTimeoutSec) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Helper to snapshot current HEAD & commit_time best-effort.
	fillHead := func() {
		if h, err := g.runGit(runCtx, cfg.Path, "rev-parse", "HEAD"); err == nil {
			res.Hash = strings.TrimSpace(h)
		}
		if ct, err := g.readCommitTime(runCtx, cfg.Path); err == nil {
			res.CommitTime = ct
		}
	}

	// Step 2: Check current branch.
	curBranch, err := g.runGit(runCtx, cfg.Path, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("检查当前分支失败: %v", err)
		return res
	}
	curBranch = strings.TrimSpace(curBranch)
	res.CurrentBranch = curBranch
	fillHead()

	if curBranch != cfg.Branch {
		res.Status = protocol.StatusSkipped
		res.Message = fmt.Sprintf("当前分支为 %s，非目标分支 %s，已跳过", curBranch, cfg.Branch)
		return res
	}

	// Step 3: Fetch remote target branch.
	if _, err := g.runGit(runCtx, cfg.Path, "fetch", cfg.Remote, cfg.Branch); err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("git fetch %s %s 失败: %v", cfg.Remote, cfg.Branch, err)
		return res
	}

	// Step 4: Compare local HEAD vs remote tracking ref.
	remoteRef := cfg.Remote + "/" + cfg.Branch
	localHash, err := g.runGit(runCtx, cfg.Path, "rev-parse", "HEAD")
	if err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("读取本地 HEAD 失败: %v", err)
		return res
	}
	localHash = strings.TrimSpace(localHash)
	res.Hash = localHash

	remoteHash, err := g.runGit(runCtx, cfg.Path, "rev-parse", remoteRef)
	if err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("读取远端引用 %s 失败: %v", remoteRef, err)
		return res
	}
	remoteHash = strings.TrimSpace(remoteHash)

	if localHash == remoteHash {
		fillHead()
		res.Status = protocol.StatusUpToDate
		res.Message = "已是最新提交"
		return res
	}

	// Step 5: DAG Arbitration via merge-base --is-ancestor.
	behind, err := g.isAncestor(runCtx, cfg.Path, "HEAD", remoteRef)
	if err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("DAG 祖先检查失败: %v", err)
		return res
	}

	if behind {
		// Local is strictly behind remote -> safe fast-forward merge.
		if _, err := g.runGit(runCtx, cfg.Path, "merge", "--ff-only", remoteRef); err != nil {
			fillHead()
			res.Status = protocol.StatusSkipped
			res.Message = fmt.Sprintf("无法快进合并（可能存在未提交文件冲突），已保持原样: %v", err)
			return res
		}
		fillHead()
		res.Status = protocol.StatusSynced
		res.Message = fmt.Sprintf("快进同步成功 (%s -> %s)", shortHash(localHash), shortHash(res.Hash))
		g.maybeRunPostSync(ctx, cfg, &res)
		return res
	}

	// Reverse check: is remoteRef an ancestor of HEAD (local is ahead)?
	ahead, err := g.isAncestor(runCtx, cfg.Path, remoteRef, "HEAD")
	if err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("DAG 反向祖先检查失败: %v", err)
		return res
	}
	if ahead {
		fillHead()
		res.Status = protocol.StatusUpToDate
		res.Message = "本地提交领先于远端，未作改动"
		return res
	}

	// Branches have diverged.
	if cfg.MergeMode != MergeModeAutoMerge {
		fillHead()
		res.Status = protocol.StatusSkipped
		res.Message = "本地与远端分支已分叉（ff-only 模式已跳过）"
		return res
	}

	// auto-merge mode:
	// 1) Require clean working tree.
	porcelain, err := g.runGit(runCtx, cfg.Path, "status", "--porcelain")
	if err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("检查工作区状态失败: %v", err)
		return res
	}
	if strings.TrimSpace(porcelain) != "" {
		fillHead()
		res.Status = protocol.StatusSkipped
		res.Message = "工作区有未提交变更，auto-merge 已跳过"
		return res
	}

	// 2) Attempt non-interactive 3-way merge.
	// On headless servers without global git identity, provide a fallback committer only when unset.
	mergeArgs := g.identityArgs(runCtx, cfg.Path)
	mergeArgs = append(mergeArgs, "merge", "--no-edit", remoteRef)

	if _, err := g.runGit(runCtx, cfg.Path, mergeArgs...); err != nil {
		// 3) Check whether a merge is actually in progress (conflict) before aborting.
		checkCtx, checkCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, mergeInProgress := g.runGit(checkCtx, cfg.Path, "rev-parse", "-q", "--verify", "MERGE_HEAD")
		checkCancel()

		if mergeInProgress == nil {
			abortCtx, abortCancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, abortErr := g.runGit(abortCtx, cfg.Path, "merge", "--abort")
			abortCancel()

			fillHead()
			res.Status = protocol.StatusConflictAborted
			if abortErr != nil {
				res.Message = fmt.Sprintf("自动合并冲突且 abort 失败: merge=%v; abort=%v", err, abortErr)
			} else {
				res.Message = fmt.Sprintf("自动合并存在冲突，已安全回滚 (--abort): %v", err)
			}
			return res
		}

		fillHead()
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("自动合并失败: %v", err)
		return res
	}

	fillHead()
	res.Status = protocol.StatusSynced
	res.Message = fmt.Sprintf("自动三方合并成功 (%s -> %s)", shortHash(localHash), shortHash(res.Hash))
	g.maybeRunPostSync(ctx, cfg, &res)
	return res
}

// AutoCommitAndPush stages and commits local working tree changes (if any),
// safely integrates remote updates via rebase (aborting cleanly on conflict),
// and pushes the target branch to remote without ever running destructive Git
// commands or force-push.
func (g *GitRunner) AutoCommitAndPush(ctx context.Context, cfg RepoConfig, repoKey string) SyncResult {
	cfg.ApplyDefaults()
	res := SyncResult{RepoKey: repoKey}

	timeout := time.Duration(cfg.GitTimeoutSec) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	fillHead := func() {
		if h, err := g.runGit(runCtx, cfg.Path, "rev-parse", "HEAD"); err == nil {
			res.Hash = strings.TrimSpace(h)
		}
		if ct, err := g.readCommitTime(runCtx, cfg.Path); err == nil {
			res.CommitTime = ct
		}
	}

	curBranch, err := g.runGit(runCtx, cfg.Path, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("检查当前分支失败: %v", err)
		return res
	}
	curBranch = strings.TrimSpace(curBranch)
	res.CurrentBranch = curBranch
	fillHead()

	if curBranch != cfg.Branch {
		res.Status = protocol.StatusSkipped
		res.Message = fmt.Sprintf("当前分支为 %s，非目标分支 %s，已跳过自动推送", curBranch, cfg.Branch)
		return res
	}

	if g.inProgressConflictOp(runCtx, cfg.Path) {
		res.Status = protocol.StatusSkipped
		res.Message = "仓库正处于未完成的合并/变基状态，已跳过自动推送"
		return res
	}

	porcelain, err := g.runGit(runCtx, cfg.Path, "status", "--porcelain")
	if err != nil {
		res.Status = protocol.StatusError
		res.Message = fmt.Sprintf("检查工作区状态失败: %v", err)
		return res
	}
	if hasUnmergedEntries(porcelain) {
		res.Status = protocol.StatusSkipped
		res.Message = "工作区存在未解决的冲突文件，已跳过自动提交"
		return res
	}
	hasWorktreeChanges := strings.TrimSpace(porcelain) != ""

	remoteRef := cfg.Remote + "/" + cfg.Branch
	// Fast local-only exit when working tree is clean and no unpushed commits exist.
	if !hasWorktreeChanges {
		if remoteHash, rErr := g.runGit(runCtx, cfg.Path, "rev-parse", remoteRef); rErr == nil {
			if strings.TrimSpace(remoteHash) == res.Hash {
				res.Status = protocol.StatusUpToDate
				res.Message = "工作区无变更，已是最新"
				return res
			}
			if ahead, aErr := g.isAncestor(runCtx, cfg.Path, remoteRef, "HEAD"); aErr == nil && !ahead {
				res.Status = protocol.StatusUpToDate
				res.Message = "无待推送的本地变更"
				return res
			}
		}
	}

	beforeHash := res.Hash
	committed := false
	if hasWorktreeChanges {
		if _, err := g.runGit(runCtx, cfg.Path, "add", "-A"); err != nil {
			res.Status = protocol.StatusError
			res.Message = fmt.Sprintf("git add 失败: %v", err)
			return res
		}
		if g.hasStagedChanges(runCtx, cfg.Path) {
			msg := formatCommitMessage(cfg.CommitMessage, time.Now())
			commitArgs := g.identityArgs(runCtx, cfg.Path)
			commitArgs = append(commitArgs, "commit", "-m", msg)
			if _, err := g.runGit(runCtx, cfg.Path, commitArgs...); err != nil {
				res.Status = protocol.StatusError
				res.Message = fmt.Sprintf("git commit 失败: %v", err)
				return res
			}
			committed = true
			fillHead()
		}
	}

	if !committed {
		if remoteHash, rErr := g.runGit(runCtx, cfg.Path, "rev-parse", remoteRef); rErr == nil && strings.TrimSpace(remoteHash) == res.Hash {
			res.Status = protocol.StatusUpToDate
			res.Message = "工作区无有效变更，无需推送"
			return res
		}
	}

	// Fetch remote before pushing so we detect divergence and integrate cleanly.
	if _, err := g.runGit(runCtx, cfg.Path, "fetch", cfg.Remote, cfg.Branch); err != nil {
		fillHead()
		res.Status = protocol.StatusError
		if committed {
			res.Message = fmt.Sprintf("已本地提交 (%s)，但 git fetch 失败: %v", shortHash(res.Hash), err)
		} else {
			res.Message = fmt.Sprintf("推送前 git fetch 失败: %v", err)
		}
		return res
	}

	localHash := res.Hash
	if h, err := g.runGit(runCtx, cfg.Path, "rev-parse", "HEAD"); err == nil {
		localHash = strings.TrimSpace(h)
		res.Hash = localHash
	}

	if remoteHashOut, rErr := g.runGit(runCtx, cfg.Path, "rev-parse", remoteRef); rErr == nil {
		remoteHash := strings.TrimSpace(remoteHashOut)
		if localHash == remoteHash {
			fillHead()
			res.Status = protocol.StatusUpToDate
			res.Message = "与远端一致，无需推送"
			return res
		}
		ahead, err := g.isAncestor(runCtx, cfg.Path, remoteRef, "HEAD")
		if err != nil {
			res.Status = protocol.StatusError
			res.Message = fmt.Sprintf("推送前 DAG 检查失败: %v", err)
			return res
		}
		if !ahead {
			behind, err := g.isAncestor(runCtx, cfg.Path, "HEAD", remoteRef)
			if err != nil {
				res.Status = protocol.StatusError
				res.Message = fmt.Sprintf("推送前 DAG 祖先检查失败: %v", err)
				return res
			}
			if behind {
				if _, err := g.runGit(runCtx, cfg.Path, "merge", "--ff-only", remoteRef); err != nil {
					fillHead()
					res.Status = protocol.StatusSkipped
					res.Message = fmt.Sprintf("远端有更新且无法快进，已跳过: %v", err)
					return res
				}
				fillHead()
				res.Status = protocol.StatusSynced
				res.Message = fmt.Sprintf("已快进拉取远端更新 (%s -> %s)", shortHash(localHash), shortHash(res.Hash))
				return res
			}

			// Diverged: rebase local commits onto remoteRef; abort cleanly on any conflict.
			rebaseArgs := g.identityArgs(runCtx, cfg.Path)
			rebaseArgs = append(rebaseArgs, "rebase", remoteRef)
			if _, err := g.runGit(runCtx, cfg.Path, rebaseArgs...); err != nil {
				checkCtx, checkCancel := context.WithTimeout(context.Background(), 5*time.Second)
				inProgress := g.inProgressConflictOp(checkCtx, cfg.Path)
				checkCancel()

				if inProgress {
					abortCtx, abortCancel := context.WithTimeout(context.Background(), 15*time.Second)
					_, abortErr := g.runGit(abortCtx, cfg.Path, "rebase", "--abort")
					abortCancel()

					fillHead()
					res.Status = protocol.StatusConflictAborted
					if abortErr != nil {
						res.Message = fmt.Sprintf("推送前变基冲突且 abort 失败: rebase=%v; abort=%v", err, abortErr)
					} else {
						res.Message = "推送前与远端更新冲突，已安全回滚 (--abort)，本地提交已保留"
					}
					return res
				}

				fillHead()
				res.Status = protocol.StatusError
				res.Message = fmt.Sprintf("推送前变基失败: %v", err)
				return res
			}
			fillHead()
		}
	}

	if _, err := g.runGit(runCtx, cfg.Path, "push", cfg.Remote, cfg.Branch); err != nil {
		fillHead()
		res.Status = protocol.StatusError
		if committed {
			res.Message = fmt.Sprintf("已本地提交 (%s)，但 git push 失败: %v", shortHash(res.Hash), err)
		} else {
			res.Message = fmt.Sprintf("git push 失败: %v", err)
		}
		return res
	}

	fillHead()
	res.Pushed = true
	res.Status = protocol.StatusSynced
	if committed && beforeHash != "" && beforeHash != res.Hash {
		res.Message = fmt.Sprintf("自动提交并推送成功 (%s -> %s)", shortHash(beforeHash), shortHash(res.Hash))
	} else if committed {
		res.Message = fmt.Sprintf("自动提交并推送成功 (%s)", shortHash(res.Hash))
	} else {
		res.Message = fmt.Sprintf("自动推送成功 (%s)", shortHash(res.Hash))
	}
	return res
}

func (g *GitRunner) identityArgs(ctx context.Context, dir string) []string {
	var args []string
	if v, err := g.runGit(ctx, dir, "config", "--get", "user.name"); err != nil || strings.TrimSpace(v) == "" {
		args = append(args, "-c", "user.name=git-sync-agent")
	}
	if v, err := g.runGit(ctx, dir, "config", "--get", "user.email"); err != nil || strings.TrimSpace(v) == "" {
		args = append(args, "-c", "user.email=git-sync-agent@localhost")
	}
	return args
}

func (g *GitRunner) inProgressConflictOp(ctx context.Context, dir string) bool {
	gitDirOut, err := g.runGit(ctx, dir, "rev-parse", "--git-dir")
	if err != nil {
		return false
	}
	gitDir := strings.TrimSpace(gitDirOut)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	for _, marker := range []string{"MERGE_HEAD", "REBASE_HEAD", "CHERRY_PICK_HEAD", "rebase-merge", "rebase-apply"} {
		if _, statErr := os.Stat(filepath.Join(gitDir, marker)); statErr == nil {
			return true
		}
	}
	return false
}

func (g *GitRunner) hasStagedChanges(ctx context.Context, dir string) bool {
	cmd := exec.CommandContext(ctx, "git", "diff", "--cached", "--quiet")
	cmd.Dir = dir
	cmd.Env = gitEnv()
	configureCmd(cmd)
	err := cmd.Run()
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

func hasUnmergedEntries(porcelain string) bool {
	for _, line := range strings.Split(porcelain, "\n") {
		if len(line) < 2 {
			continue
		}
		xy := line[:2]
		switch xy {
		case "DD", "AU", "UD", "UA", "DU", "AA", "UU":
			return true
		}
	}
	return false
}

func formatCommitMessage(tpl string, now time.Time) string {
	ts := now.Format("2006-01-02 15:04:05")
	tpl = strings.TrimSpace(tpl)
	if tpl == "" {
		return "chore(auto-sync): " + ts
	}
	if strings.Contains(tpl, "{time}") {
		return strings.ReplaceAll(tpl, "{time}", ts)
	}
	return tpl
}

func (g *GitRunner) maybeRunPostSync(ctx context.Context, cfg RepoConfig, res *SyncResult) {
	if cfg.PostSyncCmd == "" {
		return
	}
	timeout := time.Duration(cfg.GitTimeoutSec) * time.Second
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out, err := g.runShell(cmdCtx, cfg.Path, cfg.PostSyncCmd)
	res.PostSyncOutput = out
	res.PostSyncErr = err
	if err != nil {
		g.logger.Warn("post_sync_cmd failed", "repo", cfg.Path, "cmd", cfg.PostSyncCmd, "err", err, "output", out)
		res.Message = fmt.Sprintf("%s；post_sync_cmd 执行失败: %v", res.Message, err)
	} else {
		g.logger.Info("post_sync_cmd succeeded", "repo", cfg.Path, "cmd", cfg.PostSyncCmd)
		res.Message = fmt.Sprintf("%s；已执行 post_sync_cmd", res.Message)
	}
}

func (g *GitRunner) readCommitTime(ctx context.Context, dir string) (int64, error) {
	out, err := g.runGit(ctx, dir, "log", "-1", "--format=%ct")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(out), 10, 64)
}

func (g *GitRunner) isAncestor(ctx context.Context, dir, ancestor, descendant string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", ancestor, descendant)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	configureCmd(cmd)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	detail := strings.TrimSpace(stderr.String())
	if detail != "" {
		return false, fmt.Errorf("%w: %s", err, detail)
	}
	return false, err
}

func (g *GitRunner) runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	configureCmd(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return stdout.String(), fmt.Errorf("%w: %s", err, detail)
		}
		return stdout.String(), err
	}
	return stdout.String(), nil
}

func (g *GitRunner) runShell(ctx context.Context, dir, cmdStr string) (string, error) {
	bin, args := shellCommand(cmdStr)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	configureCmd(cmd)

	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	err := cmd.Run()
	out := strings.TrimSpace(combined.String())
	if err != nil {
		if out != "" {
			return out, fmt.Errorf("%w: %s", err, out)
		}
		return out, err
	}
	return out, nil
}

func gitEnv() []string {
	return append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"LC_ALL=C",
	)
}

func shortHash(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git-sync-hub/pkg/protocol"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

type gitTestEnv struct {
	bareDir   string
	pusherDir string
	agentDir  string
}

func setupGitTestEnv(t *testing.T) gitTestEnv {
	t.Helper()
	root := t.TempDir()
	bare := filepath.Join(root, "origin.git")
	pusher := filepath.Join(root, "pusher")
	local := filepath.Join(root, "agent")

	runGitCmd(t, root, "init", "--bare", "-b", "main", bare)
	runGitCmd(t, root, "clone", bare, pusher)
	runGitCmd(t, pusher, "checkout", "-B", "main")
	writeText(t, filepath.Join(pusher, "README.md"), "v1\n")
	runGitCmd(t, pusher, "add", ".")
	runGitCmd(t, pusher, "commit", "-m", "initial")
	runGitCmd(t, pusher, "push", "-u", "origin", "main")

	runGitCmd(t, root, "clone", "-b", "main", bare, local)
	runGitCmd(t, pusher, "config", "user.name", "Tester")
	runGitCmd(t, pusher, "config", "user.email", "tester@example.com")
	runGitCmd(t, local, "config", "user.name", "Tester")
	runGitCmd(t, local, "config", "user.email", "tester@example.com")
	return gitTestEnv{bareDir: bare, pusherDir: pusher, agentDir: local}
}

func writeText(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestGitRunnerFastForwardAndPostSyncCmd(t *testing.T) {
	env := setupGitTestEnv(t)
	runner := NewGitRunner(testLogger())
	ctx := context.Background()

	// Push a new commit to origin from pusher.
	writeText(t, filepath.Join(env.pusherDir, "README.md"), "v2\n")
	runGitCmd(t, env.pusherDir, "add", ".")
	runGitCmd(t, env.pusherDir, "commit", "-m", "update v2")
	runGitCmd(t, env.pusherDir, "push", "origin", "main")
	wantHash := runGitCmd(t, env.pusherDir, "rev-parse", "HEAD")

	marker := filepath.Join(env.agentDir, "post_sync_ran.txt")
	cfg := RepoConfig{
		Path:        env.agentDir,
		Branch:      "main",
		MergeMode:   MergeModeFFOnly,
		PostSyncCmd: "echo synced > post_sync_ran.txt",
	}

	res := runner.Sync(ctx, cfg, "test-key")
	if res.Status != protocol.StatusSynced {
		t.Fatalf("status = %q (%s), want synced", res.Status, res.Message)
	}
	if res.Hash != wantHash {
		t.Fatalf("hash = %q, want %q", res.Hash, wantHash)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("expected post_sync_cmd marker %s to exist: %v", marker, err)
	}

	// Second sync should report up_to_date.
	res2 := runner.Sync(ctx, cfg, "test-key")
	if res2.Status != protocol.StatusUpToDate {
		t.Fatalf("second sync status = %q (%s), want up_to_date", res2.Status, res2.Message)
	}
}

func TestGitRunnerWrongBranchSkipped(t *testing.T) {
	env := setupGitTestEnv(t)
	runGitCmd(t, env.agentDir, "checkout", "-b", "feature/wip")

	runner := NewGitRunner(testLogger())
	res := runner.Sync(context.Background(), RepoConfig{
		Path:   env.agentDir,
		Branch: "main",
	}, "k")
	if res.Status != protocol.StatusSkipped {
		t.Fatalf("status = %q (%s), want skipped", res.Status, res.Message)
	}
}

func TestGitRunnerLocalAheadIsUpToDate(t *testing.T) {
	env := setupGitTestEnv(t)
	writeText(t, filepath.Join(env.agentDir, "local.txt"), "local work\n")
	runGitCmd(t, env.agentDir, "add", ".")
	runGitCmd(t, env.agentDir, "commit", "-m", "local ahead")
	localHead := runGitCmd(t, env.agentDir, "rev-parse", "HEAD")

	runner := NewGitRunner(testLogger())
	res := runner.Sync(context.Background(), RepoConfig{
		Path:   env.agentDir,
		Branch: "main",
	}, "k")
	if res.Status != protocol.StatusUpToDate {
		t.Fatalf("status = %q (%s), want up_to_date", res.Status, res.Message)
	}
	if got := runGitCmd(t, env.agentDir, "rev-parse", "HEAD"); got != localHead {
		t.Fatalf("HEAD changed unexpectedly from %s to %s", localHead, got)
	}
}

func TestGitRunnerDivergedFFOnlyVsAutoMergeAndConflictAbort(t *testing.T) {
	env := setupGitTestEnv(t)
	runner := NewGitRunner(testLogger())
	ctx := context.Background()

	// Remote adds remote.txt
	writeText(t, filepath.Join(env.pusherDir, "remote.txt"), "from remote\n")
	runGitCmd(t, env.pusherDir, "add", ".")
	runGitCmd(t, env.pusherDir, "commit", "-m", "remote commit")
	runGitCmd(t, env.pusherDir, "push", "origin", "main")

	// Local adds local.txt (non-conflicting divergence)
	writeText(t, filepath.Join(env.agentDir, "local.txt"), "from local\n")
	runGitCmd(t, env.agentDir, "add", ".")
	runGitCmd(t, env.agentDir, "commit", "-m", "local commit")

	// 1. ff-only mode -> skipped
	resFF := runner.Sync(ctx, RepoConfig{Path: env.agentDir, Branch: "main", MergeMode: MergeModeFFOnly}, "k")
	if resFF.Status != protocol.StatusSkipped {
		t.Fatalf("diverged ff-only status = %q (%s), want skipped", resFF.Status, resFF.Message)
	}

	// 2. auto-merge with dirty worktree -> skipped
	writeText(t, filepath.Join(env.agentDir, "dirty.tmp"), "uncommitted\n")
	resDirty := runner.Sync(ctx, RepoConfig{Path: env.agentDir, Branch: "main", MergeMode: MergeModeAutoMerge}, "k")
	if resDirty.Status != protocol.StatusSkipped {
		t.Fatalf("dirty auto-merge status = %q (%s), want skipped", resDirty.Status, resDirty.Message)
	}
	_ = os.Remove(filepath.Join(env.agentDir, "dirty.tmp"))

	// 3. auto-merge clean -> synced (3-way merge)
	resClean := runner.Sync(ctx, RepoConfig{Path: env.agentDir, Branch: "main", MergeMode: MergeModeAutoMerge}, "k")
	if resClean.Status != protocol.StatusSynced {
		t.Fatalf("clean auto-merge status = %q (%s), want synced", resClean.Status, resClean.Message)
	}

	// 4. Create real conflict on README.md -> conflict_aborted & clean repo
	writeText(t, filepath.Join(env.pusherDir, "README.md"), "remote-conflict-line\n")
	runGitCmd(t, env.pusherDir, "add", ".")
	runGitCmd(t, env.pusherDir, "commit", "-m", "remote conflict")
	runGitCmd(t, env.pusherDir, "push", "origin", "main")

	writeText(t, filepath.Join(env.agentDir, "README.md"), "local-conflict-line\n")
	runGitCmd(t, env.agentDir, "add", ".")
	runGitCmd(t, env.agentDir, "commit", "-m", "local conflict")
	beforeConflictHead := runGitCmd(t, env.agentDir, "rev-parse", "HEAD")

	resConflict := runner.Sync(ctx, RepoConfig{Path: env.agentDir, Branch: "main", MergeMode: MergeModeAutoMerge}, "k")
	if resConflict.Status != protocol.StatusConflictAborted {
		t.Fatalf("conflict auto-merge status = %q (%s), want conflict_aborted", resConflict.Status, resConflict.Message)
	}
	if afterHead := runGitCmd(t, env.agentDir, "rev-parse", "HEAD"); afterHead != beforeConflictHead {
		t.Fatalf("HEAD should remain %s after abort, got %s", beforeConflictHead, afterHead)
	}
	if status := runGitCmd(t, env.agentDir, "status", "--porcelain"); status != "" {
		t.Fatalf("worktree should be clean after merge --abort, got:\n%s", status)
	}
}

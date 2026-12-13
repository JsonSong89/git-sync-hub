package giturl

import (
	"crypto/md5"
	"encoding/hex"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"scp ssh uppercase", "git@GitHub.com:Org/Repo.git", "github.com/org/repo"},
		{"https with creds and trailing slash", "https://user:token@github.com/org/repo/", "github.com/org/repo"},
		{"ssh with port", "ssh://git@github.com:22/org/repo.git", "github.com/org/repo"},
		{"https with custom port", "https://git.example.com:8443/team/sub/project.git/", "git.example.com/team/sub/project"},
		{"http plain", "http://gitea.local:3000/alice/demo", "gitea.local/alice/demo"},
		{"git protocol", "git://github.com/org/repo.git", "github.com/org/repo"},
		{"spaces and multiple slashes", "  https://github.com/Org/Repo.git///  ", "github.com/org/repo"},
		{"scp with leading slash", "git@gitlab.com:/group/sub/repo.git", "gitlab.com/group/sub/repo"},
		{"no scheme with auth", "deploy@bitbucket.org:team/service.git", "bitbucket.org/team/service"},
		{"empty", "   ", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Normalize(tc.in)
			if got != tc.want {
				t.Errorf("Normalize(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRepoKeyConsistencyAcrossProtocols(t *testing.T) {
	urls := []string{
		"git@GitHub.com:Org/Repo.git",
		"https://user:token@github.com/org/repo/",
		"ssh://git@github.com:22/org/repo.git",
		"https://github.com/org/repo.git",
		"git://github.com/Org/Repo",
	}

	wantSum := md5.Sum([]byte("github.com/org/repo#main"))
	wantKey := hex.EncodeToString(wantSum[:])

	for _, u := range urls {
		if got := RepoKey(u, "main"); got != wantKey {
			t.Errorf("RepoKey(%q, main) = %q, want %q", u, got, wantKey)
		}
		if got := RepoKey(u, "refs/heads/main"); got != wantKey {
			t.Errorf("RepoKey(%q, refs/heads/main) = %q, want %q", u, got, wantKey)
		}
	}

	if RepoKey(urls[0], "main") == RepoKey(urls[0], "dev") {
		t.Fatalf("different branches must produce different repo keys")
	}
}

// Package giturl normalizes Git remote URLs across SSH/HTTPS/Git protocols
// and computes the canonical MD5 RepoKey shared by relay server and agents.
package giturl

import (
	"crypto/md5"
	"encoding/hex"
	"regexp"
	"strings"
)

var (
	reScheme     = regexp.MustCompile(`^(https?|ssh|git)://`)
	reAuth       = regexp.MustCompile(`^[^@/]+@`)
	reHostPort   = regexp.MustCompile(`^([^/:]+):[0-9]+(/|$)`)
	reSCPColon   = regexp.MustCompile(`^([^/:]+):`)
	reMultiSlash = regexp.MustCompile(`/+`)
)

// Normalize converts a Git repository URL into a canonical host/path form
// following SPEC v1.0 §2.1:
//  1. Trim whitespace and lowercase.
//  2. Remove scheme prefix (^(https?|ssh|git)://).
//  3. Remove authentication info (^[^@/]+@).
//  4. Remove :<digits> port after host, or replace SCP-style host:path colon with '/'.
//  5. Strip trailing '/' and '.git' suffix.
func Normalize(rawURL string) string {
	s := strings.ToLower(strings.TrimSpace(rawURL))
	if s == "" {
		return ""
	}

	s = reScheme.ReplaceAllString(s, "")
	s = reAuth.ReplaceAllString(s, "")

	if reHostPort.MatchString(s) {
		s = reHostPort.ReplaceAllString(s, `$1$2`)
	} else if reSCPColon.MatchString(s) {
		s = reSCPColon.ReplaceAllString(s, `$1/`)
	}

	// Collapse accidental duplicate slashes in path (e.g. host:/org/repo -> host//org/repo).
	s = reMultiSlash.ReplaceAllString(s, "/")

	for {
		trimmed := strings.TrimRight(s, "/")
		trimmed = strings.TrimSuffix(trimmed, ".git")
		trimmed = strings.TrimRight(trimmed, "/")
		if trimmed == s {
			break
		}
		s = trimmed
	}

	return s
}

// NormalizeBranch strips the "refs/heads/" prefix and surrounding whitespace.
func NormalizeBranch(branch string) string {
	b := strings.TrimSpace(branch)
	return strings.TrimPrefix(b, "refs/heads/")
}

// RepoKey computes LowercaseHex(MD5(normalized_url + "#" + branch_name)) per SPEC v1.0 §2.2.
func RepoKey(rawURL, branch string) string {
	norm := Normalize(rawURL)
	b := NormalizeBranch(branch)
	rawKey := norm + "#" + b
	sum := md5.Sum([]byte(rawKey))
	return hex.EncodeToString(sum[:])
}

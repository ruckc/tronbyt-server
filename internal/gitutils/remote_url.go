package gitutils

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// ErrNotRemoteURL is returned by ValidateRemoteURL for anything that is not a
// network git remote.
var ErrNotRemoteURL = errors.New("not a remote git URL")

// scpLikeRemote matches the scp-like SSH syntax user@host:path. A user is
// required so that it can't be confused with a Windows drive path (C:\...).
var scpLikeRemote = regexp.MustCompile(`^[A-Za-z0-9._~+-]+@[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?:[^:]\S*$`)

// branchName matches the optional "#branch" suffix accepted by EnsureRepo.
var branchName = regexp.MustCompile(`^[A-Za-z0-9._/+-]+$`)

// ValidateRemoteURL accepts only network remotes: http, https, ssh and git
// URLs with a host, or scp-like user@host:path, each with an optional
// "#branch" suffix. It refuses local paths, file:// URLs and transport
// helpers such as ext::, because the server clones with its own filesystem
// access and a local path would let one user copy another user's files.
func ValidateRemoteURL(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return fmt.Errorf("%w: empty or padded with spaces", ErrNotRemoteURL)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\\' {
			return fmt.Errorf("%w: contains spaces, backslashes or control characters", ErrNotRemoteURL)
		}
	}
	src := parseRepoSource(raw)
	if src.branch != "" || strings.HasSuffix(raw, "#") {
		if !branchName.MatchString(src.branch) || strings.HasPrefix(src.branch, "-") || strings.Contains(src.branch, "..") {
			return fmt.Errorf("%w: invalid branch %q", ErrNotRemoteURL, src.branch)
		}
	}
	u := src.url
	if strings.HasPrefix(u, "-") || strings.Contains(u, "::") {
		return fmt.Errorf("%w: transport helpers are not allowed", ErrNotRemoteURL)
	}

	if scheme, _, ok := strings.Cut(u, "://"); ok {
		parsed, err := url.Parse(u)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrNotRemoteURL, err)
		}
		switch strings.ToLower(scheme) {
		case "https", "http", "ssh", "git":
		default:
			return fmt.Errorf("%w: scheme %q is not allowed", ErrNotRemoteURL, scheme)
		}
		if parsed.Hostname() == "" {
			return fmt.Errorf("%w: missing host", ErrNotRemoteURL)
		}
		if parsed.Path == "" || parsed.Path == "/" {
			return fmt.Errorf("%w: missing repository path", ErrNotRemoteURL)
		}
		return nil
	}

	if scpLikeRemote.MatchString(u) {
		return nil
	}
	return fmt.Errorf("%w: use an https, http, ssh or git URL, or user@host:path", ErrNotRemoteURL)
}

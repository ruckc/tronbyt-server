package gitutils

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateRemoteURL(t *testing.T) {
	for _, ok := range []string{
		"https://github.com/tronbyt/apps.git",
		"https://github.com/tronbyt/apps.git#main",
		"http://git.local/apps",
		"ssh://git@github.com/me/apps.git",
		"git://example.com/apps.git",
		"git@github.com:me/apps.git",
		"me@host.example:/srv/git/apps.git#feature/x",
		"https://user:token@example.com/private.git",
	} {
		assert.NoError(t, ValidateRemoteURL(ok), ok)
	}
	for _, bad := range []string{
		"",
		" https://github.com/x/y.git",
		"/srv/tronbyt/users/bob/repo",
		"../bob/repo",
		"./apps",
		"users/bob/repo",
		"file:///etc",
		"FILE:///etc",
		"ext::sh -c id",
		"ext::ssh",
		"git@host::path",
		"C:\\repos\\apps",
		"c:/repos/apps",
		"host:apps",
		"https://",
		"https:///path",
		"https://github.com",
		"ftp://example.com/apps.git",
		"-uhttps://example.com/x",
		"https://example.com/x.git#--upload-pack=sh",
		"https://example.com/x.git#a..b",
		"https://example.com/x.git#",
		"https://example.com/a b.git",
		"https://example.com/x\n.git",
	} {
		assert.ErrorIs(t, ValidateRemoteURL(bad), ErrNotRemoteURL, bad)
	}
}

func TestEnsureRepoContextHonoursCancellation(t *testing.T) {
	src := newSourceRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dst := filepath.Join(t.TempDir(), "clone")
	require.Error(t, EnsureRepoContext(ctx, dst, src.path, "", true, 0))

	require.NoError(t, EnsureRepoContext(context.Background(), dst, src.path, "", true, 0))
}

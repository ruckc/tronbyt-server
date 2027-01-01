package data

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCustomAppReposIncludesLegacyURL(t *testing.T) {
	u := User{AppRepoURL: "https://example.com/old.git", AppRepos: AppRepoList{{ID: "new", URL: "https://example.com/new.git"}}}
	assert.Equal(t, AppRepoList{
		{ID: LegacyAppRepoID, URL: "https://example.com/old.git"},
		{ID: "new", URL: "https://example.com/new.git"},
	}, u.CustomAppRepos())

	// Once moved into the list, the legacy column is not added a second time.
	u = User{AppRepos: AppRepoList{{ID: LegacyAppRepoID, URL: "https://example.com/moved.git"}}}
	assert.Equal(t, u.AppRepos, u.CustomAppRepos())

	// The result is a copy.
	got := u.CustomAppRepos()
	got[0].URL = "changed"
	assert.Equal(t, "https://example.com/moved.git", u.AppRepos[0].URL)

	assert.Empty(t, (&User{}).CustomAppRepos())
}

func TestAppRepoListValidate(t *testing.T) {
	ok := AppRepoList{{ID: "repo", URL: "a"}, {ID: "apps-2", URL: "b"}}
	require.NoError(t, ok.Validate())

	for name, l := range map[string]AppRepoList{
		"traversal":     {{ID: "../x", URL: "a"}},
		"slash":         {{ID: "a/b", URL: "a"}},
		"dot":           {{ID: ".git", URL: "a"}},
		"uppercase":     {{ID: "Apps", URL: "a"}},
		"leading dash":  {{ID: "-a", URL: "a"}},
		"empty id":      {{ID: "", URL: "a"}},
		"empty url":     {{ID: "a", URL: ""}},
		"duplicate id":  {{ID: "a", URL: "x"}, {ID: "a", URL: "y"}},
	} {
		assert.Error(t, l.Validate(), name)
	}
}

func TestAppRepoListValueScan(t *testing.T) {
	in := AppRepoList{{ID: "apps", URL: "https://example.com/apps.git#dev"}}
	v, err := in.Value()
	require.NoError(t, err)

	var out AppRepoList
	require.NoError(t, out.Scan(v))
	assert.Equal(t, in, out)

	v, err = AppRepoList(nil).Value()
	require.NoError(t, err)
	assert.Equal(t, "[]", v)

	for _, empty := range []any{nil, "", []byte{}} {
		out = AppRepoList{{ID: "x", URL: "y"}}
		require.NoError(t, out.Scan(empty))
		assert.Nil(t, out)
	}
}

func TestCustomAppReposLegacyURLWinsAfterRollback(t *testing.T) {
	// Saved by this version, then an earlier version set AppRepoURL again and
	// re-cloned users/<name>/repo from it.
	u := User{
		AppRepoURL: "https://example.com/z.git",
		AppRepos:   AppRepoList{{ID: LegacyAppRepoID, URL: "https://example.com/x.git"}, {ID: "b", URL: "https://example.com/z.git"}},
	}
	got := u.CustomAppRepos()
	assert.Equal(t, AppRepoList{
		{ID: LegacyAppRepoID, URL: "https://example.com/z.git"},
		{ID: "b", URL: "https://example.com/z.git"},
	}, got)
	// A duplicate URL must not stop the user from saving (e.g. deleting).
	require.NoError(t, got.Validate())
}

func TestValidateAppRepoURL(t *testing.T) {
	for _, ok := range []string{
		"https://github.com/tronbyt/apps.git",
		"https://github.com/tronbyt/apps#dev",
		"http://gitea.lan/me/apps.git",
		"ssh://git@github.com/me/apps.git",
		"git://example.com/apps.git",
		"git@github.com:me/apps.git",
		"github.com:me/apps.git#main",
	} {
		assert.NoError(t, ValidateAppRepoURL(ok), ok)
	}
	for _, bad := range []string{
		"",
		"/data/users/alice/repos/private",
		"./repo",
		"../alice/repo",
		"file:///data/users/alice/repo",
		"FILE:///etc",
		"ext::sh -c touch% /tmp/pwned",
		"ext::sh",
		"C:\\repos\\x",
		"c:/repos/x",
		"https://",
		"https://-oProxyCommand=x/y",
		"-upload-pack=x:y",
		"https://example.com/a b",
		"https://example.com/apps#-x",
	} {
		assert.Error(t, ValidateAppRepoURL(bad), bad)
	}
}

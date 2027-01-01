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
	u.AppRepos = AppRepoList{{ID: LegacyAppRepoID, URL: "https://example.com/moved.git"}}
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
		"duplicate url": {{ID: "a", URL: "x"}, {ID: "b", URL: "x"}},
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

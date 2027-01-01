package apps

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeStarApp(t *testing.T, dir, name string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name, name+".star"), []byte("def main(): pass"), 0o644))
}

type listed struct{ ID, RepoID, Path string }

func listUserApps(dataDir string, repoIDs ...string) []listed {
	var list []listed
	for _, a := range ListUserApps(dataDir, "u", repoIDs) {
		list = append(list, listed{a.ID, a.RepoID, a.Path})
	}
	return list
}

func TestListUserAppsMultipleRepos(t *testing.T) {
	dataDir := t.TempDir()
	user := filepath.Join(dataDir, "users", "u")

	writeStarApp(t, filepath.Join(user, "apps"), "clock")           // uploaded
	writeStarApp(t, filepath.Join(user, "repo", "apps"), "weather") // legacy repo
	writeStarApp(t, filepath.Join(user, "repo", "apps"), "clock")   // collides with uploaded
	writeStarApp(t, filepath.Join(user, "repos", "b-apps", "apps"), "weather")
	writeStarApp(t, filepath.Join(user, "repos", "a-apps", "apps"), "stocks")
	writeStarApp(t, filepath.Join(user, "repos", "a-apps", "apps"), "weather")
	// Clones not in the stored list are never listed.
	writeStarApp(t, filepath.Join(user, "repos", "orphan", "apps"), "evil")

	// Stored order, not directory order, decides who keeps the plain ID.
	list := listUserApps(dataDir, "repo", "b-apps", "a-apps", "../x", "missing")
	assert.Equal(t, []listed{
		{"clock", "", "users/u/apps/clock/clock.star"},
		{"clock@repo", "repo", "users/u/repo/apps/clock/clock.star"},
		{"weather", "repo", "users/u/repo/apps/weather/weather.star"},
		{"weather@b-apps", "b-apps", "users/u/repos/b-apps/apps/weather/weather.star"},
		{"stocks", "a-apps", "users/u/repos/a-apps/apps/stocks/stocks.star"},
		{"weather@a-apps", "a-apps", "users/u/repos/a-apps/apps/weather/weather.star"},
	}, list)
}

func TestListUserAppsIDsStableWhenRepoAdded(t *testing.T) {
	dataDir := t.TempDir()
	user := filepath.Join(dataDir, "users", "u")
	writeStarApp(t, filepath.Join(user, "repos", "zeta", "apps"), "clock")
	writeStarApp(t, filepath.Join(user, "repos", "alpha", "apps"), "clock")

	before := listUserApps(dataDir, "zeta")
	after := listUserApps(dataDir, "zeta", "alpha")
	assert.Equal(t, before[0], after[0], "adding a repo must not move an existing ID")
	assert.Equal(t, listed{"clock@alpha", "alpha", "users/u/repos/alpha/apps/clock/clock.star"}, after[1])
}

func TestListUserAppsIDsUnique(t *testing.T) {
	dataDir := t.TempDir()
	user := filepath.Join(dataDir, "users", "u")
	// An uploaded app named like a qualified ID, and a repo app with '@'.
	writeStarApp(t, filepath.Join(user, "apps"), "clock")
	writeStarApp(t, filepath.Join(user, "apps"), "clock@b")
	writeStarApp(t, filepath.Join(user, "repos", "a", "apps"), "clock@b")
	writeStarApp(t, filepath.Join(user, "repos", "b", "apps"), "clock")

	list := listUserApps(dataDir, "a", "b")
	ids := map[string]bool{}
	for _, a := range list {
		assert.False(t, ids[a.ID], "duplicate ID %s", a.ID)
		ids[a.ID] = true
	}
	assert.NotContains(t, list, listed{"clock@b", "a", "users/u/repos/a/apps/clock@b/clock@b.star"}, "repo apps with '@' are skipped")
	assert.Contains(t, list, listed{"clock@b-2", "b", "users/u/repos/b/apps/clock/clock.star"})
}

func TestFindUserApp(t *testing.T) {
	dataDir := t.TempDir()
	user := filepath.Join(dataDir, "users", "u")
	writeStarApp(t, filepath.Join(user, "repos", "a", "apps"), "clock")
	writeStarApp(t, filepath.Join(user, "repos", "b", "apps"), "clock")
	all := ListUserApps(dataDir, "u", []string{"a", "b"})

	for id, wantRepo := range map[string]string{"clock": "a", "clock@a": "a", "clock@b": "b"} {
		app, ok := FindUserApp(all, id)
		require.True(t, ok, id)
		assert.Equal(t, wantRepo, app.RepoID, id)
	}
	_, ok := FindUserApp(all, "clock@c")
	assert.False(t, ok)
}

func TestUserRepoDir(t *testing.T) {
	assert.Equal(t, "repo", UserRepoDir("repo"))
	assert.Equal(t, filepath.Join("repos", "apps"), UserRepoDir("apps"))
}

func TestValidRepoIDMatchesRepoIDRules(t *testing.T) {
	for _, name := range []string{"apps", "a", "apps-2", "0x", "repo"} {
		assert.True(t, validRepoID(name), name)
	}
	for _, name := range []string{"", ".git", "-a", "A", "a_b", "a.b", "../x", string(make([]byte, 64))} {
		assert.False(t, validRepoID(name), name)
	}
}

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

func TestListUserAppsMultipleRepos(t *testing.T) {
	dataDir := t.TempDir()
	user := filepath.Join(dataDir, "users", "u")

	writeStarApp(t, filepath.Join(user, "apps"), "clock")           // uploaded
	writeStarApp(t, filepath.Join(user, "repo", "apps"), "weather") // legacy repo
	writeStarApp(t, filepath.Join(user, "repo", "apps"), "clock")   // collides with uploaded
	writeStarApp(t, filepath.Join(user, "repos", "b-apps", "apps"), "weather")
	writeStarApp(t, filepath.Join(user, "repos", "a-apps", "apps"), "stocks")
	writeStarApp(t, filepath.Join(user, "repos", "a-apps", "apps"), "weather")
	// Not valid repo IDs: never listed.
	writeStarApp(t, filepath.Join(user, "repos", ".hidden", "apps"), "evil")
	writeStarApp(t, filepath.Join(user, "repos", "repo", "apps"), "evil")

	type got struct{ ID, RepoID, Path string }
	var list []got
	for _, a := range ListUserApps(dataDir, "u") {
		list = append(list, got{a.ID, a.RepoID, a.Path})
	}

	assert.ElementsMatch(t, []got{
		{"clock", "", "users/u/apps/clock/clock.star"},
		{"clock@repo", "repo", "users/u/repo/apps/clock/clock.star"},
		{"weather", "repo", "users/u/repo/apps/weather/weather.star"},
		{"stocks", "a-apps", "users/u/repos/a-apps/apps/stocks/stocks.star"},
		{"weather@a-apps", "a-apps", "users/u/repos/a-apps/apps/weather/weather.star"},
		{"weather@b-apps", "b-apps", "users/u/repos/b-apps/apps/weather/weather.star"},
	}, list)

	ids := map[string]bool{}
	for _, a := range list {
		assert.False(t, ids[a.ID], "duplicate ID %s", a.ID)
		ids[a.ID] = true
	}
}

func TestUserRepoDir(t *testing.T) {
	assert.Equal(t, "repo", UserRepoDir("repo"))
	assert.Equal(t, filepath.Join("repos", "apps"), UserRepoDir("apps"))
}

func TestValidRepoDirNameMatchesRepoIDRules(t *testing.T) {
	for _, name := range []string{"apps", "a", "apps-2", "0x"} {
		assert.True(t, validRepoDirName(name), name)
	}
	for _, name := range []string{"", "repo", ".git", "-a", "A", "a_b", "a.b", string(make([]byte, 64))} {
		assert.False(t, validRepoDirName(name), name)
	}
}

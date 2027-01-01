package server

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tronbyt-server/internal/apps"
	"tronbyt-server/internal/data"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newAppsRepoWithApps makes a local git repo with a .star app per name under apps/.
func newAppsRepoWithApps(t *testing.T, names ...string) string {
	t.Helper()
	repoPath := newAppsSourceRepo(t)
	r, err := git.PlainOpen(repoPath)
	require.NoError(t, err)
	w, err := r.Worktree()
	require.NoError(t, err)
	for _, name := range names {
		dir := filepath.Join(repoPath, "apps", name)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".star"), []byte("def main(): pass"), 0o644))
		_, err = w.Add(filepath.ToSlash(filepath.Join("apps", name, name+".star")))
		require.NoError(t, err)
	}
	_, err = w.Commit("apps", &git.CommitOptions{Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()}})
	require.NoError(t, err)
	return repoPath
}

// writeRepoApp puts a .star app straight into a user's clone directory.
func writeRepoApp(t *testing.T, s *Server, username, repoDir, name string) {
	t.Helper()
	dir := filepath.Join(s.DataDir, "users", username, filepath.FromSlash(repoDir), "apps", name)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".star"), []byte("def main(): pass"), 0o644))
}

func postAppSources(t *testing.T, s *Server, username, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	req := newBlockedCustomAppsRequest(t, s, username, http.MethodPost, target, form)
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	return rr
}

func loadUser(t *testing.T, s *Server, username string) data.User {
	t.Helper()
	var u data.User
	require.NoError(t, s.DB.First(&u, "username = ?", username).Error)
	return u
}

func sourceKeys(list data.AppSourceList) []string {
	keys := make([]string, 0, len(list))
	for _, src := range list {
		keys = append(keys, src.Key)
	}
	return keys
}

// An existing user's single custom repo becomes the second entry, after the
// system apps, without touching the database until the list changes.
func TestAppSourcesMigrateLegacyRepo(t *testing.T) {
	s := newTestServer(t)
	require.NoError(t, s.DB.Create(&data.User{Username: "old", AppRepoURL: "https://example.com/apps.git"}).Error)
	require.NoError(t, s.DB.Create(&data.User{Username: "fresh", APIKey: "fresh-key"}).Error)

	old := loadUser(t, s, "old")
	assert.Nil(t, old.AppSources, "nothing is written before the list changes")
	assert.Equal(t, data.AppSourceList{
		{Key: data.SystemAppSourceKey, Kind: data.AppSourceSystem},
		{Key: data.LegacyAppSourceKey, Kind: data.AppSourceGit, URL: "https://example.com/apps.git"},
	}, old.EffectiveAppSources())

	fresh := loadUser(t, s, "fresh")
	assert.Equal(t, []string{"system"}, sourceKeys(fresh.EffectiveAppSources()))

	// The legacy entry keeps the old clone directory, so stored paths work.
	writeRepoApp(t, s, "old", "repo", "myapp")
	app := s.resolveAppRef(&old, "myapp")
	require.NotNil(t, app)
	assert.Equal(t, filepath.Join("users", "old", "repo", "apps", "myapp", "myapp.star"), app.Path)
	assert.Equal(t, "myapp@repo", app.Ref())

	// Saving writes the list and keeps AppRepoURL in step for downgrades.
	require.NoError(t, saveAppSources(context.Background(), s.DB, "old", old.EffectiveAppSources()[1:]))
	old = loadUser(t, s, "old")
	assert.Equal(t, []string{"repo"}, sourceKeys(old.AppSources))
	assert.Equal(t, "https://example.com/apps.git", old.AppRepoURL)

	// An empty list survives the round trip: it is not the default.
	require.NoError(t, saveAppSources(context.Background(), s.DB, "old", data.AppSourceList{}))
	old = loadUser(t, s, "old")
	assert.NotNil(t, old.AppSources)
	assert.Empty(t, old.EffectiveAppSources())
	assert.Empty(t, old.AppRepoURL)
}

// Qualified references name the same app whatever the order of sources;
// bare IDs resolve to the first source that has the app.
func TestAppRefsStableAcrossReorder(t *testing.T) {
	s := newTestServer(t)
	s.systemAppsCache = []apps.AppMetadata{{ID: "clock", Name: "Clock", Path: "system-apps/apps/clock"}}
	user := data.User{Username: "alice", AppSources: data.AppSourceList{
		{Key: "system", Kind: data.AppSourceSystem},
		{Key: "work", Kind: data.AppSourceGit, URL: "https://example.com/work.git"},
		{Key: "home", Kind: data.AppSourceGit, URL: "https://example.com/home.git"},
	}}
	require.NoError(t, s.DB.Create(&user).Error)
	writeRepoApp(t, s, "alice", "sources/work", "clock")
	writeRepoApp(t, s, "alice", "sources/home", "clock")

	pathOf := func(u *data.User, ref string) string {
		app := s.resolveAppRef(u, ref)
		if app == nil {
			return ""
		}
		return filepath.ToSlash(app.Path)
	}
	workPath := "users/alice/sources/work/apps/clock/clock.star"
	homePath := "users/alice/sources/home/apps/clock/clock.star"

	assert.Equal(t, "system-apps/apps/clock", pathOf(&user, "clock"))
	assert.Equal(t, workPath, pathOf(&user, "clock@work"))
	assert.Equal(t, homePath, pathOf(&user, "clock@home"))

	// Move home to the top: the bare ID follows, qualified ones don't.
	user.AppSources = data.AppSourceList{user.AppSources[2], user.AppSources[0], user.AppSources[1]}
	assert.Equal(t, homePath, pathOf(&user, "clock"))
	assert.Equal(t, workPath, pathOf(&user, "clock@work"))
	assert.Equal(t, "system-apps/apps/clock", pathOf(&user, "clock@system"))

	// Remove a source: the others keep their references.
	user.AppSources = data.AppSourceList{user.AppSources[0], user.AppSources[2]}
	assert.Equal(t, workPath, pathOf(&user, "clock@work"))
	assert.Equal(t, homePath, pathOf(&user, "clock@home"))
	assert.Empty(t, pathOf(&user, "clock@system"), "a removed source no longer resolves")

	// Uploads have their own qualifier and come after sources for bare IDs.
	upload := filepath.Join(s.DataDir, "users", "alice", "apps", "mine")
	require.NoError(t, os.MkdirAll(upload, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(upload, "mine.star"), []byte("x"), 0o644))
	assert.Equal(t, "users/alice/apps/mine/mine.star", pathOf(&user, "mine"))
	assert.Equal(t, "users/alice/apps/mine/mine.star", pathOf(&user, "mine@uploads"))
}

// The push API's app_id accepts qualified references.
func TestPushAppResolvesQualifiedAppID(t *testing.T) {
	s := newTestServer(t)
	user := data.User{Username: "alice", AppSources: data.AppSourceList{
		{Key: "system", Kind: data.AppSourceSystem},
		{Key: "work", Kind: data.AppSourceGit, URL: "https://example.com/work.git"},
	}}
	require.NoError(t, s.DB.Create(&user).Error)
	writeRepoApp(t, s, "alice", "sources/work", "hello")

	app := s.resolveAppRef(&user, "hello@work")
	require.NotNil(t, app)
	src, err := s.openAppSource(user.Username, app.Path)
	require.NoError(t, err)
	require.NoError(t, src.Close())
}

// The default entry can be removed and restored, and removing it hides the
// system apps without touching the shared clone.
func TestDeleteAndRestoreSystemAppSource(t *testing.T) {
	s := newTestServer(t)
	appDir := filepath.Join(s.DataDir, "system-apps", "apps", "clock")
	require.NoError(t, os.MkdirAll(appDir, 0o755))
	s.RefreshSystemAppsCache()
	require.NoError(t, s.DB.Create(&data.User{Username: "alice"}).Error)
	require.NoError(t, s.DB.Create(&data.Device{ID: "dev1", Username: "alice"}).Error)

	rr := postAppSources(t, s, "alice", "/settings/app_sources/system/delete", nil)
	require.Equal(t, http.StatusSeeOther, rr.Code)
	user := loadUser(t, s, "alice")
	assert.Empty(t, user.EffectiveAppSources())
	assert.Nil(t, s.resolveAppRef(&user, "clock"))
	assert.DirExists(t, appDir, "the shared clone stays")

	req := newBlockedCustomAppsRequest(t, s, "alice", http.MethodGet, "/devices/dev1/addapp", nil)
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)
	assert.NotContains(t, rr.Body.String(), `id="system_app_grid"`)
	assert.Contains(t, rr.Body.String(), "You have no app sources.")

	req = newBlockedCustomAppsRequest(t, s, "alice", http.MethodGet, "/settings/content", nil)
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), `action="/settings/app_sources/restore_default"`)

	rr = postAppSources(t, s, "alice", "/settings/app_sources/restore_default", nil)
	require.Equal(t, http.StatusSeeOther, rr.Code)
	user = loadUser(t, s, "alice")
	assert.Equal(t, []string{"system"}, sourceKeys(user.EffectiveAppSources()))
	assert.NotNil(t, s.resolveAppRef(&user, "clock"))

	req = newBlockedCustomAppsRequest(t, s, "alice", http.MethodGet, "/devices/dev1/addapp", nil)
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	assert.Contains(t, rr.Body.String(), `id="system_app_grid"`)
}

// Adding clones into users/<name>/sources/<key>, lists the apps in their own
// group, and moving and deleting work on the list and the clone.
func TestAddMoveDeleteAppSource(t *testing.T) {
	s := newTestServer(t)
	s.allowLocalAppSourceURLs = true
	require.NoError(t, s.DB.Create(&data.User{Username: "alice"}).Error)
	require.NoError(t, s.DB.Create(&data.Device{ID: "dev1", Username: "alice"}).Error)
	repo := newAppsRepoWithApps(t, "hello")

	rr := postAppSources(t, s, "alice", "/settings/app_sources", url.Values{"url": {repo}})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	user := loadUser(t, s, "alice")
	list := user.EffectiveAppSources()
	require.Len(t, list, 2)
	key := list[1].Key
	assert.True(t, data.ValidAppSourceKey(key))
	assert.FileExists(t, filepath.Join(s.DataDir, "users", "alice", "sources", key, "apps", "hello", "hello.star"))

	req := newBlockedCustomAppsRequest(t, s, "alice", http.MethodGet, "/devices/dev1/addapp", nil)
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), `id="src_`+key+`_app_grid"`)
	assert.Contains(t, rr.Body.String(), `/preview/app/hello@`+key)

	// The same URL again is refused.
	rr = postAppSources(t, s, "alice", "/settings/app_sources", url.Values{"url": {repo}})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Len(t, loadUser(t, s, "alice").EffectiveAppSources(), 2)

	rr = postAppSources(t, s, "alice", "/settings/app_sources/"+key+"/move", url.Values{"direction": {"up"}})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Equal(t, []string{key, "system"}, sourceKeys(loadUser(t, s, "alice").EffectiveAppSources()))

	rr = postAppSources(t, s, "alice", "/settings/app_sources/"+key+"/refresh", nil)
	require.Equal(t, http.StatusSeeOther, rr.Code)

	rr = postAppSources(t, s, "alice", "/settings/app_sources/"+key+"/delete", nil)
	require.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Equal(t, []string{"system"}, sourceKeys(loadUser(t, s, "alice").EffectiveAppSources()))
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "alice", "sources", key))
}

// Keys in routes must be well-formed; nothing outside the user's directory
// can be named.
func TestAppSourceRoutesRejectBadKeys(t *testing.T) {
	s := newTestServer(t)
	require.NoError(t, s.DB.Create(&data.User{Username: "alice"}).Error)
	for _, key := range []string{"..", "%2e%2e", "UPPER", "a%2Fb", "-lead"} {
		rr := postAppSources(t, s, "alice", "/settings/app_sources/"+key+"/delete", nil)
		assert.NotEqual(t, http.StatusSeeOther, rr.Code, key)
	}
	rr := postAppSources(t, s, "alice", "/settings/app_sources/nope/delete", nil)
	assert.Equal(t, http.StatusNotFound, rr.Code)
}

func TestAppSourceURLRefusal(t *testing.T) {
	s := newTestServer(t)
	require.NoError(t, s.DB.Create(&data.User{Username: "alice"}).Error)
	local := newAppsRepoWithApps(t, "hello")

	for _, bad := range []string{local, "file://" + local, "ext::sh -c touch% /tmp/pwned", "../bob/repo", "C:\\repos\\apps"} {
		rr := postAppSources(t, s, "alice", "/settings/app_sources", url.Values{"url": {bad}})
		require.Equal(t, http.StatusSeeOther, rr.Code, bad)
		rr = postAppSources(t, s, "alice", "/set_user_repo", url.Values{"app_repo_url": {bad}})
		require.Equal(t, http.StatusSeeOther, rr.Code, bad)
	}
	user := loadUser(t, s, "alice")
	assert.Equal(t, []string{"system"}, sourceKeys(user.EffectiveAppSources()))
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "alice", "sources"))
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "alice", "repo"))

	// A local path stored by an earlier version is never synced.
	require.NoError(t, s.DB.Model(&data.User{}).Where("username = ?", "alice").Update("app_repo_url", local).Error)
	require.Error(t, s.refreshUserAppSources(context.Background(), "alice"))
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "alice", "repo"))

	req := newBlockedCustomAppsRequest(t, s, "alice", http.MethodGet, "/settings/content", nil)
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Body.String(), "This URL is not a remote git URL")
}

// Under BLOCK_CUSTOM_APPS, adding or refreshing git sources is refused;
// removing sources and restoring the default stay allowed.
func TestAppSourcesBlockCustomApps(t *testing.T) {
	s := newTestServer(t)
	s.Config.BlockCustomApps = true
	s.allowLocalAppSourceURLs = true
	require.NoError(t, s.DB.Create(&data.User{Username: "alice", AppRepoURL: "https://example.com/apps.git"}).Error)
	repo := newAppsRepoWithApps(t, "hello")

	rr := postAppSources(t, s, "alice", "/settings/app_sources", url.Values{"url": {repo}})
	assert.Equal(t, http.StatusForbidden, rr.Code)
	rr = postAppSources(t, s, "alice", "/settings/app_sources/repo/refresh", nil)
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.Len(t, loadUser(t, s, "alice").EffectiveAppSources(), 2)

	rr = postAppSources(t, s, "alice", "/settings/app_sources/system/delete", nil)
	assert.Equal(t, http.StatusSeeOther, rr.Code)
	rr = postAppSources(t, s, "alice", "/settings/app_sources/repo/delete", nil)
	assert.Equal(t, http.StatusSeeOther, rr.Code)
	user := loadUser(t, s, "alice")
	assert.Empty(t, user.EffectiveAppSources())
	assert.Empty(t, user.AppRepoURL)

	rr = postAppSources(t, s, "alice", "/settings/app_sources/restore_default", nil)
	assert.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Equal(t, []string{"system"}, sourceKeys(loadUser(t, s, "alice").EffectiveAppSources()))

	req := newBlockedCustomAppsRequest(t, s, "alice", http.MethodGet, "/settings/content", nil)
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)
	assert.NotContains(t, rr.Body.String(), `id="app_source_url"`)
}

// /set_user_repo manages the legacy entry; /refresh_user_repo refreshes every git source.
func TestLegacyUserRepoRoutes(t *testing.T) {
	s := newTestServer(t)
	s.allowLocalAppSourceURLs = true
	require.NoError(t, s.DB.Create(&data.User{Username: "alice"}).Error)
	repo := newAppsRepoWithApps(t, "hello")

	rr := postAppSources(t, s, "alice", "/set_user_repo", url.Values{"app_repo_url": {repo}})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	user := loadUser(t, s, "alice")
	assert.Equal(t, []string{"system", "repo"}, sourceKeys(user.EffectiveAppSources()))
	assert.Equal(t, repo, user.AppRepoURL)
	assert.FileExists(t, filepath.Join(s.DataDir, "users", "alice", "repo", "apps", "hello", "hello.star"))

	rr = postAppSources(t, s, "alice", "/refresh_user_repo", nil)
	require.Equal(t, http.StatusSeeOther, rr.Code)

	rr = postAppSources(t, s, "alice", "/set_user_repo", url.Values{"app_repo_url": {""}})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	user = loadUser(t, s, "alice")
	assert.Equal(t, []string{"system"}, sourceKeys(user.EffectiveAppSources()))
	assert.Empty(t, user.AppRepoURL)
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "alice", "repo"))
}

func importUserConfig(t *testing.T, s *Server, username string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	jsonData, err := json.Marshal(payload)
	require.NoError(t, err)
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", "config.json")
	require.NoError(t, err)
	_, err = part.Write(jsonData)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, "/import_user_config", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	user := loadUser(t, s, username)
	req = req.WithContext(context.WithValue(req.Context(), userContextKey, &user))
	rr := httptest.NewRecorder()
	s.handleImportUserConfig(rr, req)
	return rr
}

func TestImportUserConfigAppSources(t *testing.T) {
	s := newTestServer(t)
	require.NoError(t, s.DB.Create(&data.User{Username: "alice"}).Error)

	// A config from an earlier version: the single repo becomes the legacy entry.
	rr := importUserConfig(t, s, "alice", map[string]any{"username": "alice", "app_repo_url": "https://example.com/old.git"})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Equal(t, []string{"system", "repo"}, sourceKeys(loadUser(t, s, "alice").EffectiveAppSources()))

	// A current config carries the list, including a removed default.
	list := []map[string]string{{"key": "mine", "kind": "git", "url": "git@github.com:me/apps.git"}}
	rr = importUserConfig(t, s, "alice", map[string]any{"username": "alice", "app_sources": list})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	user := loadUser(t, s, "alice")
	assert.Equal(t, []string{"mine"}, sourceKeys(user.EffectiveAppSources()))
	assert.Empty(t, user.AppRepoURL)

	// Invalid lists are refused and change nothing.
	for name, bad := range map[string][]map[string]string{
		"traversing key": {{"key": "../bob", "kind": "git", "url": "https://example.com/a.git"}},
		"local url":      {{"key": "a", "kind": "git", "url": "/srv/tronbyt/users/bob/repo"}},
		"file url":       {{"key": "a", "kind": "git", "url": "file:///etc"}},
		"ext transport":  {{"key": "a", "kind": "git", "url": "ext::sh -c id"}},
		"duplicate key":  {{"key": "a", "kind": "git", "url": "https://example.com/a.git"}, {"key": "a", "kind": "git", "url": "https://example.com/b.git"}},
		"system url":     {{"key": "system", "kind": "system", "url": "https://example.com/a.git"}},
		"unknown kind":   {{"key": "a", "kind": "svn", "url": "https://example.com/a"}},
	} {
		rr = importUserConfig(t, s, "alice", map[string]any{"username": "alice", "app_sources": bad})
		require.Equal(t, http.StatusSeeOther, rr.Code, name)
		assert.Equal(t, []string{"mine"}, sourceKeys(loadUser(t, s, "alice").EffectiveAppSources()), name)
	}

	// Export carries the list explicitly, even for a never-configured user.
	require.NoError(t, s.DB.Create(&data.User{Username: "bob", APIKey: "bob-key"}).Error)
	req := newBlockedCustomAppsRequest(t, s, "bob", http.MethodGet, "/export_user_config", nil)
	rr = httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)
	var exported data.User
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &exported))
	assert.Equal(t, []string{"system"}, sourceKeys(exported.AppSources))
}

// Without the custom apps privilege an import can't add git sources.
func TestImportUserConfigAppSourcesBlocked(t *testing.T) {
	s := newTestServer(t)
	s.Config.BlockCustomApps = true
	require.NoError(t, s.DB.Create(&data.User{Username: "alice", AppRepoURL: "https://example.com/mine.git"}).Error)

	list := []map[string]string{
		{"key": "system", "kind": "system"},
		{"key": "evil", "kind": "git", "url": "https://example.com/evil.git"},
	}
	rr := importUserConfig(t, s, "alice", map[string]any{"username": "alice", "app_sources": list})
	require.Equal(t, http.StatusSeeOther, rr.Code)
	user := loadUser(t, s, "alice")
	assert.Equal(t, []string{"system", "repo"}, sourceKeys(user.EffectiveAppSources()), "imported git sources dropped, current ones kept")
}

func TestDeriveAppSourceKey(t *testing.T) {
	list := data.AppSourceList{{Key: "system", Kind: data.AppSourceSystem}, {Key: "apps", Kind: data.AppSourceGit, URL: "x"}}
	for raw, want := range map[string]string{
		"https://github.com/me/My.Apps.git":           "my-apps",
		"git@github.com:me/apps.git":                  "apps-2",
		"https://example.com/system.git":              "system-2",
		"https://example.com/repo.git#dev":            "repo-2",
		"https://example.com/uploads":                 "uploads-2",
		"https://example.com/%2e%2e":                  "2e-2e",
		"ssh://host/a-very-long-repository-name-here": "a-very-long-repository-n",
	} {
		got := deriveAppSourceKey(raw, list)
		assert.Equal(t, want, got, raw)
		assert.True(t, data.ValidAppSourceKey(got), raw)
	}
}

func TestAppSourceLabelHidesCredentials(t *testing.T) {
	assert.Equal(t, "github.com/me/apps", appSourceLabel("https://me:token@github.com/me/apps.git"))
	assert.Equal(t, "github.com/me/apps (dev)", appSourceLabel("git@github.com:me/apps.git#dev"))
}

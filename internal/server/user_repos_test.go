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

	"tronbyt-server/internal/data"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewAppRepoID(t *testing.T) {
	existing := data.AppRepoList{{ID: "apps", URL: "x"}}
	tests := map[string]string{
		"https://github.com/me/Tronbyt_Apps.git":   "tronbyt-apps",
		"https://github.com/me/tronbyt-apps/":      "tronbyt-apps",
		"git@github.com:me/apps.git":               "apps-2", // "apps" is taken
		"https://github.com/me/apps.git#feature/x": "apps-feature-x",
		"https://github.com/me/repo.git":           "repo-2", // the legacy ID is reserved
		"https://example.com/":                     "example-com",
		"https://example.com/%%%.git":              "apps-2",
		"https://example.com/" + "a-very-long-repository-name-that-goes-on-and-on-forever.git": "a-very-long-repository-name-that-goes-on-and-on-fo",
	}
	for in, want := range tests {
		got := newAppRepoID(in, existing)
		assert.Equal(t, want, got, in)
		assert.True(t, data.ValidAppRepoID(got), got)
	}
}

func postRepoForm(t *testing.T, s *Server, username, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := newBlockedCustomAppsRequest(t, s, username, http.MethodPost, target, form)
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	return rr
}

func loadTestUser(t *testing.T, s *Server, username string) data.User {
	t.Helper()
	var u data.User
	require.NoError(t, s.DB.First(&u, "username = ?", username).Error)
	return u
}

func TestAddAndDeleteUserRepo(t *testing.T) {
	s := newTestServer(t)
	allowLocalRepoURLs(s)
	legacyURL := newAppsSourceRepo(t)
	user := data.User{Username: "u", APIKey: "k", AppRepoURL: legacyURL}
	require.NoError(t, s.DB.Create(&user).Error)

	repoURL := newAppsSourceRepo(t)
	rr := postRepoForm(t, s, "u", "/settings/repos", url.Values{"url": {repoURL}})
	require.Equal(t, http.StatusSeeOther, rr.Code)

	got := loadTestUser(t, s, "u")
	assert.Empty(t, got.AppRepoURL, "the legacy repo moves into the list")
	require.Len(t, got.AppRepos, 2)
	assert.Equal(t, data.AppRepo{ID: data.LegacyAppRepoID, URL: legacyURL}, got.AppRepos[0])
	added := got.AppRepos[1]
	assert.Equal(t, repoURL, added.URL)
	assert.DirExists(t, filepath.Join(s.userRepoPath("u", added.ID), ".git"))

	// Adding the same URL again changes nothing.
	postRepoForm(t, s, "u", "/settings/repos", url.Values{"url": {repoURL}})
	assert.Len(t, loadTestUser(t, s, "u").AppRepos, 2)

	// Refresh by ID works; an unknown ID is a 404.
	rr = postRepoForm(t, s, "u", "/settings/repos/"+added.ID+"/refresh", nil)
	assert.Equal(t, http.StatusSeeOther, rr.Code)
	rr = postRepoForm(t, s, "u", "/settings/repos/nope/refresh", nil)
	assert.Equal(t, http.StatusNotFound, rr.Code)

	rr = postRepoForm(t, s, "u", "/settings/repos/"+added.ID+"/delete", nil)
	require.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Equal(t, data.AppRepoList{{ID: data.LegacyAppRepoID, URL: legacyURL}}, loadTestUser(t, s, "u").AppRepos)
	assert.NoDirExists(t, s.userRepoPath("u", added.ID))
}

func TestAddUserRepoCloneFailureStoresNothing(t *testing.T) {
	s := newTestServer(t)
	allowLocalRepoURLs(s)
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k"}).Error)

	missing := filepath.Join(t.TempDir(), "does-not-exist")
	rr := postRepoForm(t, s, "u", "/settings/repos", url.Values{"url": {missing}})
	require.Equal(t, http.StatusSeeOther, rr.Code)

	assert.Empty(t, loadTestRepos(t, s, "u"))
	entries, _ := os.ReadDir(filepath.Join(s.DataDir, "users", "u", "repos"))
	assert.Empty(t, entries, "a failed clone leaves no directory behind")
}

func TestAddUserRepoLimit(t *testing.T) {
	s := newTestServer(t)
	allowLocalRepoURLs(s)
	s.Config.MaxUserAppRepos = 1
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k", AppRepoURL: "https://example.com/a.git"}).Error)

	postRepoForm(t, s, "u", "/settings/repos", url.Values{"url": {newAppsSourceRepo(t)}})
	assert.Len(t, loadTestRepos(t, s, "u"), 1)
}

func TestSetUserRepoOnlyTouchesLegacyRepo(t *testing.T) {
	s := newTestServer(t)
	allowLocalRepoURLs(s)
	other := data.AppRepo{ID: "other", URL: "https://example.com/other.git"}
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k", AppRepos: data.AppRepoList{other}}).Error)

	legacyURL := newAppsSourceRepo(t)
	postRepoForm(t, s, "u", "/set_user_repo", url.Values{"app_repo_url": {legacyURL}})
	assert.Equal(t, data.AppRepoList{{ID: data.LegacyAppRepoID, URL: legacyURL}, other}, loadTestUser(t, s, "u").AppRepos)
	assert.DirExists(t, filepath.Join(s.DataDir, "users", "u", "repo", ".git"))

	postRepoForm(t, s, "u", "/set_user_repo", url.Values{"app_repo_url": {""}})
	assert.Equal(t, data.AppRepoList{other}, loadTestUser(t, s, "u").AppRepos)
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "u", "repo"))
}

func TestBlockCustomAppsAllowsRepoDeleteByID(t *testing.T) {
	s := newTestServer(t)
	s.Config.BlockCustomApps = true
	repo := data.AppRepo{ID: "apps", URL: "https://example.com/apps.git"}
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k", AppRepos: data.AppRepoList{repo}}).Error)

	rr := postRepoForm(t, s, "u", "/settings/repos/apps/delete", nil)
	assert.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Empty(t, loadTestRepos(t, s, "u"))
}

func TestSettingsContentListsRepos(t *testing.T) {
	s := newTestServer(t)
	repos := data.AppRepoList{{ID: "first", URL: "https://example.com/first.git"}, {ID: "second", URL: "https://example.com/second.git"}}
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k", AppRepos: repos}).Error)

	req := newBlockedCustomAppsRequest(t, s, "u", http.MethodGet, "/settings/content", nil)
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()
	for _, r := range repos {
		assert.Contains(t, body, r.URL)
		assert.Contains(t, body, "/settings/repos/"+r.ID+"/delete")
	}
	assert.Contains(t, body, `action="/settings/repos"`)
}

func loadTestRepos(t *testing.T, s *Server, username string) data.AppRepoList {
	t.Helper()
	u := loadTestUser(t, s, username)
	return u.CustomAppRepos()
}

// allowLocalRepoURLs lets s clone the local-path repos tests create.
func allowLocalRepoURLs(s *Server) {
	s.checkRepoURLHook = func(string) error { return nil }
}

func TestAddUserRepoRejectsLocalURLs(t *testing.T) {
	s := newTestServer(t)
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k"}).Error)
	local := newAppsSourceRepo(t)

	for _, u := range []string{local, "file://" + local} {
		rr := postRepoForm(t, s, "u", "/settings/repos", url.Values{"url": {u}})
		require.Equal(t, http.StatusSeeOther, rr.Code, u)
	}
	assert.Empty(t, loadTestRepos(t, s, "u"))
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "u", "repos"))

	postRepoForm(t, s, "u", "/set_user_repo", url.Values{"app_repo_url": {local}})
	assert.Empty(t, loadTestRepos(t, s, "u"))
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "u", "repo"))
}

func TestSyncRefusesStoredLocalURL(t *testing.T) {
	// A URL stored by an earlier version was never checked.
	s := newTestServer(t)
	local := newAppsSourceRepo(t)
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k", AppRepoURL: local}).Error)

	s.refreshAllCustomAppsRepos()
	postRepoForm(t, s, "u", "/refresh_user_repo", nil)
	postRepoForm(t, s, "u", "/settings/repos/repo/refresh", nil)
	assert.NoDirExists(t, filepath.Join(s.DataDir, "users", "u", "repo"))
}

func TestRefreshAllCustomAppsReposRespectsBlock(t *testing.T) {
	s := newTestServer(t)
	allowLocalRepoURLs(s)
	s.Config.BlockCustomApps = true
	src := newAppsSourceRepo(t)
	require.NoError(t, s.DB.Create(&data.User{Username: "plain", APIKey: "k1", AppRepos: data.AppRepoList{{ID: "apps", URL: src}}}).Error)
	require.NoError(t, s.DB.Create(&data.User{Username: "admin", APIKey: "k2", IsAdmin: true, AppRepos: data.AppRepoList{{ID: "apps", URL: src}}}).Error)

	s.refreshAllCustomAppsRepos()
	assert.NoDirExists(t, s.userRepoPath("plain", "apps"))
	assert.DirExists(t, filepath.Join(s.userRepoPath("admin", "apps"), ".git"))
}

func TestSetUserRepoFailedCloneKeepsList(t *testing.T) {
	s := newTestServer(t)
	allowLocalRepoURLs(s)
	legacy := newAppsSourceRepo(t)
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k", AppRepoURL: legacy}).Error)
	postRepoForm(t, s, "u", "/refresh_user_repo", nil)
	require.DirExists(t, filepath.Join(s.DataDir, "users", "u", "repo", ".git"))

	postRepoForm(t, s, "u", "/set_user_repo", url.Values{"app_repo_url": {filepath.Join(t.TempDir(), "missing")}})
	assert.Equal(t, data.AppRepoList{{ID: data.LegacyAppRepoID, URL: legacy}}, loadTestRepos(t, s, "u"))
	assert.DirExists(t, filepath.Join(s.DataDir, "users", "u", "repo", ".git"), "the old clone survives")
}

func importTestConfig(t *testing.T, s *Server, username string, cfg data.User) {
	t.Helper()
	jsonData, err := json.Marshal(cfg)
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
	user := loadTestUser(t, s, username)
	req = req.WithContext(context.WithValue(req.Context(), userContextKey, &user))
	rr := httptest.NewRecorder()
	s.handleImportUserConfig(rr, req)
	require.Equal(t, http.StatusSeeOther, rr.Code)
}

func TestImportUserConfigRepos(t *testing.T) {
	s := newTestServer(t)
	allowLocalRepoURLs(s)
	keep := data.AppRepo{ID: "keep", URL: newAppsSourceRepo(t)}
	gone := data.AppRepo{ID: "gone", URL: newAppsSourceRepo(t)}
	moved := data.AppRepo{ID: "moved", URL: newAppsSourceRepo(t)}
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k", AppRepos: data.AppRepoList{keep, gone, moved}}).Error)
	for _, r := range []data.AppRepo{keep, gone, moved} {
		require.NoError(t, s.syncUserRepo(context.Background(), "u", r))
	}

	// A legacy AppRepoURL in the file moves into the list.
	movedElsewhere := data.AppRepo{ID: "moved", URL: "https://example.com/elsewhere.git"}
	importTestConfig(t, s, "u", data.User{Username: "u", AppRepoURL: "https://example.com/legacy.git", AppRepos: data.AppRepoList{keep, movedElsewhere}})

	got := loadTestUser(t, s, "u")
	assert.Empty(t, got.AppRepoURL)
	assert.Equal(t, data.AppRepoList{{ID: data.LegacyAppRepoID, URL: "https://example.com/legacy.git"}, keep, movedElsewhere}, got.AppRepos)
	assert.DirExists(t, s.userRepoPath("u", "keep"), "an unchanged repo keeps its clone")
	assert.NoDirExists(t, s.userRepoPath("u", "gone"), "a dropped repo's clone is removed")
	assert.NoDirExists(t, s.userRepoPath("u", "moved"), "a clone of the old URL is removed")
}

func TestImportUserConfigRejectsBadRepos(t *testing.T) {
	s := newTestServer(t)
	orig := data.AppRepoList{{ID: "apps", URL: "https://example.com/apps.git"}}
	require.NoError(t, s.DB.Create(&data.User{Username: "u", APIKey: "k", AppRepos: orig}).Error)

	for name, repos := range map[string]data.AppRepoList{
		"local path": {{ID: "x", URL: "/data/users/alice/repos/private"}},
		"file url":   {{ID: "x", URL: "file:///data/users/alice/repo"}},
		"bad id":     {{ID: "../alice", URL: "https://example.com/a.git"}},
	} {
		importTestConfig(t, s, "u", data.User{Username: "u", AppRepos: repos})
		assert.Equal(t, orig, loadTestRepos(t, s, "u"), name)
	}
	importTestConfig(t, s, "u", data.User{Username: "u", AppRepoURL: "/data/users/alice/repo"})
	assert.Equal(t, orig, loadTestRepos(t, s, "u"), "legacy field")
}

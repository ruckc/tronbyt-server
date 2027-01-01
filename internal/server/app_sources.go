package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tronbyt-server/internal/apps"
	"tronbyt-server/internal/data"
	"tronbyt-server/internal/gitutils"

	"gorm.io/gorm"
)

// appSourceSyncTimeout bounds one clone or fetch of a user's app source.
const appSourceSyncTimeout = 5 * time.Minute

const appSourcesSettingsURL = "/settings/content"

// lockAppSources serialises changes to username's app source list and the
// clones behind it. It returns the unlock function.
func (s *Server) lockAppSources(username string) func() {
	v, _ := s.appSourceLocks.LoadOrStore(username, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// checkAppSourceURL accepts only remote git URLs (see gitutils.ValidateRemoteURL).
// Tests may allow local paths with allowLocalAppSourceURLs.
func (s *Server) checkAppSourceURL(raw string) error {
	if s.allowLocalAppSourceURLs && raw != "" {
		return nil
	}
	return gitutils.ValidateRemoteURL(raw)
}

// appSourceRepoDir is a git source's clone directory relative to
// users/<name>. The legacy entry keeps the directory of earlier versions so
// installed apps' stored paths (users/<name>/repo/apps/...) keep working.
func appSourceRepoDir(src data.AppSource) string {
	if src.Key == data.LegacyAppSourceKey {
		return "repo"
	}
	return path.Join("sources", src.Key)
}

// appSourceDir returns the absolute clone directory of a git source.
func (s *Server) appSourceDir(username string, src data.AppSource) (string, error) {
	if src.Kind != data.AppSourceGit || !data.ValidAppSourceKey(src.Key) || !isSinglePathComponent(username) {
		return "", fmt.Errorf("invalid app source %q", src.Key)
	}
	return filepath.Join(s.DataDir, "users", username, filepath.FromSlash(appSourceRepoDir(src))), nil
}

// loadAppSources reads the user's current list from the database. Callers
// that change the list hold lockAppSources, so the request's copy of the user
// may be stale.
func (s *Server) loadAppSources(ctx context.Context, username string) (data.AppSourceList, error) {
	user, err := gorm.G[data.User](s.DB).Where("username = ?", username).First(ctx)
	if err != nil {
		return nil, err
	}
	return user.EffectiveAppSources(), nil
}

// saveAppSources stores list as the user's app sources. AppRepoURL mirrors
// the legacy entry's URL, so a downgraded server still finds that repo.
func saveAppSources(ctx context.Context, db *gorm.DB, username string, list data.AppSourceList) error {
	if list == nil {
		list = data.AppSourceList{}
	}
	if err := list.Validate(); err != nil {
		return err
	}
	legacy, _, _ := list.Find(data.LegacyAppSourceKey)
	_, err := gorm.G[data.User](db).Where("username = ?", username).
		Select("AppSources", "AppRepoURL").
		Updates(ctx, data.User{AppSources: list, AppRepoURL: legacy.URL})
	return err
}

// syncAppSource clones or updates a git source, bounded by appSourceSyncTimeout.
// URLs are checked here too, because earlier versions stored any URL.
func (s *Server) syncAppSource(ctx context.Context, username string, src data.AppSource) error {
	if err := s.checkAppSourceURL(src.URL); err != nil {
		return err
	}
	dir, err := s.appSourceDir(username, src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return fmt.Errorf("creating app source directory: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, appSourceSyncTimeout)
	defer cancel()
	return gitutils.EnsureRepoContext(ctx, dir, src.URL, s.Config.GitHubToken, true, s.Config.MaxRepoSize())
}

// removeAppSourceClone deletes a git source's clone.
func (s *Server) removeAppSourceClone(username string, src data.AppSource) error {
	if src.Kind != data.AppSourceGit {
		return nil
	}
	dir, err := s.appSourceDir(username, src)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// reservedDerivedKeys are never picked for a new source: "system" and
// "uploads" have other meanings, and "repo" is the legacy entry that
// /set_user_repo manages.
var reservedDerivedKeys = map[string]bool{
	data.SystemAppSourceKey:  true,
	data.UploadsAppSourceKey: true,
	data.LegacyAppSourceKey:  true,
}

// deriveAppSourceKey makes a key for a new source from its URL's last path
// component ("https://github.com/me/my-apps.git" gives "my-apps"), unique
// within list.
func deriveAppSourceKey(rawURL string, list data.AppSourceList) string {
	u, _, _ := strings.Cut(rawURL, "#")
	u = strings.TrimRight(u, "/")
	base := strings.TrimSuffix(strings.ToLower(u[strings.LastIndexAny(u, "/:")+1:]), ".git")
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	key := strings.Trim(b.String(), "-_")
	if len(key) > 24 {
		key = strings.Trim(key[:24], "-_")
	}
	if key == "" {
		key = "apps"
	}
	candidate := key
	for n := 2; ; n++ {
		if _, _, taken := list.Find(candidate); !taken && !reservedDerivedKeys[candidate] {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", key, n)
	}
}

// appSourceLabel is a display name for a git URL without credentials:
// host and path, without a .git suffix.
func appSourceLabel(raw string) string {
	u, branch, _ := strings.Cut(raw, "#")
	label := u
	if parsed, err := url.Parse(u); err == nil && parsed.Host != "" {
		label = parsed.Host + parsed.Path
	} else if _, rest, ok := strings.Cut(u, "@"); ok {
		label = strings.Replace(rest, ":", "/", 1)
	}
	label = strings.TrimSuffix(strings.TrimSuffix(label, "/"), ".git")
	if branch != "" {
		label += " (" + branch + ")"
	}
	return label
}

// appsInSource lists the apps of one source, each tagged with the source key.
func (s *Server) appsInSource(username string, src data.AppSource) []apps.AppMetadata {
	var list []apps.AppMetadata
	switch src.Kind {
	case data.AppSourceSystem:
		list = s.ListSystemApps()
	case data.AppSourceGit:
		if !data.ValidAppSourceKey(src.Key) || !isSinglePathComponent(username) {
			return nil
		}
		list = apps.ListRepoApps(s.DataDir, username, appSourceRepoDir(src))
	}
	for i := range list {
		list[i].Source = src.Key
	}
	return list
}

// listUploadedApps lists the user's uploaded apps, tagged with the uploads key.
func (s *Server) listUploadedApps(username string) []apps.AppMetadata {
	if !isSinglePathComponent(username) {
		return nil
	}
	list := apps.ListUploadedApps(s.DataDir, username)
	for i := range list {
		list[i].Source = data.UploadsAppSourceKey
	}
	return list
}

func findAppByID(list []apps.AppMetadata, id string) *apps.AppMetadata {
	for i := range list {
		if list[i].ID == id {
			found := list[i]
			return &found
		}
	}
	return nil
}

// resolveAppRef finds an app by reference among the user's sources and
// uploads. A qualified reference (clock@system, myapp@uploads) looks only in
// that source, so it's stable however the list changes. A bare ID, which is
// what earlier versions and API clients send, resolves to the first source in
// list order that has it, then to uploaded apps.
func (s *Server) resolveAppRef(user *data.User, ref string) *apps.AppMetadata {
	if user == nil || ref == "" {
		return nil
	}
	sources := user.EffectiveAppSources()
	if id, key, ok := apps.SplitAppRef(ref); ok {
		if key == data.UploadsAppSourceKey {
			return findAppByID(s.listUploadedApps(user.Username), id)
		}
		if src, _, found := sources.Find(key); found {
			return findAppByID(s.appsInSource(user.Username, src), id)
		}
		// Not one of the user's sources: treat the whole string as a bare ID.
	}
	for _, src := range sources {
		if app := findAppByID(s.appsInSource(user.Username, src), ref); app != nil {
			return app
		}
	}
	return findAppByID(s.listUploadedApps(user.Username), ref)
}

// userRepoDirs lists the clone directories of the user's git sources,
// relative to users/<name>.
func (s *Server) userRepoDirs(ctx context.Context, username string) []string {
	if s.DB == nil {
		return nil
	}
	sources, err := s.loadAppSources(ctx, username)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, src := range sources {
		if src.Kind == data.AppSourceGit && data.ValidAppSourceKey(src.Key) {
			dirs = append(dirs, appSourceRepoDir(src))
		}
	}
	return dirs
}

// AppSourceRow is one row of the app sources list on the settings page.
type AppSourceRow struct {
	Key      string
	IsSystem bool
	Label    string
	Info     *gitutils.RepoInfo
	First    bool
	Last     bool
	// Refused is set for a URL stored by an earlier version that isn't a
	// remote URL; it's never synced.
	Refused bool
}

func (s *Server) appSourceRows(user *data.User, systemRepoInfo *gitutils.RepoInfo) []AppSourceRow {
	sources := user.EffectiveAppSources()
	rows := make([]AppSourceRow, 0, len(sources))
	for i, src := range sources {
		row := AppSourceRow{Key: src.Key, First: i == 0, Last: i == len(sources)-1}
		if src.Kind == data.AppSourceSystem {
			row.IsSystem = true
			row.Info = systemRepoInfo
		} else {
			row.Label = appSourceLabel(src.URL)
			row.Refused = s.checkAppSourceURL(src.URL) != nil
			if dir, err := s.appSourceDir(user.Username, src); err == nil {
				if _, err := os.Stat(dir); err == nil {
					if info, err := gitutils.GetRepoInfo(dir, src.URL); err == nil {
						row.Info = info
					} else {
						slog.Warn("Failed to read app source repo info", "user", user.Username, "source", src.Key, "error", err)
					}
				}
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// appSourceFromPath reads and checks the {key} path value.
func appSourceKeyFromPath(r *http.Request) (string, bool) {
	key := r.PathValue("key")
	return key, data.ValidAppSourceKey(key)
}

// handleAddAppSource adds a git repository to the end of the user's list.
// It's a custom apps privilege (the route requires customAppsAllowed).
func (s *Server) handleAddAppSource(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	rawURL := strings.TrimSpace(r.FormValue("url"))
	if err := s.checkAppSourceURL(rawURL); err != nil {
		slog.Warn("Refused app source URL", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Only remote git URLs can be added: https, ssh, git or user@host:path.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	ctx := context.WithoutCancel(r.Context())

	unlock := s.lockAppSources(user.Username)
	defer unlock()

	sources, err := s.loadAppSources(ctx, user.Username)
	if err != nil {
		slog.Error("Failed to load app sources", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	if len(sources) >= data.MaxAppSources {
		s.flashAndRedirect(w, r, "You have reached the maximum number of app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	for _, src := range sources {
		if src.Kind == data.AppSourceGit && src.URL == rawURL {
			s.flashAndRedirect(w, r, "This repository is already one of your app sources.", appSourcesSettingsURL, http.StatusSeeOther)
			return
		}
	}

	src := data.AppSource{Key: deriveAppSourceKey(rawURL, sources), Kind: data.AppSourceGit, URL: rawURL}
	// The key is new, so anything in its directory is a leftover.
	if err := s.removeAppSourceClone(user.Username, src); err != nil {
		slog.Error("Failed to clear app source directory", "user", user.Username, "error", err)
	}
	if err := s.syncAppSource(ctx, user.Username, src); err != nil {
		slog.Error("Failed to clone app source", "user", user.Username, "error", err)
		_ = s.removeAppSourceClone(user.Username, src)
		s.flashAndRedirect(w, r, "Failed to download the repository. Check the URL and the server logs.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	if err := saveAppSources(ctx, s.DB, user.Username, append(sources, src)); err != nil {
		slog.Error("Failed to save app sources", "user", user.Username, "error", err)
		_ = s.removeAppSourceClone(user.Username, src)
		s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	s.flashAndRedirect(w, r, "App source added.", appSourcesSettingsURL, http.StatusSeeOther)
}

// handleRefreshAppSource re-pulls one git source.
func (s *Server) handleRefreshAppSource(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	key, ok := appSourceKeyFromPath(r)
	if !ok {
		http.Error(w, "Invalid app source", http.StatusBadRequest)
		return
	}
	ctx := context.WithoutCancel(r.Context())

	unlock := s.lockAppSources(user.Username)
	defer unlock()

	sources, err := s.loadAppSources(ctx, user.Username)
	if err != nil {
		slog.Error("Failed to load app sources", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	src, _, found := sources.Find(key)
	if !found || src.Kind != data.AppSourceGit {
		http.Error(w, "App source not found", http.StatusNotFound)
		return
	}
	if err := s.syncAppSource(ctx, user.Username, src); err != nil {
		slog.Error("Failed to refresh app source", "user", user.Username, "source", key, "error", err)
		s.flashAndRedirect(w, r, "Failed to refresh the repository. Check the server logs.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	s.flashAndRedirect(w, r, "Repository refreshed.", appSourcesSettingsURL, http.StatusSeeOther)
}

// handleDeleteAppSource removes one entry, the default system entry included.
// It stays allowed under BLOCK_CUSTOM_APPS so users can clean up. A git
// source's clone is deleted, so apps installed from it stop rendering; the
// system clone is shared and stays.
func (s *Server) handleDeleteAppSource(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	key, ok := appSourceKeyFromPath(r)
	if !ok {
		http.Error(w, "Invalid app source", http.StatusBadRequest)
		return
	}
	ctx := context.WithoutCancel(r.Context())

	unlock := s.lockAppSources(user.Username)
	defer unlock()

	sources, err := s.loadAppSources(ctx, user.Username)
	if err != nil {
		slog.Error("Failed to load app sources", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	src, i, found := sources.Find(key)
	if !found {
		http.Error(w, "App source not found", http.StatusNotFound)
		return
	}
	if err := saveAppSources(ctx, s.DB, user.Username, append(sources[:i:i], sources[i+1:]...)); err != nil {
		slog.Error("Failed to save app sources", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	if err := s.removeAppSourceClone(user.Username, src); err != nil {
		slog.Error("Failed to remove app source clone", "user", user.Username, "source", key, "error", err)
	}
	s.flashAndRedirect(w, r, "App source removed.", appSourcesSettingsURL, http.StatusSeeOther)
}

// handleMoveAppSource moves an entry one place up or down.
func (s *Server) handleMoveAppSource(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	key, ok := appSourceKeyFromPath(r)
	if !ok {
		http.Error(w, "Invalid app source", http.StatusBadRequest)
		return
	}
	var delta int
	switch r.FormValue("direction") {
	case "up":
		delta = -1
	case "down":
		delta = 1
	default:
		http.Error(w, "Invalid direction", http.StatusBadRequest)
		return
	}
	ctx := context.WithoutCancel(r.Context())

	unlock := s.lockAppSources(user.Username)
	defer unlock()

	sources, err := s.loadAppSources(ctx, user.Username)
	if err != nil {
		slog.Error("Failed to load app sources", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	_, i, found := sources.Find(key)
	if !found {
		http.Error(w, "App source not found", http.StatusNotFound)
		return
	}
	j := i + delta
	if j < 0 || j >= len(sources) {
		http.Redirect(w, r, appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	sources[i], sources[j] = sources[j], sources[i]
	if err := saveAppSources(ctx, s.DB, user.Username, sources); err != nil {
		slog.Error("Failed to save app sources", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, appSourcesSettingsURL, http.StatusSeeOther)
}

// handleRestoreDefaultAppSource puts the system entry back at the top of the
// list. It isn't a custom apps privilege.
func (s *Server) handleRestoreDefaultAppSource(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	ctx := context.WithoutCancel(r.Context())

	unlock := s.lockAppSources(user.Username)
	defer unlock()

	sources, err := s.loadAppSources(ctx, user.Username)
	if err != nil {
		slog.Error("Failed to load app sources", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	if !sources.HasSystem() {
		if len(sources) >= data.MaxAppSources {
			s.flashAndRedirect(w, r, "You have reached the maximum number of app sources.", appSourcesSettingsURL, http.StatusSeeOther)
			return
		}
		sources = append(data.AppSourceList{{Key: data.SystemAppSourceKey, Kind: data.AppSourceSystem}}, sources...)
		if err := saveAppSources(ctx, s.DB, user.Username, sources); err != nil {
			slog.Error("Failed to save app sources", "user", user.Username, "error", err)
			s.flashAndRedirect(w, r, "Failed to update app sources.", appSourcesSettingsURL, http.StatusSeeOther)
			return
		}
	}
	s.flashAndRedirect(w, r, "System apps restored.", appSourcesSettingsURL, http.StatusSeeOther)
}

// handleSetUserRepo is the route of earlier versions for the single custom
// repo. It now manages the legacy entry ("repo") of the list: a URL adds or
// replaces it, an empty URL removes it (allowed under BLOCK_CUSTOM_APPS).
func (s *Server) handleSetUserRepo(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)

	repoURL := strings.TrimSpace(r.FormValue("app_repo_url"))
	// Removing an existing repo is still allowed so users can clean up.
	if repoURL != "" && !s.customAppsAllowed(user) {
		http.Error(w, "Custom apps are disabled on this server", http.StatusForbidden)
		return
	}
	if repoURL != "" {
		if err := s.checkAppSourceURL(repoURL); err != nil {
			slog.Warn("Refused user repo URL", "user", user.Username, "error", err)
			s.flashAndRedirect(w, r, "Only remote git URLs can be added: https, ssh, git or user@host:path.", appSourcesSettingsURL, http.StatusSeeOther)
			return
		}
	}
	ctx := context.WithoutCancel(r.Context())

	unlock := s.lockAppSources(user.Username)
	defer unlock()

	sources, err := s.loadAppSources(ctx, user.Username)
	if err != nil {
		slog.Error("Failed to load app sources", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update repository URL.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	old, i, found := sources.Find(data.LegacyAppSourceKey)

	if repoURL == "" {
		if found {
			if err := saveAppSources(ctx, s.DB, user.Username, append(sources[:i:i], sources[i+1:]...)); err != nil {
				slog.Error("Failed to save app sources", "user", user.Username, "error", err)
				s.flashAndRedirect(w, r, "Failed to update repository URL.", appSourcesSettingsURL, http.StatusSeeOther)
				return
			}
			if err := s.removeAppSourceClone(user.Username, old); err != nil {
				slog.Error("Failed to remove user repo directory", "error", err)
				s.flashAndRedirect(w, r, "Failed to remove user repository. Check server logs.", appSourcesSettingsURL, http.StatusSeeOther)
				return
			}
		}
		s.flashAndRedirect(w, r, "User repository updated successfully.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}

	if !found && len(sources) >= data.MaxAppSources {
		s.flashAndRedirect(w, r, "You have reached the maximum number of app sources.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	src := data.AppSource{Key: data.LegacyAppSourceKey, Kind: data.AppSourceGit, URL: repoURL}
	// EnsureRepo re-clones when the URL changed, keeping the old clone until
	// the new one succeeds.
	if err := s.syncAppSource(ctx, user.Username, src); err != nil {
		slog.Error("Failed to sync user repo", "error", err)
		if !found {
			_ = s.removeAppSourceClone(user.Username, src)
		}
		s.flashAndRedirect(w, r, "Failed to sync user repository. Check server logs.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	if found {
		sources[i] = src
	} else {
		sources = append(sources, src)
	}
	if err := saveAppSources(ctx, s.DB, user.Username, sources); err != nil {
		slog.Error("Failed to update user repo URL", "error", err)
		s.flashAndRedirect(w, r, "Failed to update repository URL.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	s.flashAndRedirect(w, r, "User repository updated successfully.", appSourcesSettingsURL, http.StatusSeeOther)
}

// handleRefreshUserRepo is the route of earlier versions for refreshing the
// custom repo. It now refreshes every git source in the user's list.
func (s *Server) handleRefreshUserRepo(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	if err := s.refreshUserAppSources(context.WithoutCancel(r.Context()), user.Username); err != nil {
		slog.Error("Failed to refresh user repo", "error", err)
		s.flashAndRedirect(w, r, "Failed to refresh user repository. Check server logs.", appSourcesSettingsURL, http.StatusSeeOther)
		return
	}
	s.flashAndRedirect(w, r, "User repository refreshed successfully.", appSourcesSettingsURL, http.StatusSeeOther)
}

// refreshUserAppSources syncs every git source of one user. A failing source
// doesn't stop the others; the errors are joined.
func (s *Server) refreshUserAppSources(ctx context.Context, username string) error {
	unlock := s.lockAppSources(username)
	defer unlock()

	sources, err := s.loadAppSources(ctx, username)
	if err != nil {
		return err
	}
	var errs []error
	for _, src := range sources {
		if src.Kind != data.AppSourceGit {
			continue
		}
		if err := s.syncAppSource(ctx, username, src); err != nil {
			errs = append(errs, fmt.Errorf("app source %q: %w", src.Key, err))
		}
	}
	return errors.Join(errs...)
}

// autoRefreshCustomAppsRepos periodically re-pulls every user's git app
// sources, mirroring autoRefreshSystemRepo for the per-user equivalent.
func (s *Server) autoRefreshCustomAppsRepos() {
	if !s.Config.CustomAppsAutoRefresh {
		return
	}

	slog.Info("Scheduled custom apps auto-refresh enabled (every 12h)")

	ticker := time.NewTicker(12 * time.Hour)
	defer ticker.Stop()
	for range ticker.C {
		if !s.Config.CustomAppsAutoRefresh {
			slog.Info("Custom apps auto-refresh disabled, stopping ticker")
			return
		}
		slog.Info("Performing scheduled custom apps refresh")
		s.refreshAllCustomAppsRepos()
	}
}

// refreshAllCustomAppsRepos re-pulls the git sources of every user allowed
// custom apps. A failure for one user is logged and does not stop the others.
func (s *Server) refreshAllCustomAppsRepos() {
	users, err := gorm.G[data.User](s.DB).Where("app_sources IS NOT NULL OR app_repo_url <> ?", "").Find(context.Background())
	if err != nil {
		slog.Error("Failed to list users with custom apps repos", "error", err)
		return
	}

	for _, user := range users {
		if !s.customAppsAllowed(&user) {
			continue
		}
		if err := s.refreshUserAppSources(context.Background(), user.Username); err != nil {
			slog.Error("Scheduled refresh of custom apps repo failed", "user", user.Username, "error", err)
		}
	}
}

// importedAppSources works out the list an imported config gives the user.
// Configs from earlier versions have no app_sources and get the default
// list seeded from app_repo_url. Git URLs must be remote. Without the custom
// apps privilege, the import can only add or drop the system entry; the
// user's current git sources stay.
func (s *Server) importedAppSources(imported *data.User, current data.AppSourceList, customAllowed bool) (data.AppSourceList, error) {
	list := imported.EffectiveAppSources()
	if err := list.Validate(); err != nil {
		return nil, err
	}
	if customAllowed {
		for _, src := range list {
			if src.Kind == data.AppSourceGit {
				if err := s.checkAppSourceURL(src.URL); err != nil {
					return nil, fmt.Errorf("app source %q: %w", src.Key, err)
				}
			}
		}
		return list, nil
	}
	result := data.AppSourceList{}
	if list.HasSystem() {
		result = append(result, data.AppSource{Key: data.SystemAppSourceKey, Kind: data.AppSourceSystem})
	}
	for _, src := range current {
		if src.Kind == data.AppSourceGit {
			result = append(result, src)
		}
	}
	return result, nil
}

// removeDroppedAppSourceClones deletes the clones of git sources in before
// that aren't in after with the same URL.
func (s *Server) removeDroppedAppSourceClones(username string, before, after data.AppSourceList) {
	for _, src := range before {
		if src.Kind != data.AppSourceGit {
			continue
		}
		if kept, _, ok := after.Find(src.Key); ok && kept.Kind == data.AppSourceGit && kept.URL == src.URL {
			continue
		}
		if err := s.removeAppSourceClone(username, src); err != nil {
			slog.Error("Failed to remove dropped app source clone", "user", username, "source", src.Key, "error", err)
		}
	}
}

// appSourceApps is one source's apps, for the add-app page.
type appSourceApps struct {
	Source data.AppSource
	Apps   []apps.AppMetadata
}

// listAppSourceApps lists the apps of each of the user's sources, in order.
func (s *Server) listAppSourceApps(user *data.User) []appSourceApps {
	sources := user.EffectiveAppSources()
	groups := make([]appSourceApps, 0, len(sources))
	for _, src := range sources {
		groups = append(groups, appSourceApps{Source: src, Apps: s.appsInSource(user.Username, src)})
	}
	return groups
}

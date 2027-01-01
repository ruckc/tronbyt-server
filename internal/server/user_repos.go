package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"tronbyt-server/internal/apps"
	"tronbyt-server/internal/data"
	"tronbyt-server/internal/gitutils"

	"gorm.io/gorm"
)

const userReposSettingsURL = "/settings/content"

// userRepoView is a custom apps repo as the settings page shows it.
type userRepoView struct {
	ID   string
	URL  string
	Info *gitutils.RepoInfo // nil when the clone is missing or unreadable
}

// userRepoPath returns the absolute clone directory of a user's repo.
func (s *Server) userRepoPath(username, repoID string) string {
	return filepath.Join(s.DataDir, "users", username, apps.UserRepoDir(repoID))
}

// lockUserRepos serializes changes to one user's repo list and clones, so two
// requests can't both read the list, change it and write it back. It returns
// the unlock function.
func (s *Server) lockUserRepos(username string) func() {
	mu, _ := s.userRepoLocks.LoadOrStore(username, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// loadUserRepos reads the user's current repo list from the database rather
// than the request's user, which may be stale once the lock is held.
func (s *Server) loadUserRepos(ctx context.Context, username string) (data.AppRepoList, error) {
	u, err := gorm.G[data.User](s.DB).Where("username = ?", username).First(ctx)
	if err != nil {
		return nil, err
	}
	return u.CustomAppRepos(), nil
}

// saveUserRepos stores the repo list and clears the legacy single-repo column,
// whose repo, if any, is now part of the list.
func (s *Server) saveUserRepos(ctx context.Context, username string, repos data.AppRepoList) error {
	if err := repos.Validate(); err != nil {
		return err
	}
	if repos == nil {
		repos = data.AppRepoList{}
	}
	_, err := gorm.G[data.User](s.DB).Where("username = ?", username).
		Select("AppRepos", "AppRepoURL").
		Updates(ctx, data.User{AppRepos: repos, AppRepoURL: ""})
	return err
}

// newAppRepoID derives a readable, unique ID from a repo URL: its last path
// segment, plus the branch if one is given ("apps", "apps-dev"), with a numeric
// suffix when taken. LegacyAppRepoID is never handed out.
func newAppRepoID(repoURL string, existing data.AppRepoList) string {
	u, branch, _ := strings.Cut(repoURL, "#")
	u = strings.TrimSuffix(strings.TrimRight(u, "/"), ".git")
	name := u[strings.LastIndexAny(u, "/:")+1:]
	if branch != "" {
		name += "-" + branch
	}

	base := slugifyRepoID(name)
	if base == "" {
		base = "apps"
	}
	taken := func(id string) bool {
		if id == data.LegacyAppRepoID {
			return true
		}
		_, ok := existing.Find(id)
		return ok
	}
	id := base
	for n := 2; taken(id); n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return id
}

// slugifyRepoID lowercases s and keeps [a-z0-9], turning runs of anything else
// into one '-', capped so a numeric suffix still fits the 63-character limit.
func slugifyRepoID(s string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(s) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 50 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// syncUserRepo clones or updates one repo.
func (s *Server) syncUserRepo(username string, repo data.AppRepo) error {
	return gitutils.EnsureRepo(s.userRepoPath(username, repo.ID), repo.URL, s.Config.GitHubToken, true, s.Config.MaxRepoSize())
}

// userRepoViews builds the settings page's list of repos.
func (s *Server) userRepoViews(user *data.User) []userRepoView {
	repos := user.CustomAppRepos()
	views := make([]userRepoView, 0, len(repos))
	for _, repo := range repos {
		view := userRepoView{ID: repo.ID, URL: repo.URL}
		info, err := gitutils.GetRepoInfo(s.userRepoPath(user.Username, repo.ID), repo.URL)
		if err != nil {
			slog.Warn("Failed to get user repo info", "user", user.Username, "repo", repo.ID, "error", err)
		} else {
			view.Info = info
		}
		views = append(views, view)
	}
	return views
}

// handleAddUserRepo adds a custom apps repo. The repo is cloned before it is
// saved, so a URL that can't be cloned is never stored.
func (s *Server) handleAddUserRepo(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	repoURL := strings.TrimSpace(r.FormValue("url"))
	if repoURL == "" {
		s.flashAndRedirect(w, r, "Repository URL is required.", userReposSettingsURL, http.StatusSeeOther)
		return
	}

	defer s.lockUserRepos(user.Username)()

	repos, err := s.loadUserRepos(r.Context(), user.Username)
	if err != nil {
		slog.Error("Failed to load user repos", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to add repository.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	if slices.ContainsFunc(repos, func(r data.AppRepo) bool { return r.URL == repoURL }) {
		s.flashAndRedirect(w, r, "This repository has already been added.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	if limit := s.Config.MaxUserAppRepos; limit > 0 && len(repos) >= limit {
		s.flashAndRedirect(w, r, "You have reached the maximum number of repositories.", userReposSettingsURL, http.StatusSeeOther)
		return
	}

	repo := data.AppRepo{ID: newAppRepoID(repoURL, repos), URL: repoURL}
	path := s.userRepoPath(user.Username, repo.ID)
	if err := s.syncUserRepo(user.Username, repo); err != nil {
		slog.Error("Failed to clone user repo", "user", user.Username, "url", repoURL, "error", err)
		if rmErr := os.RemoveAll(path); rmErr != nil {
			slog.Error("Failed to remove partial user repo clone", "path", path, "error", rmErr)
		}
		s.flashAndRedirect(w, r, "Failed to clone repository. Check the URL and server logs.", userReposSettingsURL, http.StatusSeeOther)
		return
	}

	if err := s.saveUserRepos(r.Context(), user.Username, append(repos, repo)); err != nil {
		slog.Error("Failed to save user repos", "user", user.Username, "error", err)
		if rmErr := os.RemoveAll(path); rmErr != nil {
			slog.Error("Failed to remove unsaved user repo clone", "path", path, "error", rmErr)
		}
		s.flashAndRedirect(w, r, "Failed to add repository.", userReposSettingsURL, http.StatusSeeOther)
		return
	}

	s.flashAndRedirect(w, r, "Repository added.", userReposSettingsURL, http.StatusSeeOther)
}

// handleRefreshUserRepoByID pulls one repo.
func (s *Server) handleRefreshUserRepoByID(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	id := r.PathValue("id")

	defer s.lockUserRepos(user.Username)()

	repos, err := s.loadUserRepos(r.Context(), user.Username)
	if err != nil {
		slog.Error("Failed to load user repos", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to refresh user repository. Check server logs.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	repo, ok := repos.Find(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := s.syncUserRepo(user.Username, repo); err != nil {
		slog.Error("Failed to refresh user repo", "user", user.Username, "repo", id, "error", err)
		s.flashAndRedirect(w, r, "Failed to refresh user repository. Check server logs.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	s.flashAndRedirect(w, r, "User repository refreshed successfully.", userReposSettingsURL, http.StatusSeeOther)
}

// handleDeleteUserRepo removes a repo and its clone. Apps installed from it
// stop rendering. Allowed even when custom apps are disabled, so users can
// clean up.
func (s *Server) handleDeleteUserRepo(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	id := r.PathValue("id")

	defer s.lockUserRepos(user.Username)()

	repos, err := s.loadUserRepos(r.Context(), user.Username)
	if err != nil {
		slog.Error("Failed to load user repos", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to remove user repository. Check server logs.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	if _, ok := repos.Find(id); !ok {
		http.NotFound(w, r)
		return
	}
	repos = slices.DeleteFunc(repos, func(r data.AppRepo) bool { return r.ID == id })
	if err := s.saveUserRepos(r.Context(), user.Username, repos); err != nil {
		slog.Error("Failed to save user repos", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to remove user repository. Check server logs.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	if err := os.RemoveAll(s.userRepoPath(user.Username, id)); err != nil {
		// The repo is already gone from the list; a leftover clone only
		// keeps its apps listed until it is removed by hand.
		slog.Error("Failed to remove user repo directory", "user", user.Username, "repo", id, "error", err)
	}
	s.flashAndRedirect(w, r, "Repository removed.", userReposSettingsURL, http.StatusSeeOther)
}

// handleSetUserRepo is the single-repo form of earlier versions, kept for
// existing clients: it sets or, with an empty URL, removes the repo with
// LegacyAppRepoID and leaves any other repos alone.
func (s *Server) handleSetUserRepo(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)
	repoURL := strings.TrimSpace(r.FormValue("app_repo_url"))
	// Removing an existing repo is still allowed so users can clean up.
	if repoURL != "" && !s.customAppsAllowed(user) {
		http.Error(w, "Custom apps are disabled on this server", http.StatusForbidden)
		return
	}

	defer s.lockUserRepos(user.Username)()

	repos, err := s.loadUserRepos(r.Context(), user.Username)
	if err != nil {
		slog.Error("Failed to load user repos", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to update repository URL.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	repos = slices.DeleteFunc(repos, func(r data.AppRepo) bool { return r.ID == data.LegacyAppRepoID })
	if repoURL != "" {
		if slices.ContainsFunc(repos, func(r data.AppRepo) bool { return r.URL == repoURL }) {
			s.flashAndRedirect(w, r, "This repository has already been added.", userReposSettingsURL, http.StatusSeeOther)
			return
		}
		repos = append(data.AppRepoList{{ID: data.LegacyAppRepoID, URL: repoURL}}, repos...)
	}
	if err := s.saveUserRepos(r.Context(), user.Username, repos); err != nil {
		slog.Error("Failed to update user repo URL", "error", err)
		s.flashAndRedirect(w, r, "Failed to update repository URL.", userReposSettingsURL, http.StatusSeeOther)
		return
	}

	if repoURL == "" {
		if err := os.RemoveAll(s.userRepoPath(user.Username, data.LegacyAppRepoID)); err != nil {
			slog.Error("Failed to remove user repo directory", "error", err)
			s.flashAndRedirect(w, r, "Failed to remove user repository. Check server logs.", userReposSettingsURL, http.StatusSeeOther)
			return
		}
	} else if err := s.syncUserRepo(user.Username, data.AppRepo{ID: data.LegacyAppRepoID, URL: repoURL}); err != nil {
		slog.Error("Failed to sync user repo", "error", err)
		s.flashAndRedirect(w, r, "Failed to sync user repository. Check server logs.", userReposSettingsURL, http.StatusSeeOther)
		return
	}

	s.flashAndRedirect(w, r, "User repository updated successfully.", userReposSettingsURL, http.StatusSeeOther)
}

// handleRefreshUserRepo pulls all of the user's repos.
func (s *Server) handleRefreshUserRepo(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r)

	defer s.lockUserRepos(user.Username)()

	repos, err := s.loadUserRepos(r.Context(), user.Username)
	if err != nil {
		slog.Error("Failed to load user repos", "user", user.Username, "error", err)
		s.flashAndRedirect(w, r, "Failed to refresh user repository. Check server logs.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	failed := false
	for _, repo := range repos {
		if err := s.syncUserRepo(user.Username, repo); err != nil {
			slog.Error("Failed to refresh user repo", "user", user.Username, "repo", repo.ID, "error", err)
			failed = true
		}
	}
	if failed {
		s.flashAndRedirect(w, r, "Failed to refresh user repository. Check server logs.", userReposSettingsURL, http.StatusSeeOther)
		return
	}
	s.flashAndRedirect(w, r, "User repository refreshed successfully.", userReposSettingsURL, http.StatusSeeOther)
}

// refreshAllCustomAppsRepos re-pulls every custom apps repo of every user
// allowed custom apps. A failure is logged and does not stop the others.
func (s *Server) refreshAllCustomAppsRepos() {
	users, err := gorm.G[data.User](s.DB).Find(context.Background())
	if err != nil {
		slog.Error("Failed to list users for custom apps refresh", "error", err)
		return
	}

	for _, user := range users {
		if !s.customAppsAllowed(&user) {
			continue
		}
		if len(user.CustomAppRepos()) == 0 {
			continue
		}
		func() {
			defer s.lockUserRepos(user.Username)()
			// Re-read under the lock: the list may have changed since Find.
			repos, err := s.loadUserRepos(context.Background(), user.Username)
			if err != nil {
				slog.Error("Failed to load user repos for refresh", "user", user.Username, "error", err)
				return
			}
			for _, repo := range repos {
				if err := s.syncUserRepo(user.Username, repo); err != nil {
					slog.Error("Scheduled refresh of custom apps repo failed", "user", user.Username, "repo", repo.ID, "error", err)
				}
			}
		}()
	}
}

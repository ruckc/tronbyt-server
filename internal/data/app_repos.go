package data

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// LegacyAppRepoID is the ID of the repo that was configured before users could
// have several. Its clone stays in users/<name>/repo, where installed apps
// point, so it keeps its ID and directory when it moves into AppRepos.
const LegacyAppRepoID = "repo"

// appRepoIDPattern is what a repo ID must look like. IDs name directories on
// disk, so they must never contain a path separator or start with a dot.
var appRepoIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// AppRepo is one of a user's custom apps repositories.
type AppRepo struct {
	// ID is stable for the life of the repo and names its clone directory.
	ID string `json:"id"`
	// URL is the git URL, with an optional "#branch" suffix.
	URL string `json:"url"`
}

// ValidAppRepoID reports whether id is safe to use as a repo ID.
func ValidAppRepoID(id string) bool {
	return appRepoIDPattern.MatchString(id)
}

// AppRepoList is stored as a JSON array.
type AppRepoList []AppRepo

func (l AppRepoList) Value() (driver.Value, error) {
	if l == nil {
		return "[]", nil
	}
	b, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func (l *AppRepoList) Scan(value any) error {
	if value == nil {
		*l = nil
		return nil
	}
	var b []byte
	switch v := value.(type) {
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		return errors.New("type assertion to []byte or string failed")
	}
	if len(b) == 0 {
		*l = nil
		return nil
	}
	return json.Unmarshal(b, l)
}

// Validate checks that every ID is well formed and that IDs and URLs are unique.
func (l AppRepoList) Validate() error {
	ids := make(map[string]bool, len(l))
	urls := make(map[string]bool, len(l))
	for _, r := range l {
		if !ValidAppRepoID(r.ID) {
			return fmt.Errorf("invalid repo id %q", r.ID)
		}
		if r.URL == "" {
			return fmt.Errorf("repo %q has no URL", r.ID)
		}
		if ids[r.ID] {
			return fmt.Errorf("duplicate repo id %q", r.ID)
		}
		if urls[r.URL] {
			return fmt.Errorf("duplicate repo URL %q", r.URL)
		}
		ids[r.ID] = true
		urls[r.URL] = true
	}
	return nil
}

// CustomAppRepos returns the user's custom apps repos in display order,
// including a not yet moved AppRepoURL as the repo with LegacyAppRepoID.
// The result is a copy the caller may modify.
func (u *User) CustomAppRepos() AppRepoList {
	repos := slices.Clone(u.AppRepos)
	if u.AppRepoURL != "" && !slices.ContainsFunc(repos, func(r AppRepo) bool { return r.ID == LegacyAppRepoID }) {
		repos = append(AppRepoList{{ID: LegacyAppRepoID, URL: u.AppRepoURL}}, repos...)
	}
	return repos
}

// Find returns the repo with the given ID.
func (l AppRepoList) Find(id string) (AppRepo, bool) {
	i := slices.IndexFunc(l, func(r AppRepo) bool { return r.ID == id })
	if i < 0 {
		return AppRepo{}, false
	}
	return l[i], true
}

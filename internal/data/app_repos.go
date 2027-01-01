package data

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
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

// Validate checks that every ID is well formed and unique and that every repo
// has a URL. It checks neither URL schemes (see ValidateAppRepoURL) nor
// duplicate URLs, so a list holding a URL stored by an earlier version can
// still be saved, for example to delete that repo.
func (l AppRepoList) Validate() error {
	ids := make(map[string]bool, len(l))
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
		ids[r.ID] = true
	}
	return nil
}

// CustomAppRepos returns the user's custom apps repos in display order,
// including AppRepoURL as the repo with LegacyAppRepoID. Once the list has
// been saved only an earlier version writes AppRepoURL (after a rollback), so
// when both are set AppRepoURL wins: it is what that version last cloned into
// the legacy repo's directory. The result is a copy the caller may modify.
func (u *User) CustomAppRepos() AppRepoList {
	repos := slices.Clone(u.AppRepos)
	if u.AppRepoURL == "" {
		return repos
	}
	if i := slices.IndexFunc(repos, func(r AppRepo) bool { return r.ID == LegacyAppRepoID }); i >= 0 {
		repos[i].URL = u.AppRepoURL
		return repos
	}
	return append(AppRepoList{{ID: LegacyAppRepoID, URL: u.AppRepoURL}}, repos...)
}

// IDs returns the repo IDs in list order.
func (l AppRepoList) IDs() []string {
	ids := make([]string, len(l))
	for i, r := range l {
		ids[i] = r.ID
	}
	return ids
}

// ValidateAppRepoURL checks that a custom apps repo URL names a remote host over
// https, http, ssh or git (including scp-like "user@host:path"), with an
// optional "#branch" suffix. Local paths, file:// and other transports such as
// ext:: are refused: the server clones with its own file access, so such a URL
// would let a user copy other users' clones and data. This doesn't stop a URL
// from naming an internal host; PIXLET_HTTP_BLOCK_PRIVATE_IPS doesn't cover git.
func ValidateAppRepoURL(raw string) error {
	base, branch, _ := strings.Cut(raw, "#")
	if base == "" || strings.ContainsAny(raw, " \t\r\n") || strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid repository URL %q", raw)
	}
	if scheme, _, ok := strings.Cut(base, "://"); ok {
		switch strings.ToLower(scheme) {
		case "https", "http", "ssh", "git":
		default:
			return fmt.Errorf("repository URL %q must be a remote https, http, ssh or git URL", raw)
		}
		u, err := url.Parse(base)
		if err != nil || u.Hostname() == "" || strings.HasPrefix(u.Hostname(), "-") {
			return fmt.Errorf("invalid repository URL %q", raw)
		}
		return nil
	}
	// scp-like syntax: [user@]host:path. A host with a slash is a local path,
	// and a one-letter host is a Windows drive.
	host, path, ok := strings.Cut(base, ":")
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}
	if !ok || path == "" || strings.HasPrefix(path, ":") || len(host) < 2 || strings.ContainsAny(host, `/\`) || strings.HasPrefix(host, "-") {
		return fmt.Errorf("repository URL %q must be a remote https, http, ssh or git URL", raw)
	}
	return nil
}

// Find returns the repo with the given ID.
func (l AppRepoList) Find(id string) (AppRepo, bool) {
	i := slices.IndexFunc(l, func(r AppRepo) bool { return r.ID == id })
	if i < 0 {
		return AppRepo{}, false
	}
	return l[i], true
}

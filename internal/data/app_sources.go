package data

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

// AppSourceKind says where an app source's apps come from.
type AppSourceKind string

const (
	// AppSourceSystem is the server's shared system apps clone. It has no URL
	// of its own: it always follows the admin's SYSTEM_APPS_REPO setting.
	AppSourceSystem AppSourceKind = "system"
	// AppSourceGit is a git repository the user added, cloned for that user.
	AppSourceGit AppSourceKind = "git"
)

const (
	// SystemAppSourceKey is the fixed key of the system entry.
	SystemAppSourceKey = "system"
	// LegacyAppSourceKey is the key of the source migrated from the single
	// custom repo of earlier versions (User.AppRepoURL). Its clone stays in
	// users/<name>/repo, so App.Path values stored by earlier versions keep
	// working; /set_user_repo manages this entry.
	LegacyAppSourceKey = "repo"
	// UploadsAppSourceKey qualifies uploaded apps in app references. It is not
	// a list entry and can't be used as a source key.
	UploadsAppSourceKey = "uploads"
	// MaxAppSources bounds the length of a user's list.
	MaxAppSources = 16
)

// appSourceKeyPattern is the shape of a source key. Keys name directories
// (users/<name>/sources/<key>) and appear in app references and HTML IDs, so
// they are a single, lowercase path component.
var appSourceKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidAppSourceKey reports whether key is a well-formed source key. It
// doesn't check whether the key is reserved for a kind.
func ValidAppSourceKey(key string) bool {
	return appSourceKeyPattern.MatchString(key)
}

// AppSource is one entry in a user's ordered list of app sources.
type AppSource struct {
	// Key identifies the entry within the user's list and never changes
	// once assigned, so app references qualified by it (clock@system) stay
	// valid when other entries are added, removed or reordered.
	Key  string        `json:"key"`
	Kind AppSourceKind `json:"kind"`
	// URL is the git remote of a git source, with an optional #branch
	// suffix. Empty for the system entry.
	URL string `json:"url,omitempty"`
}

// AppSourceList is a user's ordered list of app sources, stored as JSON.
// A nil list (NULL in the database) means "never configured": its effective
// value is the default list, see DefaultAppSources. An empty, non-nil list
// means the user removed every entry.
type AppSourceList []AppSource

// Value stores nil as NULL so "never configured" survives a round trip.
func (l AppSourceList) Value() (driver.Value, error) {
	if l == nil {
		return nil, nil
	}
	b, err := json.Marshal([]AppSource(l))
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func (l *AppSourceList) Scan(value any) error {
	var b []byte
	switch v := value.(type) {
	case nil:
		*l = nil
		return nil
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
	var list []AppSource
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}
	if list == nil {
		list = []AppSource{}
	}
	*l = list
	return nil
}

// DefaultAppSources is the list a user starts with: the system apps, plus the
// single custom repo of earlier versions when legacyRepoURL is set.
func DefaultAppSources(legacyRepoURL string) AppSourceList {
	list := AppSourceList{{Key: SystemAppSourceKey, Kind: AppSourceSystem}}
	if legacyRepoURL != "" {
		list = append(list, AppSource{Key: LegacyAppSourceKey, Kind: AppSourceGit, URL: legacyRepoURL})
	}
	return list
}

// EffectiveAppSources returns the user's list, or the default when the user
// never configured one. The result is a copy the caller may change.
func (u User) EffectiveAppSources() AppSourceList {
	if u.AppSources == nil {
		return DefaultAppSources(u.AppRepoURL)
	}
	return append(AppSourceList{}, u.AppSources...)
}

// Find returns the entry with key, if any.
func (l AppSourceList) Find(key string) (AppSource, int, bool) {
	for i, src := range l {
		if src.Key == key {
			return src, i, true
		}
	}
	return AppSource{}, -1, false
}

// HasSystem reports whether the list holds the system entry.
func (l AppSourceList) HasSystem() bool {
	_, _, ok := l.Find(SystemAppSourceKey)
	return ok
}

// Validate checks the list's structure: well-formed, unique keys; the system
// key used by exactly the system kind, at most once; git entries with a URL.
// It doesn't check URLs beyond presence; callers check them against their
// remote policy.
func (l AppSourceList) Validate() error {
	if len(l) > MaxAppSources {
		return fmt.Errorf("too many app sources (%d, max %d)", len(l), MaxAppSources)
	}
	seen := make(map[string]bool, len(l))
	for _, src := range l {
		if !ValidAppSourceKey(src.Key) {
			return fmt.Errorf("invalid app source key %q", src.Key)
		}
		if seen[src.Key] {
			return fmt.Errorf("duplicate app source key %q", src.Key)
		}
		seen[src.Key] = true
		switch src.Kind {
		case AppSourceSystem:
			if src.Key != SystemAppSourceKey {
				return fmt.Errorf("system app source must use key %q", SystemAppSourceKey)
			}
			if src.URL != "" {
				return errors.New("system app source can't have a URL")
			}
		case AppSourceGit:
			if src.Key == SystemAppSourceKey || src.Key == UploadsAppSourceKey {
				return fmt.Errorf("app source key %q is reserved", src.Key)
			}
			if src.URL == "" {
				return fmt.Errorf("app source %q has no URL", src.Key)
			}
		default:
			return fmt.Errorf("app source %q has unknown kind %q", src.Key, src.Kind)
		}
	}
	return nil
}

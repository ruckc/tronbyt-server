package data

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAppSourceListValidate(t *testing.T) {
	require.NoError(t, DefaultAppSources("https://example.com/a.git").Validate())
	require.NoError(t, AppSourceList{}.Validate())

	for name, list := range map[string]AppSourceList{
		"traversal":      {{Key: "..", Kind: AppSourceGit, URL: "u"}},
		"slash":          {{Key: "a/b", Kind: AppSourceGit, URL: "u"}},
		"upper":          {{Key: "A", Kind: AppSourceGit, URL: "u"}},
		"empty key":      {{Key: "", Kind: AppSourceGit, URL: "u"}},
		"duplicate":      {{Key: "a", Kind: AppSourceGit, URL: "u"}, {Key: "a", Kind: AppSourceGit, URL: "v"}},
		"git as system":  {{Key: "system", Kind: AppSourceGit, URL: "u"}},
		"git as uploads": {{Key: "uploads", Kind: AppSourceGit, URL: "u"}},
		"system renamed": {{Key: "other", Kind: AppSourceSystem}},
		"system url":     {{Key: "system", Kind: AppSourceSystem, URL: "u"}},
		"git no url":     {{Key: "a", Kind: AppSourceGit}},
		"unknown kind":   {{Key: "a", Kind: "svn", URL: "u"}},
	} {
		assert.Error(t, list.Validate(), name)
	}

	long := make(AppSourceList, MaxAppSources+1)
	for i := range long {
		long[i] = AppSource{Key: string(rune('a'+i%26)) + string(rune('a'+i/26)), Kind: AppSourceGit, URL: "u"}
	}
	assert.Error(t, long.Validate())
}

func TestAppSourceListValueKeepsNilDistinct(t *testing.T) {
	v, err := AppSourceList(nil).Value()
	require.NoError(t, err)
	assert.Nil(t, v)

	v, err = AppSourceList{}.Value()
	require.NoError(t, err)
	assert.Equal(t, "[]", v)

	var l AppSourceList
	require.NoError(t, l.Scan("[]"))
	assert.NotNil(t, l)
	assert.Empty(t, l)
	require.NoError(t, l.Scan(nil))
	assert.Nil(t, l)
}

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vbatts/go-mtree"
)

func TestKeywordChanges(t *testing.T) {
	base := []mtree.Keyword{"type", "mode", "link", "sha256digest", "xattr"}
	for _, tc := range []struct {
		name    string
		changes keywordChanges
		want    []mtree.Keyword
		named   []mtree.Keyword
		err     string
	}{
		{name: "none", want: base},
		{
			name:    "add and remove",
			changes: keywordChanges{Add: []string{"sha1", "type"}, Remove: []string{"xattrs", "size"}},
			want:    []mtree.Keyword{"type", "mode", "link", "sha256digest", "sha1digest"},
			named:   []mtree.Keyword{"sha1digest", "type"},
		},
		{
			name:    "use",
			changes: keywordChanges{Use: []string{"type", "size"}, Add: []string{"uid", "gid"}, Remove: []string{"size"}},
			want:    []mtree.Keyword{"type", "uid", "gid"},
			named:   []mtree.Keyword{"type", "uid", "gid"},
		},
		{name: "remove all", changes: keywordChanges{Remove: []string{"all"}}, err: "no keywords left"},
		{name: "unknown to use", changes: keywordChanges{Use: []string{"sha3"}}, err: `unknown keyword "sha3"`},
		{name: "unknown to add", changes: keywordChanges{Add: []string{"sha3"}}, err: `unknown keyword "sha3"`},
		{name: "unknown to remove", changes: keywordChanges{Remove: []string{"xatr"}}, err: `unknown keyword "xatr"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.changes.apply(base)
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			named, err := tc.changes.named()
			require.NoError(t, err)
			assert.Equal(t, tc.named, named)
		})
	}
	assert.Equal(t, []mtree.Keyword{"type", "mode", "link", "sha256digest", "xattr"}, base)
}

func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oci.json")
	_, _, err := loadConfig(path)
	assert.ErrorIs(t, err, os.ErrNotExist, "a file that is asked for has to exist")

	require.NoError(t, os.WriteFile(path, []byte(`{"add-keywords": ["sha1"], "remove-keywords": ["xattr"]}`), 0o644))
	_, conf, err := loadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, config{keywordChanges{Add: []string{"sha1"}, Remove: []string{"xattr"}}}, conf)

	for _, invalid := range []string{``, `{"keywords": ["sha1"]}`, `{"add-keywords": "sha1"}`, `{} {}`} {
		require.NoError(t, os.WriteFile(path, []byte(invalid), 0o644))
		_, _, err = loadConfig(path)
		assert.ErrorContains(t, err, path, invalid)
	}
}

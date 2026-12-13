package oci

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vbatts/go-mtree"
)

// entry is an entry of a layer, and its content if it is a file.
type entry struct {
	tar.Header
	content string
}

func file(name, content string) entry {
	return entry{tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0644}, content}
}
func dir(name string) entry {
	return entry{Header: tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0755}}
}
func symlink(name, target string) entry {
	return entry{Header: tar.Header{Name: name, Linkname: target, Typeflag: tar.TypeSymlink, Mode: 0777}}
}
func hardlink(name, target string) entry {
	return entry{Header: tar.Header{Name: name, Linkname: target, Typeflag: tar.TypeLink, Mode: 0644}}
}
func whiteout(name string) entry { return file(name, "") }

func (e entry) mode(mode int64) entry { e.Mode = mode; return e }
func (e entry) owner(uid, gid int) entry {
	e.Uid, e.Gid = uid, gid
	return e
}
func (e entry) xattr(name, value string) entry {
	e.PAXRecords = map[string]string{"SCHILY.xattr." + name: value}
	return e
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		e.Size = int64(len(e.content))
		e.Format = tar.FormatPAX
		require.NoError(t, tw.WriteHeader(&e.Header))
		_, err := io.WriteString(tw, e.content)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	return buf.Bytes()
}

func testLayer(t *testing.T, entries ...entry) Layer {
	t.Helper()
	data := archive(t, entries...)
	spec, err := ReadLayer(bytes.NewReader(data), nil)
	require.NoError(t, err)
	return Layer{Spec: spec, Open: func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	}}
}

// The expected keys of a path. Those not mentioned have their default.
const (
	dirKeys = "type=dir mode=0755 uid=0 gid=0"
)

func fileKeys(content string) string {
	return fmt.Sprintf("type=file mode=0644 uid=0 gid=0 size=%d sha256digest=%x", len(content), sha256.Sum256([]byte(content)))
}
func symlinkKeys(target string) string {
	return fmt.Sprintf("type=link mode=0777 uid=0 gid=0 size=%d link=%s", len(target), target)
}

// written has the keys of each path after writing and parsing the spec.
func written(t *testing.T, dh *mtree.DirectoryHierarchy) map[string][]string {
	t.Helper()
	var buf bytes.Buffer
	_, err := dh.WriteTo(&buf)
	require.NoError(t, err)
	parsed, err := mtree.ParseSpec(&buf)
	require.NoError(t, err)

	paths := map[string][]string{}
	for _, e := range parsed.Entries {
		if e.Type == mtree.RelativeType || e.Type == mtree.FullType {
			p, err := e.Path()
			require.NoError(t, err)
			require.NotContains(t, paths, p)
			paths[p] = mtree.KeyValToString(e.AllKeys())
		}
	}
	return paths
}

func TestUnion(t *testing.T) {
	capability := "\x01\x00\x00\x02\x00\x20\x00\x00"
	longName := strings.Repeat("long/", 30) + strings.Repeat("n", 120)
	longDirs := map[string]string{}
	for i := 1; i <= 30; i++ {
		longDirs[strings.TrimSuffix(strings.Repeat("long/", i), "/")] = dirKeys
	}
	longDirs[longName] = fileKeys("x")
	longDirs["link"] = symlinkKeys(longName)

	type layers [][]entry
	for _, tt := range []struct {
		name   string
		layers layers
		// expected has all the paths other than the root. It is written by
		// hand, rather than taken from what any implementation does.
		expected map[string]string
	}{
		{
			name:     "no layers",
			expected: map[string]string{},
		},
		{
			name:     "file added",
			layers:   layers{{file("a", "1")}, {file("b", "2")}},
			expected: map[string]string{"a": fileKeys("1"), "b": fileKeys("2")},
		},
		{
			name:     "file replaced",
			layers:   layers{{file("a", "old")}, {file("a", "new").mode(0600)}},
			expected: map[string]string{"a": strings.Replace(fileKeys("new"), "0644", "0600", 1)},
		},
		{
			name:     "file deleted",
			layers:   layers{{dir("d"), file("d/a", "1"), file("d/b", "2")}, {dir("d"), whiteout("d/.wh.a")}},
			expected: map[string]string{"d": dirKeys, "d/b": fileKeys("2")},
		},
		{
			name:     "file deleted and added again",
			layers:   layers{{file("a", "1")}, {whiteout(".wh.a")}, {file("a", "3")}},
			expected: map[string]string{"a": fileKeys("3")},
		},
		{
			name:     "directory deleted",
			layers:   layers{{dir("d"), dir("d/e"), file("d/e/f", "1"), file("dd", "2")}, {whiteout(".wh.d")}},
			expected: map[string]string{"dd": fileKeys("2")},
		},
		{
			name:     "whiteout of what does not exist",
			layers:   layers{{file("a", "1")}, {whiteout(".wh.b")}},
			expected: map[string]string{"a": fileKeys("1")},
		},
		{
			name: "opaque directory before its new children",
			layers: layers{
				{dir("d"), file("d/old", "1"), dir("d/sub"), file("d/sub/old", "1")},
				{dir("d"), whiteout("d/.wh..wh..opq"), file("d/new", "2"), dir("d/sub"), file("d/sub/new", "2")},
			},
			expected: map[string]string{"d": dirKeys, "d/new": fileKeys("2"), "d/sub": dirKeys, "d/sub/new": fileKeys("2")},
		},
		{
			name: "opaque directory after its new children",
			layers: layers{
				{dir("d"), file("d/old", "1")},
				{dir("d"), file("d/new", "2"), whiteout("d/.wh..wh..opq")},
			},
			expected: map[string]string{"d": dirKeys, "d/new": fileKeys("2")},
		},
		{
			name:     "whiteout before the same name in its layer",
			layers:   layers{{file("a", "old")}, {whiteout(".wh.a"), file("a", "new")}},
			expected: map[string]string{"a": fileKeys("new")},
		},
		{
			name:     "whiteout after the same name in its layer",
			layers:   layers{{file("a", "old")}, {file("a", "new"), whiteout(".wh.a")}},
			expected: map[string]string{"a": fileKeys("new")},
		},
		{
			name: "whiteout and the same directory in its layer",
			layers: layers{
				{dir("d"), file("d/old", "1")},
				{dir("d").mode(0700), file("d/new", "2"), whiteout(".wh.d")},
			},
			expected: map[string]string{"d": strings.Replace(dirKeys, "0755", "0700", 1), "d/new": fileKeys("2")},
		},
		{
			name:     "file replaced by a directory",
			layers:   layers{{file("a", "1")}, {dir("a"), file("a/b", "2")}},
			expected: map[string]string{"a": dirKeys, "a/b": fileKeys("2")},
		},
		{
			name:     "directory replaced by a file",
			layers:   layers{{dir("a"), file("a/b", "1")}, {file("a", "2")}},
			expected: map[string]string{"a": fileKeys("2")},
		},
		{
			name: "directory declared again",
			layers: layers{
				{dir("d").xattr("user.old", "1"), file("d/a", "1")},
				{dir("d").mode(01777).owner(5, 6).xattr("user.new", "2")},
			},
			expected: map[string]string{
				"d":   "type=dir mode=01777 uid=5 gid=6 xattr.user.new=Mg==",
				"d/a": fileKeys("1"),
			},
		},
		{
			name: "directory of a lower layer, only implied by an upper one",
			layers: layers{
				{dir("d").mode(0700).owner(5, 6)},
				{file("d/a", "1")},
			},
			expected: map[string]string{"d": "type=dir mode=0700 uid=5 gid=6", "d/a": fileKeys("1")},
		},
		{
			name:     "directory in no layer",
			layers:   layers{{file("x/y/a", "1").owner(5, 6)}},
			expected: map[string]string{"x": dirKeys, "x/y": dirKeys, "x/y/a": strings.Replace(fileKeys("1"), "uid=0 gid=0", "uid=5 gid=6", 1)},
		},
		{
			name:     "hardlink to a lower layer",
			layers:   layers{{dir("d"), file("d/a", "1").owner(5, 6).xattr("user.x", "1")}, {hardlink("b", "d/a")}},
			expected: map[string]string{"d": dirKeys, "d/a": strings.Replace(fileKeys("1"), "uid=0 gid=0", "uid=5 gid=6", 1) + " xattr.user.x=MQ==", "b": strings.Replace(fileKeys("1"), "uid=0 gid=0", "uid=5 gid=6", 1) + " xattr.user.x=MQ=="},
		},
		{
			name:     "hardlink with a target that is deleted",
			layers:   layers{{file("a", "old"), hardlink("b", "a")}, {whiteout(".wh.a")}},
			expected: map[string]string{"b": fileKeys("old")},
		},
		{
			name:     "hardlink with a target that is replaced",
			layers:   layers{{file("a", "old"), hardlink("b", "a")}, {file("a", "new")}},
			expected: map[string]string{"a": fileKeys("new"), "b": fileKeys("old")},
		},
		{
			name:     "symlink replaced by a file",
			layers:   layers{{file("a", "1"), symlink("l", "a")}, {file("l", "2")}},
			expected: map[string]string{"a": fileKeys("1"), "l": fileKeys("2")},
		},
		{
			name: "path through a symlink of a lower layer",
			layers: layers{
				{dir("usr"), dir("usr/bin"), file("usr/bin/old", "1"), symlink("bin", "usr/bin")},
				{file("bin/new", "2"), whiteout("bin/.wh.old")},
			},
			expected: map[string]string{"usr": dirKeys, "usr/bin": dirKeys, "usr/bin/new": fileKeys("2"), "bin": symlinkKeys("usr/bin")},
		},
		{
			name: "symlink to a directory replaced by a directory",
			layers: layers{
				{dir("usr"), dir("usr/bin"), file("usr/bin/old", "1"), symlink("bin", "usr/bin")},
				{dir("bin"), file("bin/new", "2"), whiteout("bin/.wh.old")},
			},
			expected: map[string]string{"usr": dirKeys, "usr/bin": dirKeys, "usr/bin/old": fileKeys("1"), "bin": dirKeys, "bin/new": fileKeys("2")},
		},
		{
			name:     "symlink out of the root",
			layers:   layers{{symlink("l", "../../../x")}, {file("l/a", "1")}},
			expected: map[string]string{"l": symlinkKeys("../../../x"), "x": dirKeys, "x/a": fileKeys("1")},
		},
		{
			name: "setuid, setgid and capabilities",
			layers: layers{
				{file("su", "1").mode(04755), file("sg", "1").mode(02755)},
				{file("ping", "1").xattr("security.capability", capability)},
			},
			expected: map[string]string{
				"su":   strings.Replace(fileKeys("1"), "0644", "04755", 1),
				"sg":   strings.Replace(fileKeys("1"), "0644", "02755", 1),
				"ping": fileKeys("1") + " xattr.security.capability=" + base64.StdEncoding.EncodeToString([]byte(capability)),
			},
		},
		{
			name: "devices and fifos",
			layers: layers{
				{file("null", "1"), file("fifo", "1")},
				{
					entry{Header: tar.Header{Name: "null", Typeflag: tar.TypeChar, Mode: 0666, Devmajor: 1, Devminor: 3}},
					entry{Header: tar.Header{Name: "sda", Typeflag: tar.TypeBlock, Mode: 0660, Devmajor: 8}},
					entry{Header: tar.Header{Name: "fifo", Typeflag: tar.TypeFifo, Mode: 0600}},
				},
			},
			expected: map[string]string{
				"null": "type=char mode=0666 uid=0 gid=0 size=0",
				"sda":  "type=block mode=0660 uid=0 gid=0 size=0",
				"fifo": "type=fifo mode=0600 uid=0 gid=0 size=0",
			},
		},
		{
			name:     "long names",
			layers:   layers{{file(longName, "x")}, {symlink("link", longName)}},
			expected: longDirs,
		},
		{
			name: "names that need encoding",
			layers: layers{
				{dir("a b"), file("a b/#c", "1"), file(`back\slash`, "1"), file("tab\t", "1"), file("glob*", "1")},
				{file(`a b/d e`, "2"), whiteout(`.wh.back\slash`), symlink("s", "a b/#c"), file("é", "2")},
			},
			expected: map[string]string{
				"a b": dirKeys, "a b/#c": fileKeys("1"), "a b/d e": fileKeys("2"), "tab\t": fileKeys("1"), "glob*": fileKeys("1"),
				"s": "type=link mode=0777 uid=0 gid=0 size=6 link=a\\040b/\\043c", "é": fileKeys("2"),
			},
		},
		{
			name: "names that are not UTF-8",
			layers: layers{
				{file("a\xff", "1"), file("b\xfe", "1"), file("c\xe9", "1")},
				{file("a\xff", "2"), whiteout(".wh.b\xfe"), symlink("s", "c\xe9"), hardlink("h", "c\xe9")},
			},
			expected: map[string]string{
				"a\xff": fileKeys("2"), "c\xe9": fileKeys("1"), "h": fileKeys("1"),
				"s": "type=link mode=0777 uid=0 gid=0 size=2 link=c\\351",
			},
		},
		{
			name:     "empty layer",
			layers:   layers{{file("a", "1")}, {}, {file("b", "2")}},
			expected: map[string]string{"a": fileKeys("1"), "b": fileKeys("2")},
		},
		{
			name:     "paths written in other forms",
			layers:   layers{{dir("./d"), file("./d/a", "1"), file("/b", "1")}, {file("d/a", "2"), whiteout("./.wh.b")}},
			expected: map[string]string{"d": dirKeys, "d/a": fileKeys("2")},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var layers []Layer
			for _, entries := range tt.layers {
				layers = append(layers, testLayer(t, entries...))
			}
			dh, err := SpecUnioner{}.Union(t.Context(), layers)
			require.NoError(t, err)

			actual := written(t, dh)
			require.Contains(t, actual, ".")
			delete(actual, ".")
			for p, keys := range tt.expected {
				if assert.Contains(t, actual, p) {
					assert.ElementsMatch(t, strings.Fields(keys), actual[p], p)
				}
			}
			assert.Len(t, actual, len(tt.expected))
		})
	}
}

func TestUnionRoot(t *testing.T) {
	union := func(layers ...Layer) []string {
		dh, err := SpecUnioner{}.Union(t.Context(), layers)
		require.NoError(t, err)
		return written(t, dh)["."]
	}
	root := func(mode int64) entry { return dir(".").mode(mode) }

	assert.ElementsMatch(t, strings.Fields(dirKeys), union(testLayer(t, file("a", "1"))))
	assert.Contains(t, union(testLayer(t, root(0700)), testLayer(t, file("a", "1"))), "mode=0700")
	assert.Contains(t, union(testLayer(t, root(0700)), testLayer(t, root(0711))), "mode=0711")
}

func TestUnionErrors(t *testing.T) {
	_, err := SpecUnioner{}.Union(t.Context(), []Layer{testLayer(t, file("a", "1")), testLayer(t, hardlink("b", "missing"))})
	assert.ErrorContains(t, err, `layer 1: hardlink "b"`)

	_, err = SpecUnioner{}.Union(t.Context(), []Layer{{}})
	assert.ErrorContains(t, err, "no spec")

	spec, err := ReadLayer(bytes.NewReader(archive(t, file("a", "1"), hardlink("b", "a"))), append([]mtree.Keyword{"nlink"}, DefaultKeywords...))
	require.NoError(t, err)
	_, err = SpecUnioner{}.Union(t.Context(), []Layer{{Spec: spec}})
	assert.ErrorContains(t, err, "nlink")
}

// A union must not change the specs that it is given.
func TestUnionRepeatable(t *testing.T) {
	layers := []Layer{
		testLayer(t, dir("d"), file("d/a", "1"), file("d/b", "1"), hardlink("l", "d/a")),
		testLayer(t, dir("d").mode(0700), whiteout("d/.wh.a"), hardlink("m", "d/b"), file("z", "2").owner(1, 2)),
	}
	write := func() string {
		dh, err := SpecUnioner{}.Union(t.Context(), layers)
		require.NoError(t, err)
		var buf bytes.Buffer
		_, err = dh.WriteTo(&buf)
		require.NoError(t, err)
		return buf.String()
	}
	first := write()
	for range 10 {
		assert.Equal(t, first, write())
	}
}

func TestReadLayer(t *testing.T) {
	data := archive(t, file("a", "1"), whiteout(".wh.b"))

	r := bytes.NewReader(append(data, make([]byte, 100_000)...))
	spec, err := ReadLayer(r, nil)
	require.NoError(t, err)
	assert.Zero(t, r.Len(), "everything is to be read, for the digest of the layer")
	assert.Contains(t, written(t, spec), ".wh.b")

	_, err = ReadLayer(bytes.NewReader(data[:len(data)-1024-100]), nil)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)

	_, err = ReadLayer(bytes.NewReader(data), []mtree.Keyword{"type", "sha256digest"})
	assert.ErrorContains(t, err, "required")
}

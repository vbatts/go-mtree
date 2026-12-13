package mtree

import (
	"archive/tar"
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var layerKeywords = []Keyword{"type", "mode", "uid", "gid", "size", "link", "sha256digest", "xattr"}

// layerTar creates an archive of the given headers. Regular files have their
// own name as content, unless it is provided in contents.
func layerTar(t *testing.T, contents map[string]string, hdrs ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, hdr := range hdrs {
		var content string
		if hdr.Typeflag == tar.TypeReg {
			var ok bool
			if content, ok = contents[hdr.Name]; !ok {
				content = hdr.Name
			}
		}
		hdr.Size = int64(len(content))
		hdr.ModTime = time.Unix(1, 0)
		hdr.Format = tar.FormatPAX
		require.NoError(t, tw.WriteHeader(&hdr))
		_, err := io.WriteString(tw, content)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	return buf.Bytes()
}

func readStreamer(t *testing.T, str Streamer) *DirectoryHierarchy {
	t.Helper()
	_, err := io.Copy(io.Discard, str)
	require.NoError(t, err)
	require.NoError(t, str.Close())
	dh, err := str.Hierarchy()
	require.NoError(t, err)
	return dh
}

// keysByPath has the keyvals of each path, after a round trip through the
// written form of the spec.
func keysByPath(t *testing.T, dh *DirectoryHierarchy) map[string][]string {
	t.Helper()
	var buf bytes.Buffer
	_, err := dh.WriteTo(&buf)
	require.NoError(t, err)
	parsed, err := ParseSpec(&buf)
	require.NoError(t, err)

	paths := map[string][]string{}
	for _, e := range parsed.Entries {
		if e.Type != RelativeType && e.Type != FullType {
			continue
		}
		p, err := e.Path()
		require.NoError(t, err)
		require.NotContains(t, paths, p, "path is listed twice")
		paths[p] = KeyValToString(e.AllKeys())
	}
	return paths
}

func regHdr(name string) tar.Header {
	return tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0644}
}

func dirHdr(name string) tar.Header {
	return tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0755}
}

func linkHdr(name, target string) tar.Header {
	return tar.Header{Name: name, Linkname: target, Typeflag: tar.TypeLink, Mode: 0644}
}

func TestTarXattrs(t *testing.T) {
	hdr := regHdr("file")
	hdr.PAXRecords = map[string]string{
		"SCHILY.xattr.user.two":            "2",
		"SCHILY.xattr.user.one":            "1",
		"SCHILY.xattr.security.capability": "\x01\x00",
		"VENDOR.comment":                   "not an xattr",
	}
	archive := layerTar(t, nil, hdr)

	// more than once, as this used to depend on the iteration order of a map
	for range 10 {
		dh := readStreamer(t, NewTarStreamer(bytes.NewReader(archive), nil, []Keyword{"type", "xattr"}))
		assert.Equal(t, []string{
			"type=file",
			"xattr.security.capability=AQA=",
			"xattr.user.one=MQ==",
			"xattr.user.two=Mg==",
		}, keysByPath(t, dh)["file"])
	}
}

func TestTarRootEntry(t *testing.T) {
	for _, name := range []string{"./", "/"} {
		t.Run(name, func(t *testing.T) {
			root := dirHdr(name)
			root.Mode = 0700
			root.Uid = 42
			dh := readStreamer(t, NewTarStreamer(bytes.NewReader(layerTar(t, nil, root, regHdr("file"))), nil, layerKeywords))

			paths := keysByPath(t, dh)
			assert.Subset(t, paths["."], []string{"type=dir", "mode=0700", "uid=42"})
			assert.Subset(t, paths["file"], []string{"type=file", "mode=0644", "uid=0"})
		})
	}
}

// However paths are written in the archive, they are relative to the root.
func TestTarPathForms(t *testing.T) {
	for _, prefix := range []string{"", "./", "/"} {
		t.Run(prefix, func(t *testing.T) {
			archive := layerTar(t, nil,
				dirHdr(prefix+"etc/"),
				regHdr(prefix+"etc/conf"),
				regHdr(prefix+"top"),
				regHdr(prefix+"implied/dir/file"),
				linkHdr(prefix+"hardlink", prefix+"etc/conf"),
			)
			paths := keysByPath(t, readStreamer(t, NewTarStreamer(bytes.NewReader(archive), nil, layerKeywords)))

			var names []string
			for p := range paths {
				names = append(names, p)
			}
			assert.ElementsMatch(t, []string{".", "etc", "etc/conf", "top", "implied", "implied/dir", "implied/dir/file", "hardlink"}, names)
			assert.Equal(t, paths["etc/conf"], paths["hardlink"])
		})
	}
}

// A hardlink can be to a path that is itself a hardlink.
func TestTarHardlinkChain(t *testing.T) {
	archive := layerTar(t, nil, regHdr("a"), linkHdr("b", "a"), linkHdr("c", "./b"), linkHdr("d", "c"))
	for range 10 {
		dh := readStreamer(t, NewTarStreamer(bytes.NewReader(archive), nil, []Keyword{"type", "size", "nlink", "sha256digest"}))
		paths := keysByPath(t, dh)
		assert.Contains(t, paths["a"], "nlink=4")
		assert.Contains(t, paths["a"], "size=1")
		for _, link := range []string{"b", "c", "d"} {
			assert.Equal(t, paths["a"], paths[link], link)
		}
	}
}

func TestReproducibleTar(t *testing.T) {
	archive := layerTar(t, nil,
		dirHdr("./"), dirHdr("dir/"), regHdr("dir/b"), regHdr("dir/a"), dirHdr("dir/sub/"),
		regHdr("dir/sub/x"), dirHdr("a-dir/"), regHdr("with space"), regHdr("a.d"), regHdr("a"), linkHdr("link", "dir/a"))
	reordered := layerTar(t, nil,
		dirHdr("./"), regHdr("a"), dirHdr("a-dir/"), regHdr("a.d"), dirHdr("dir/"), dirHdr("dir/sub/"),
		regHdr("dir/sub/x"), regHdr("dir/a"), linkHdr("link", "dir/a"), regHdr("dir/b"), regHdr("with space"))

	opts := NewWalkOptionsFrom(layerKeywords).SetReproducible(true)
	write := func(archive []byte) string {
		var buf bytes.Buffer
		_, err := readStreamer(t, opts.TarStreamer(bytes.NewReader(archive))).WriteTo(&buf)
		require.NoError(t, err)
		return buf.String()
	}

	spec := write(archive)
	assert.Equal(t, spec, write(reordered))
	assert.NotContains(t, spec, "user:")
	assert.NotContains(t, spec, "machine:")
	assert.NotContains(t, spec, "date:")
	assert.Contains(t, spec, "keywords: type,mode")

	var names []string
	dh, err := ParseSpec(strings.NewReader(spec))
	require.NoError(t, err)
	for _, e := range dh.Entries {
		if e.Type == RelativeType {
			p, err := e.Path()
			require.NoError(t, err)
			names = append(names, p)
		}
	}
	assert.Equal(t, []string{".", "a", "a.d", "link", "with space", "a-dir", "dir", "dir/a", "dir/b", "dir/sub", "dir/sub/x"}, names)

	// opt-in
	var buf bytes.Buffer
	_, err = readStreamer(t, NewWalkOptionsFrom(layerKeywords).TarStreamer(bytes.NewReader(archive))).WriteTo(&buf)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "date:")
}

func TestReproducibleWalk(t *testing.T) {
	dh, err := NewWalkOptions().SetReproducible(true).Walk("testdata/collection")
	require.NoError(t, err)
	var buf bytes.Buffer
	_, err = dh.WriteTo(&buf)
	require.NoError(t, err)
	assert.NotContains(t, buf.String(), "date:")
	assert.NotContains(t, buf.String(), "tree:")

	// it is otherwise the same
	regular, err := NewWalkOptions().Walk("testdata/collection")
	require.NoError(t, err)
	diff, err := Compare(dh, regular, nil)
	require.NoError(t, err)
	assert.Empty(t, diff)
}

// An archive that is cut short must not pass for a smaller one.
func TestTarTruncated(t *testing.T) {
	archive := layerTar(t, nil, dirHdr("dir/"), regHdr("dir/one"), regHdr("dir/two"))
	// without the two blocks that mark the end, which is not an error
	noTrailer := archive[:len(archive)-1024]

	dh := readStreamer(t, NewTarStreamer(bytes.NewReader(noTrailer), nil, layerKeywords))
	assert.Len(t, keysByPath(t, dh), 4)

	for name, cut := range map[string]int{"content": 512 - 2, "header": 512 + 100} {
		t.Run(name, func(t *testing.T) {
			str := NewTarStreamer(bytes.NewReader(noTrailer[:len(noTrailer)-cut]), nil, layerKeywords)
			_, err := io.Copy(io.Discard, str)
			assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
		})
	}
}

// When a path is repeated, extracting the archive leaves the last one.
func TestTarRepeatedPath(t *testing.T) {
	second := regHdr("f")
	second.Mode = 0600

	for _, tt := range []struct {
		name     string
		hdrs     []tar.Header
		expected map[string][]string
	}{
		{"file", []tar.Header{regHdr("f"), second}, map[string][]string{
			"f": {"type=file", "mode=0600"},
		}},
		{"file to directory", []tar.Header{regHdr("f"), dirHdr("f/"), regHdr("f/c")}, map[string][]string{
			"f":   {"type=dir", "mode=0755"},
			"f/c": {"type=file", "mode=0644"},
		}},
		{"directory to file", []tar.Header{dirHdr("f/"), regHdr("f/c"), second}, map[string][]string{
			"f": {"type=file", "mode=0600"},
		}},
		{"hardlink to file", []tar.Header{regHdr("a"), linkHdr("f", "a"), second}, map[string][]string{
			"a": {"type=file", "mode=0644"},
			"f": {"type=file", "mode=0600"},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dh := readStreamer(t, NewTarStreamer(bytes.NewReader(layerTar(t, nil, tt.hdrs...)), nil, []Keyword{"type", "mode"}))
			paths := keysByPath(t, dh)
			delete(paths, ".")
			require.Len(t, paths, len(tt.expected))
			for p, kvs := range tt.expected {
				assert.ElementsMatch(t, kvs, paths[p], p)
			}
		})
	}
}

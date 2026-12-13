package mtree

import (
	"archive/tar"
	"bytes"
	"io"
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

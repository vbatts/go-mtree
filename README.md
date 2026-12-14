# go-mtree

[![Go](https://github.com/vbatts/go-mtree/actions/workflows/go.yml/badge.svg)](https://github.com/vbatts/go-mtree/actions/workflows/go.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/vbatts/go-mtree)](https://goreportcard.com/report/github.com/vbatts/go-mtree)

`mtree` is a filesystem hierarchy validation tooling and format.
This is a library and simple cli tool for [mtree(8)][mtree(8)] support.

While the traditional `mtree` cli utility is primarily on BSDs (FreeBSD,
openBSD, etc), even broader support for the `mtree` specification format is
provided with libarchive ([libarchive-formats(5)][libarchive-formats(5)]).

There is also an [mtree port for Linux][archiecobbs/mtree-port] though it is not widely packaged for Linux distributions.

There was a [Google Summer of Code project to create a portable library and parser for mtree](https://wiki.freebsd.org/SummerOfCode2015/mtreeParsingLibrary).
It is available at [github.com/mratajsky/libmtree](https://github.com/mratajsky/libmtree) and a [talk on it](https://papers.freebsd.org/2016/asiabsdcon/ratajsky-mtree-parsing/).

## Format

The BSD mtree specification is published in [mtree(5)][mtree(5)].

The format of hierarchy specification is consistent with the `# mtree v2.0` format.
Both the BSD `mtree` and libarchive ought to be interoperable with it with only one definite caveat.
On Linux, extended attributes (`xattr`) on files are often a critical aspect of the file, holding ACLs, capabilities, etc.
While FreeBSD filesystem do support `extattr`, this feature has not made its way into their `mtree`.

This implementation of mtree supports a few non-upstream "keyword"s, such as: `xattr` and `tar_time`.
If you include these keywords, the FreeBSD `mtree` will fail, as they are unknown keywords to that implementation.

To have `go-mtree` produce specifications that will be strictly compatible with the BSD `mtree`, use the `-bsd-keywords` flag when creating a manifest.
This will make sure that only the keywords supported by BSD `mtree` are used in the program.

### Typical form

With the standard keywords, plus say `sha256digest`, the hierarchy specification looks like:

```mtree
# .
/set type=file nlink=1 mode=0664 uid=1000 gid=100
. size=4096 type=dir mode=0755 nlink=6 time=1459370393.273231538
    LICENSE size=1502 mode=0644 time=1458851690.0 sha256digest=ef4e53d83096be56dc38dbf9bc8ba9e3068bec1ec37c179033d1e8f99a1c2a95
    README.md size=2820 mode=0644 time=1459370256.316148361 sha256digest=d9b955134d99f84b17c0a711ce507515cc93cd7080a9dcd50400e3d993d876ac

[...]
```

See the directory presently in, and the files present.
Along with each path, is provided the keywords and the unique values for each path.
Any common keyword and values are established in the `/set` command.

### Extended attributes form

```mtree
# .
/set type=file nlink=1 mode=0664 uid=1000 gid=1000
. size=4096 type=dir mode=0775 nlink=6 time=1459370191.11179595 xattr.security.selinux=dW5jb25maW5lZF91Om9iamVjdF9yOnVzZXJfaG9tZV90OnMwAA==
    LICENSE size=1502 time=1458851690.583562292 xattr.security.selinux=dW5jb25maW5lZF91Om9iamVjdF9yOnVzZXJfaG9tZV90OnMwAA==
    README.md size=2366 mode=0644 time=1459369604.0 xattr.security.selinux=dW5jb25maW5lZF91Om9iamVjdF9yOnVzZXJfaG9tZV90OnMwAA==

[...]
```

See the keyword prefixed with `xattr.` followed by the extended attribute's namespace and keyword.
This setup is consistent for use with Linux extended attributes as well as FreeBSD extended attributes.

Since extended attributes are an unordered hashmap, this approach allows for checking each `<namespace>.<key>` individually.

The value is the [base64 encoded][base64] of the value of the particular extended attribute.
Since the values themselves could be raw bytes, this approach avoids issues with encoding.

### Tar form

```mtree
# .
/set type=file mode=0664 uid=1000 gid=1000
. type=dir mode=0775 tar_time=1468430408.000000000

# samedir
samedir type=dir mode=0775 tar_time=1468000972.000000000
    file2 size=0 tar_time=1467999782.000000000
    file1 size=0 tar_time=1467999781.000000000
    
[...]
```

While `go-mtree` serves mainly as a library for upstream `mtree` support, `go-mtree` is also compatible with [tar archives][tar] (which is not an upstream feature).
This means that we can now create and validate a manifest by specifying a tar file.
More interestingly, this also means that we can create a manifest from an archive, and then validate this manifest against a filesystem hierarchy that's on disk, and vice versa.

Notice that for the output of creating a validation manifest from a tar file, the default behavior for evaluating a notion of time is to use the `tar_time` keyword.
In the "filesystem hierarchy" format of mtree, `time` is being evaluated with nanosecond precision.
However, GNU tar truncates a file's modification time to 1-second precision.
That is, if a file's full modification time is 123456789.123456789, the "tar time" equivalent would be 123456789.000000000.
This way, if you validate a manifest created using a tar file against an actual root directory, there will be no complaints from `go-mtree` so long as the 1-second precision time of a file in the root directory is the same.

## Usage

To use the Go programming language library, see [the docs][godoc].

To use the command line tool, first [build it](#Building), then the following.

### Create a manifest

This will also include the sha512 digest of the files.

```shell
gomtree validate -c -K sha512digest -p . > /tmp/root.mtree
```

With a tar file:

```shell
gomtree validate -c -K sha512digest -T sometarfile.tar > /tmp/tar.mtree
```

### Validate a manifest

```shell
gomtree validate -p . -f /tmp/root.mtree
```

With a tar file:

```shell
gomtree validate -T sometarfile.tar -f /tmp/root.mtree
```

### See the supported keywords

```shell
gomtree validate -list-keywords
Available keywords:
 uname
 sha1
 sha1digest
 sha256digest
 xattrs (not upstream)
 link (default)
 nlink (default)
 md5digest
 rmd160digest
 mode (default)
 cksum
 md5
 rmd160
 type (default)
 time (default)
 uid (default)
 gid (default)
 sha256
 sha384
 sha512
 xattr (not upstream)
 tar_time (not upstream)
 size (default)
 ripemd160digest
 sha384digest
 sha512digest
```

## Building

Either:

```shell
go install github.com/vbatts/go-mtree/cmd/gomtree@latest
```

or

```shell
git clone git://github.com/vbatts/go-mtree.git $GOPATH/src/github.com/vbatts/go-mtree
cd $GOPATH/src/github.com/vbatts/go-mtree
go build ./cmd/gomtree
```

### The `oci` subcommand

`gomtree oci` is provided by a separate executable, `gomtree-oci`.
It is in its own Go module, under [`./oci`](./oci), so that its dependencies are not imposed on users of the library or of `gomtree`.

```shell
make build.oci
```

`gomtree oci <args>` runs the `gomtree-oci` that is in the same directory as `gomtree`, or else the first in `$PATH`, with the arguments unchanged.
It can equally be run directly as `gomtree-oci <args>`.
Building it needs Go 1.26 or later.

`gomtree oci create` creates the specs of a container image, without unpacking it and without root.
The image is either in a registry, or in an [OCI image layout](https://github.com/opencontainers/image-spec/blob/main/image-layout.md) on disk:

```shell
gomtree oci create -o ./specs registry.example/app:1.4
gomtree oci create -o ./specs --platform linux/arm64 oci:./dir:1.4
```

The directory then has:

- `rootfs.mtree.gz`, the root filesystem with all layers applied
- `layer-0.mtree.gz` and so on, each layer as it is stored, with its whiteouts (`.wh.*`)
- `rootfs.json` and `layers.json`, the manifests for storing these in a registry as artifacts that refer to the image

For example, to check a directory against the image:

```shell
gunzip -k ./specs/rootfs.mtree.gz
sudo gomtree validate -f ./specs/rootfs.mtree -p ./rootfs
```

`gomtree oci push` creates the same specs, and stores them next to the image as two [artifacts](https://github.com/opencontainers/image-spec/blob/main/manifest.md#guidelines-for-artifact-usage) that refer to it.
The image itself does not change.

```shell
gomtree oci push registry.example/app:1.4
gomtree oci push --platform linux/arm64 registry.example/app:1.4
```

If the image already has specs with the same keywords then nothing is pushed, unless `--force` is used.

Registries without the [referrers API](https://github.com/opencontainers/distribution-spec/blob/main/spec.md#listing-referrers) list the artifacts in a tag like `sha256-<digest of the image>`, which clients have to update.
If several clients push artifacts for the same image at the same time, then one can undo the change of another.
`push` checks for this and tries again, but cannot rule it out.

The other commands read these specs, so without the layers of the image:

```shell
# the whole spec, the entry for a path, or all that is below it
gomtree oci show registry.example/app:1.4
gomtree oci show registry.example/app:1.4 /etc/passwd
gomtree oci show -r registry.example/app:1.4 /etc

# which layers added, changed or removed a path
gomtree oci history registry.example/app:1.4 /etc/passwd

# the differences between two images, or between an image and a directory
gomtree oci diff registry.example/app:1.4 registry.example/app:1.5
sudo gomtree oci validate -p ./rootfs registry.example/app:1.4
```

If an image has no specs, and you cannot push these, then use `--create` to create them each time.
The specs are only as trustworthy as whoever can push to the repository.

#### Keywords

By default the specs have the keywords `type`, `mode`, `uid`, `gid`, `size`, `link`, `sha256digest` and `xattr`.
Like with `gomtree validate`, `-K` adds keywords to these, `-R` removes them, and `-k` replaces all of them:

```shell
gomtree oci push -K sha1 -R xattr registry.example/app:1.4
```

`type`, `mode` and `link` cannot be removed, as the spec of the root filesystem depends on these.

To have other defaults, put them in `gomtree/oci.json` in your configuration directory, which is `~/.config` on Linux unless `$XDG_CONFIG_HOME` is set:

```json
{
  "add-keywords": ["sha1"],
  "remove-keywords": ["xattr"]
}
```

There can also be `use-keywords`. The options apply on top of this file.
Use `gomtree oci --config FILE` or `$GOMTREE_OCI_CONFIG` for another file, for example with `sudo`, which can have another home directory.

The file is only for creating specs, including with `--create`.
`diff` and `validate` compare all keywords of the specs that they read, other than with `-k` or `-R`:

```shell
sudo gomtree oci validate -R xattr -p ./rootfs registry.example/app:1.4
```

An image can have several specs with different keywords.
The one with the most is used, out of those that have all the keywords given with `-k` and `-K`.

#### Exit codes and credentials

`diff` and `validate` exit with 0 if there are no differences, 1 if there are, and 2 if there was an error.
Unlike `gomtree validate`, missing and extra files count as differences.
For the root filesystem of a running container, use `-x` to leave out what is mounted in it, such as `/proc`.

For registries that need it, all of these use the credentials stored by `docker login`.

### Build for many OS/Arch

```shell
make build.arches
```

## Testing

On Linux:

```shell
cd $GOPATH/src/github.com/vbatts/go-mtree
make
```

On FreeBSD:

```shell
cd $GOPATH/src/github.com/vbatts/go-mtree
gmake
```

## Related tools

[mtree(5)]: https://man.freebsd.org/cgi/man.cgi?query=mtree&sektion=5&format=html
[mtree(8)]: https://www.freebsd.org/cgi/man.cgi?mtree(8)
[libarchive-formats(5)]: https://www.freebsd.org/cgi/man.cgi?query=libarchive-formats&sektion=5&n=1
[archiecobbs/mtree-port]: https://github.com/archiecobbs/mtree-port
[godoc]: https://pkg.go.dev/github.com/vbatts/go-mtree
[tar]: http://man7.org/linux/man-pages/man1/tar.1.html
[base64]: https://tools.ietf.org/html/rfc4648

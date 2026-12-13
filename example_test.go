package mtree_test

import (
	"fmt"
	"io"
	"log"
	"os"

	"github.com/vbatts/go-mtree"
	"github.com/vbatts/go-mtree/pkg/govis"
)

func ExampleWalkOptions() {
	// Create a spec from a directory, adding sha256 and dropping time.
	dh, err := mtree.NewWalkOptions().
		AddKeywords("sha256digest").
		RemoveKeywords("time").
		Walk("/path/to/dir")
	if err != nil {
		log.Fatal(err)
	}
	if _, err := dh.WriteTo(os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func ExampleWalkOptions_Check() {
	// Validate a directory against a previously created spec.
	fh, err := os.Open("/path/to/spec.mtree")
	if err != nil {
		log.Fatal(err)
	}
	defer fh.Close()

	spec, err := mtree.ParseSpec(fh)
	if err != nil {
		log.Fatal(err)
	}

	deltas, err := mtree.NewWalkOptions().
		UseKeywords(spec.UsedKeywords()).
		Check("/path/to/dir", spec)
	if err != nil {
		log.Fatal(err)
	}
	for _, d := range deltas {
		log.Println(d)
	}
}

func ExampleNewHierarchy() {
	// Create a spec in plain code, without a filesystem tree or archive.
	dh := mtree.NewHierarchy()
	if err := dh.Add("usr/bin/foo", "type=file", "mode=0755"); err != nil {
		log.Fatal(err)
	}
	if err := dh.Add("usr/share/my file", "type=file", "size=3"); err != nil {
		log.Fatal(err)
	}
	if _, err := dh.WriteTo(os.Stdout); err != nil {
		log.Fatal(err)
	}
	// Output:
	// usr/bin/foo type=file mode=0755
	// usr/share/my\040file type=file size=3
}

func ExampleDirectoryHierarchy_Add() {
	dh := mtree.NewHierarchy()

	// Paths are encoded by Add.
	if err := dh.Add("usr/share/my file", "type=file", "size=3"); err != nil {
		log.Fatal(err)
	}

	// Values are not, so encode any that may contain whitespace or other
	// special characters.
	target, err := govis.Vis("my file", mtree.DefaultVisFlags)
	if err != nil {
		log.Fatal(err)
	}
	if err := dh.Add("usr/share/alias", "type=link", mtree.KeyVal("link="+target)); err != nil {
		log.Fatal(err)
	}

	if _, err := dh.WriteTo(os.Stdout); err != nil {
		log.Fatal(err)
	}
	// Output:
	// usr/share/my\040file type=file size=3
	// usr/share/alias type=link link=my\040file
}

func ExampleNewTarStreamer() {
	fh, err := os.Open("testdata/singlefile.tar")
	if err != nil {
		log.Fatal(err)
	}
	defer fh.Close()

	ts := mtree.NewTarStreamer(fh, nil, mtree.DefaultTarKeywords)

	// The archive must be read to the end before calling Hierarchy.
	if _, err := io.Copy(io.Discard, ts); err != nil {
		log.Fatal(err)
	}
	if err := ts.Close(); err != nil {
		log.Fatal(err)
	}

	dh, err := ts.Hierarchy()
	if err != nil {
		log.Fatal(err)
	}
	for _, e := range dh.Entries {
		if e.Type != mtree.RelativeType {
			continue
		}
		path, err := e.Path()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(path)
	}
	// Output:
	// .
	// singlefile
	// singlefile/dir2
	// singlefile/dir2/dir3
	// singlefile/dir2/dir3/file
}

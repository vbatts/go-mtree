// Package oci creates mtree specs for the layers and the root filesystem of OCI
// images, and stores them in registries as artifacts that refer to the image.
//
// It is a separate Go module from github.com/vbatts/go-mtree, so that only its
// users depend on the packages needed to work with images and registries. The
// gomtree-oci command is built on this package.
package oci

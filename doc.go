// Package mtree provides the structures and functions for creating mtree
// specifications, as well as comparing them for validation.
//
// # Creating a specification
//
// A specification is represented by a [DirectoryHierarchy], which can come from:
//
//   - a filesystem tree, with [WalkOptions] or the lower-level [Walk]
//   - a tar archive, with [WalkOptions.TarStreamer] or the lower-level
//     [NewTarStreamer]
//   - an existing mtree specification, with [ParseSpec]
//   - plain code, with [NewHierarchy] and [DirectoryHierarchy.Add]
//
// Use [DirectoryHierarchy.WriteTo] to write it out in the mtree format.
//
// # Validating
//
// Use [WalkOptions.Check] or [Check] to validate a filesystem tree against a
// specification, and [Compare] to compare any two specifications. Each returns
// a list of [InodeDelta], which is empty if there are no discrepancies.
package mtree

package webhook

import (
	"archive/tar"
	"fmt"
	"strings"
)

// checkArchiveEntry is the one rule for an entry of a source archive: a regular
// file or a folder, at a relative name inside the archive. `runos deploy` packs
// nothing else: it sends a link to a file as the file and leaves a link to a
// folder out. The upload check, the unpacking and the download all ask it.
// skip is true for the global header that `git archive` writes, which is no file.
func checkArchiveEntry(hdr *tar.Header) (skip bool, err error) {
	switch hdr.Typeflag {
	case tar.TypeReg, tar.TypeDir:
	case tar.TypeXGlobalHeader:
		return true, nil
	default:
		return false, fmt.Errorf("entry %q is %s: a source archive holds regular files and folders only", hdr.Name, archiveEntryKind(hdr.Typeflag))
	}
	if strings.HasPrefix(hdr.Name, "/") || tarEntryEscapes(hdr.Name) {
		return false, fmt.Errorf("invalid file path in tarball: %q", hdr.Name)
	}
	return false, nil
}

func archiveEntryKind(typeflag byte) string {
	switch typeflag {
	case tar.TypeSymlink:
		return "a symbolic link"
	case tar.TypeLink:
		return "a hard link"
	default:
		return "a special file"
	}
}

// checkAppEntryName holds the source archive of an app to what the CLI packs:
// no hidden file or folder. `.dockerignore` is the exception, because Conductor
// sends it with an app bundle. A build context of an image may have hidden files.
func checkAppEntryName(name string) error {
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") && part != "." && part != ".." && part != ".dockerignore" {
			return fmt.Errorf("entry %q is hidden: leave hidden files and folders out of the source of an app", name)
		}
	}
	return nil
}

// archiveTotals adds up the entries of an archive against the extraction limits.
type archiveTotals struct {
	entries int
	bytes   int64
}

func (t *archiveTotals) add(hdr *tar.Header) error {
	t.entries++
	if t.entries > MaxEntryCount {
		return fmt.Errorf("tarball has too many entries (limit %d)", MaxEntryCount)
	}
	if hdr.Size > MaxFileSize {
		return &entryTooLargeError{name: hdr.Name, size: hdr.Size}
	}
	t.bytes += hdr.Size
	if t.bytes > MaxTotalExtractedBytes {
		return fmt.Errorf("tarball decompresses to more than %d bytes: possible decompression bomb", MaxTotalExtractedBytes)
	}
	return nil
}

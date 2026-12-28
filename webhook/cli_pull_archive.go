package webhook

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
)

var windowsDrive = regexp.MustCompile(`^[A-Za-z]:/`)

// checkPullEntryName holds a stored archive to names that mean the same on every
// system that pulls it. A name can be read with "\" as a separator, without regard
// to capitals, and without a dot or a space at the end of a part. It also keeps out
// the RunOS files that the CLI never packs (runosNameAllowed).
func checkPullEntryName(name string, folder bool, appID string) error {
	slashed := strings.ReplaceAll(name, `\`, "/")
	if strings.HasPrefix(slashed, "/") || windowsDrive.MatchString(slashed) || tarEntryEscapes(slashed) {
		return fmt.Errorf("invalid file path in tarball: %q", name)
	}
	if err := checkAppEntryName(slashed); err != nil {
		return err
	}
	parts := strings.Split(path.Clean(slashed), "/")
	for i, part := range parts {
		if foldedName(part) == "git~1" { // the short name of .git on Windows
			return fmt.Errorf("invalid file path in tarball: %q", name)
		}
		if !runosNameAllowed(part, i == 0, folder || i < len(parts)-1, appID) {
			return fmt.Errorf("entry %q has the name of a RunOS file: rename it or leave it out of the source", name)
		}
	}
	return nil
}

// runosNameAllowed says whether one part of a name may be in the archive of appID. A
// pull writes the settings of the app itself, and the CLI leaves those out of the
// archive by their exact name at the top: these stay allowed there, and so do service
// files, which an app bundle can have. Settings of any other app do not.
func runosNameAllowed(part string, top, folder bool, appID string) bool {
	name := foldedName(part)
	if folder {
		if name == "overrides" {
			return !top || part == name
		}
		return !strings.HasPrefix(name, "runos.")
	}
	isYaml := strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")
	if !strings.HasPrefix(name, "runos.") || (!isYaml && !strings.HasSuffix(name, ".config.env")) || name == "runos.yml" {
		return true
	}
	if !top {
		return false
	}
	own := strings.HasPrefix(part, "runos.") && strings.HasSuffix(part, "."+appID+".yaml") && strings.Count(part, ".") == 3
	return part == "runos.yaml" || own || (isYaml && strings.HasPrefix(name, "runos.service."))
}

// foldedName is one part of a path as Windows and macOS compare it.
func foldedName(part string) string {
	part, _, _ = strings.Cut(part, ":")
	return strings.ToLower(strings.ToUpper(strings.TrimRight(part, ". ")))
}

// checkPullArchive reads a stored archive to its end and refuses one that a pull
// must not get. It holds no more than one entry header at a time.
func checkPullArchive(r io.Reader, appID string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("not a gzipped tarball: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var totals archiveTotals
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("tar read error: %w", err)
		}
		skip, err := checkArchiveEntry(hdr)
		if err != nil {
			return err
		}
		if err := totals.add(hdr); err != nil {
			return err
		}
		if skip {
			continue
		}
		if err := checkPullEntryName(hdr.Name, hdr.Typeflag == tar.TypeDir, appID); err != nil {
			return err
		}
	}
}

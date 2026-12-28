package webhook

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/clusteragent/agentstream"
	"github.com/runos-official/clusteragent/datastore"
)

const longSourceName = "src/a-folder-with-a-long-name/another-folder-with-a-long-name/a-third-folder-with-a-long-name/a file with a long name.txt"

// sourceArchive packs files the way `runos deploy` does (cli internal/deploy/tarball.go, the same file
// in v1.24.0 to v1.27.0): tar.FileInfoHeader, a folder before its files and with no slash after its
// name, and nothing but regular files and folders.
func sourceArchive(t *testing.T, folders, files []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(h *tar.Header, body string) {
		h.ModTime, h.Uname, h.Gname, h.Uid, h.Gid = time.Unix(1_700_000_000, 5000), "dev", "staff", 501, 20
		if err := tw.WriteHeader(h); err != nil {
			t.Fatalf("header %q: %v", h.Name, err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("body %q: %v", h.Name, err)
		}
	}
	for _, name := range folders {
		write(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}, "")
	}
	for _, name := range files {
		write(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(name))}, name)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// oddNames are names that a developer's own files can have on Linux or macOS.
func oddNames() []string {
	return []string{
		"Dockerfile", "a file.txt", "ünï-文.txt", `unit\x2dname.service`, "src/[id]/+page.svelte", "a:b.txt",
		"-dash", "$(name)", "two\nlines", "dot.", "space ", "a..b", "back`tick", "CON", longSourceName,
	}
}

func oddFolders() []string {
	return []string{"src", "src/[id]", "empty folder", filepath.Dir(filepath.Dir(longSourceName)), filepath.Dir(longSourceName)}
}

func TestSourceArchiveOfTheCLIIsUnpackedAsPacked(t *testing.T) {
	data := sourceArchive(t, oddFolders(), oddNames())
	if err := checkTarballLimits(data); err != nil {
		t.Fatalf("limits: %v", err)
	}
	if err := checkTarballContainment(data, true); err != nil {
		t.Fatalf("upload check: %v", err)
	}
	dest := t.TempDir()
	if err := extractTarball(data, dest); err != nil {
		t.Fatalf("unpack: %v", err)
	}
	for _, name := range oddNames() {
		p := filepath.Join(dest, name)
		if body, err := os.ReadFile(p); err != nil || string(body) != name {
			t.Errorf("%q: body %q, err %v", name, body, err)
			continue
		}
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("%q: mode %v, err %v, want 0755", name, info.Mode(), err)
		}
	}
	if info, err := os.Stat(filepath.Join(dest, "empty folder")); err != nil || !info.IsDir() {
		t.Errorf("the empty folder: %v", err)
	}
}

func TestSourceArchiveOfTheCLIIsTaken(t *testing.T) {
	for _, purpose := range []string{datastore.PurposeUpload, datastore.PurposeBuildImage} {
		t.Run(purpose, func(t *testing.T) {
			h := installSourceUpload(t, purpose)
			w := doUpload(t, sourceArchive(t, oddFolders(), oddNames()))
			if w.Code != http.StatusAccepted || (!h.cliStarted && !h.buildImgRun) {
				t.Fatalf("status %d %q, want 202 and a build", w.Code, w.Body.String())
			}
		})
	}
}

func installSourceUpload(t *testing.T, purpose string) *uploadHarness {
	t.Helper()
	token := legacyUploadToken()
	if purpose == datastore.PurposeBuildImage {
		token = buildImageToken("")
	}
	h := &uploadHarness{t: t, token: token, buildkitConfig: &agentstream.BuildKitConfig{HarborURL: "https://registry.example"}}
	h.install()
	return h
}

// otherKinds is one archive for each kind of entry a source archive does not hold.
func otherKinds(t *testing.T) map[string][]byte {
	dockerfile := tarEntry{name: "Dockerfile", typeflag: tar.TypeReg, body: "FROM alpine"}
	entry := func(e ...tarEntry) []byte { return buildTarGz(t, append([]tarEntry{dockerfile}, e...)) }
	return map[string][]byte{
		"symbolic link":             entry(tarEntry{name: "link", typeflag: tar.TypeSymlink, linkname: "Dockerfile"}),
		"symbolic link to a folder": entry(tarEntry{name: "a", typeflag: tar.TypeDir}, tarEntry{name: "link", typeflag: tar.TypeSymlink, linkname: "a"}),
		"hard link":                 entry(tarEntry{name: "link", typeflag: tar.TypeLink, linkname: "Dockerfile"}),
		"named pipe":                entry(tarEntry{name: "pipe", typeflag: tar.TypeFifo}),
		"character device":          entry(tarEntry{name: "null", typeflag: tar.TypeChar}),
		"block device":              entry(tarEntry{name: "disk", typeflag: tar.TypeBlock}),
		"rooted name":               entry(tarEntry{name: "/abs/file", typeflag: tar.TypeReg, body: "x"}),
		"several links": entry(
			tarEntry{name: "x/y", typeflag: tar.TypeDir},
			tarEntry{name: "x/y/up", typeflag: tar.TypeSymlink, linkname: "../.."},
			tarEntry{name: "out", typeflag: tar.TypeSymlink, linkname: "x/y/up/.."},
			tarEntry{name: "out/written.txt", typeflag: tar.TypeReg, body: "x"},
		),
	}
}

func TestSourceArchiveHoldsRegularFilesAndFoldersOnly(t *testing.T) {
	for name, data := range otherKinds(t) {
		t.Run(name, func(t *testing.T) {
			for _, purpose := range []string{datastore.PurposeUpload, datastore.PurposeBuildImage} {
				h := installSourceUpload(t, purpose)
				if w := doUpload(t, data); w.Code != http.StatusBadRequest {
					t.Errorf("%s: status %d, want 400", purpose, w.Code)
				}
				h.assertTerminalRefusal(t)
			}
			dest := filepath.Join(t.TempDir(), "app")
			if err := os.Mkdir(dest, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := extractTarball(data, dest); err == nil {
				t.Error("unpacking takes the archive")
			}
			countOutside(t, dest)
		})
	}
}

// `git archive` puts one global header in front. It is no file.
func TestSourceArchiveMayStartWithAGlobalHeader(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "0123456"}}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "Dockerfile", Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if tw.Close() != nil || gz.Close() != nil {
		t.Fatal("close the archive")
	}
	h := installSourceUpload(t, datastore.PurposeUpload)
	if w := doUpload(t, buf.Bytes()); w.Code != http.StatusAccepted || !h.cliStarted {
		t.Fatalf("status %d %q, want 202 and a build", w.Code, w.Body.String())
	}
	dest := t.TempDir()
	if err := extractTarball(buf.Bytes(), dest); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dest); len(left) != 1 {
		t.Errorf("unpacked %v, want the Dockerfile only", left)
	}
}

// Unpacking holds by itself: a link that is on disk already is never followed out of the folder.
func TestUnpackingIntoAFolderWithLinks(t *testing.T) {
	parent := t.TempDir()
	dest := filepath.Join(parent, "app")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"up": "..", "file": "../written.txt"} {
		if err := os.Symlink(target, filepath.Join(dest, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []tarEntry{{name: "file", typeflag: tar.TypeReg, body: "x"}, {name: "up/written.txt", typeflag: tar.TypeReg, body: "x"}, {name: "up/made", typeflag: tar.TypeDir}} {
		if err := extractTarball(buildTarGz(t, []tarEntry{e}), dest); err == nil {
			t.Errorf("%s: unpacking takes the archive", e.name)
		}
	}
	countOutside(t, dest)
}

func TestAnAppArchiveHoldsNoHiddenNames(t *testing.T) {
	for _, name := range []string{".git/config", "sub/.GIT/hooks/x", ".git", ".env", "src/..rest", "src/.cache/x", ".Dockerignore"} {
		data := buildTarGz(t, []tarEntry{{name: "Dockerfile", typeflag: tar.TypeReg}, {name: name, typeflag: tar.TypeReg, body: "x"}})
		h := installSourceUpload(t, datastore.PurposeUpload)
		if w := doUpload(t, data); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "hidden") {
			t.Errorf("%s: status %d %q, want 400 with the reason", name, w.Code, w.Body.String())
		}
		h.assertTerminalRefusal(t)
		h = installSourceUpload(t, datastore.PurposeBuildImage)
		if w := doUpload(t, data); w.Code != http.StatusAccepted || !h.buildImgRun {
			t.Errorf("%s: image build status %d, want 202", name, w.Code)
		}
	}
	// Conductor sends .dockerignore with an app bundle.
	data := buildTarGz(t, []tarEntry{{name: "./Dockerfile", typeflag: tar.TypeReg}, {name: ".dockerignore", typeflag: tar.TypeReg}, {name: "a.git/x", typeflag: tar.TypeReg}})
	installSourceUpload(t, datastore.PurposeUpload)
	if w := doUpload(t, data); w.Code != http.StatusAccepted {
		t.Errorf("names that are not hidden: status %d %q, want 202", w.Code, w.Body.String())
	}
}

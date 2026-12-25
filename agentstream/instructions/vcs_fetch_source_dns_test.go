package instructions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A search domain whose DNS server answers with an error stops the lookup of
// github.com before the name itself is asked. Git gets a resolver option for the
// public GitHub host only. A private host can need the search domains, so it
// keeps the settings of the pod.
func TestGitFetchSHA_AsksForThePublicGitHubNameFirst(t *testing.T) {
	for _, tc := range []struct {
		name, url, pod, want string
	}{
		{"public GitHub", "https://github.com/acme/app.git", "", "ndots:1"},
		{"public GitHub with credentials", "https://x-access-token:t@github.com/acme/app.git", "", "ndots:1"},
		{"the host name ignores case", "https://GitHub.com/acme/app.git", "", "ndots:1"},
		{"an option of the pod stays", "https://github.com/acme/app.git", "ndots:3 timeout:1", "ndots:3 timeout:1"},
		{"a private host", "https://git.example.internal/acme/app.git", "", ""},
		{"a host that ends the same", "https://notgithub.com/acme/app.git", "", ""},
		{"a host below github.com", "https://git.github.com/acme/app.git", "", ""},
		{"github.com as a prefix", "https://github.com.example.internal/acme/app.git", "", ""},
		{"github.com as the user name", "https://github.com@git.example.internal/acme/app.git", "", ""},
		{"another port", "https://github.com:8443/acme/app.git", "", ""},
		{"no TLS", "http://github.com/acme/app.git", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			seen := filepath.Join(bin, "seen")
			stub := "#!/bin/sh\necho \"[$RES_OPTIONS]\" >>'" + seen + "'\n"
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(stub), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("RES_OPTIONS", tc.pod)
			if err := gitFetchSHA(tc.url, strings.Repeat("a", 40), t.TempDir()); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(seen)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Repeat("["+tc.want+"]\n", 3); string(got) != want {
				t.Errorf("RES_OPTIONS of the three git steps = %q, want %q", got, want)
			}
		})
	}
}

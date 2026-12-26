package logsafe

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	// Each made-up password starts with first and ends with last.
	first = "Aa1"
	last  = "Zz9"
)

// sharedExamples calls check for each text of the list that every masking rule of
// RunOS is tried on: one to three addresses in one run of text.
func sharedExamples(check func(text string)) {
	specials := []string{"-", "@", ":", "/", "?", "#", "%40", ",", ";", "|", "@/", ":@", "/@:"}
	between := []string{",", ";", "|", `"`, "'", `","`, "','", `\n`, `\"`, "", "_", "&next=", "/", " ", "\n"}
	after := []string{"", ",", ";", ")", ",x", `","x`, " end", `\n`}
	leads := []string{"", "https://api.example.test/v1", "https://api.example.test:8443", "https://t0ken@git.example.test:22"}
	forms := []string{
		"redis://default:%s@cache-%d.example.test:6379",
		"amqp://user:%s@broker-%d.example.test:5672/vh",
		"redis://:%s@cache-%d.example.test",
		"smtp://me@corp.example.test:%s@mail-%d.example.test:587",
	}
	for _, sep := range between {
		for _, special := range specials {
			for count := 1; count <= 3; count++ {
				for kind := range forms {
					for _, lead := range leads {
						var list []string
						if lead != "" {
							list = append(list, lead)
						}
						for n := range count {
							list = append(list, fmt.Sprintf(forms[(kind+n)%len(forms)], first+special+last, n))
						}
						for _, end := range after {
							check(strings.Join(list, sep) + end)
						}
					}
				}
			}
		}
	}
}

func TestSharedExamples(t *testing.T) {
	for name, clean := range map[string]func(string) string{
		"mask":  func(text string) string { return MaskUserInfo(text, "***") },
		"error": func(text string) string { return Error(fmt.Errorf("step: %s", text)) },
	} {
		t.Run(name, func(t *testing.T) {
			tried, failed := 0, 0
			sharedExamples(func(text string) {
				tried++
				got := clean(text)
				for _, part := range []string{first, last, "t0ken"} {
					if strings.Contains(got, part) {
						if failed++; failed <= 5 {
							t.Errorf("%q => %q", text, got)
						}
						return
					}
				}
			})
			if tried != 15*13*3*4*4*8 {
				t.Errorf("tried %d texts", tried)
			}
			if failed > 0 {
				t.Errorf("%d of %d texts", failed, tried)
			}
		})
	}
}

func TestMaskUserInfo(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"two addresses", "a amqp://u:Pw9x@b.example.test:5672/vh and redis://:Pw9x@c.example.test b", "a amqp://***@b.example.test:5672/vh and redis://***@c.example.test b"},
		{"name alone", "https://t0ken@git.example.test/o/r.git", "https://***@git.example.test/o/r.git"},
		{"upper case", "AMQP://u:Pw9x@b.example.test:5672", "AMQP://***@b.example.test:5672"},
		{"JSON in JSON", `{\"url\":\"amqp://u:Pw%409x@b.example.test/%2F\"}`, `{\"url\":\"amqp://***@b.example.test/%2F\"}`},
		{"digits only", "amqp://u:12345@a.example.test,amqp://u:67890@b.example.test,", "amqp://***@b.example.test,"},
		{"address in a query", "https://a.example.test/go?to=redis://u:Pw9x@b.example.test/0", "https://a.example.test/go?to=redis://***@b.example.test/0"},
		{"mail address as name", "smtp://me@corp.example.test:pa/ss@mail.example.test", "smtp://***@mail.example.test"},
		{"port and path", "https://t0ken@git.example.test:22/users/x@y", "https://***@git.example.test:22/users/x@y"},
		{"port or password", "nats://a.example.test:4222,nats://b.example.test/users/x@y", "nats://***@y"},
		{"variable as scheme", "RUN fetch ${PROTO}://u:Pw9x@b.example.test/x", "RUN fetch ${PROTO}://***@b.example.test/x"},
		{"name with a slash", "https://t0/ken==@git.example.test/x", "https://***@git.example.test/x"},
		{"name with a domain", `https://CORP\user:Pw9x@git.example.test/x`, "https://***@git.example.test/x"},
		{"empty name and digits", "redis://:12/Pw9x@c.example.test and redis://:12?Pw9x@c.example.test/0", "redis://***@c.example.test and redis://***@c.example.test/0"},
		{"quote", `https://u:Pw"9@x@git.example.test/x "end"`, `https://***@git.example.test/x "end"`},
		{"blank", "https://u:Pw 9x@git.example.test/x end", "https://***@git.example.test/x end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MaskUserInfo(tc.in, "***"); got != tc.want {
				t.Errorf("MaskUserInfo(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMaskUserInfoLeavesTheRest(t *testing.T) {
	for _, text := range []string{
		"", "://", "a://", "exporting layers 2/5 done",
		"https://api.example.test/v1/users/x@y and ops@example.test and amqp://b.example.test:5672",
		"see https://host.example.test:8080/v1/users/x@y and mailto ops@example.test",
		"nats://a.example.test:4222,nats://b.example.test:4222;https://c.example.test/users?x=1|http://d.example.test:80/y,",
		"https://c.example.test/users/x@y,http://d.example.test:80/x@y;",
		"npm http fetch GET 200 https://registry.example.test/@scope%2fname 12ms",
		"go: downloading https://proxy.example.test/example.test/m/@v/v1.0.0.zip",
		"at file:///app/node_modules/@scope/name/index.js:12:3",
		`{"registry":"http://localhost:4873","name":"@scope/name"}`,
		"dial tcp://192.0.2.1:1234: connection refused, ask ops@example.test",
		"open http://[::1]:80 or ask ops@example.test",
		"listen on http://:8080 or ask ops@example.test",
		"nats://a:4222,nats://b:4222 connected, ask ops@example.test",
		"https://u:Pw\nops@example.test",
	} {
		if got := MaskUserInfo(text, "***"); got != text {
			t.Errorf("MaskUserInfo(%q) = %q", text, got)
		}
	}
}

func TestErrorShowsNoPartOfAQuery(t *testing.T) {
	for _, text := range []string{
		"get https://web/a?code=se@" + canary,
		"get https://a.example.com?code=se@" + canary,
		"get https://a.example.com:443#se@" + canary,
		"get https://u:p@api.example.com/a?code=se@" + canary,
		"get https://u:p@api.example.com/a#se@" + canary,
		"get https://u:Pw?9@api.example.com/a?code=se@" + canary,
		"get https://api.example.com:443/a?code=se@" + canary,
		"get https://a.example.com/x?code=1,https://u:p@b.example.com/y?code=se@" + canary,
	} {
		if got := Error(fmt.Errorf("step: %s", text)); strings.Contains(got, canary) {
			t.Errorf("Error(%q) = %q", text, got)
		}
	}
	got := Error(fmt.Errorf("get https://u:Pw?9/x@api.example.com:443/a?code=%s: refused", canary))
	if want := "get https://api.example.com:443/a refused"; got != want {
		t.Errorf("Error = %q, want %q", got, want)
	}
}

// A log line can be long, so the time must grow in step with it. A rule that starts
// again at each address needs minutes for these texts.
func TestMaskUserInfoIsFastOnLongTexts(t *testing.T) {
	const size = 2 << 20
	for _, unit := range []string{
		"a", " ", "\n", "@", ":", "/", "\"", "://", "a://", "a://b:c", "a://b:c ", "a://b:c\"", "a://b\\", "a://b:c@d,", "a://b:c@d:1", "a://b@c/d,",
		"a://b/c,", "a://b.c/d,", "a://b:1/c;", "a://b:c@d\n", "a://b:c?d#", "a://b@c:d/e@f,", "a://b:c \n@",
	} {
		for _, text := range []string{strings.Repeat(unit, size/len(unit)), "a://b:c" + strings.Repeat(unit, size/len(unit)) + "@d"} {
			done := make(chan struct{})
			go func() {
				MaskUserInfo(text, "***")
				replaceUserInfo(text, "", true)
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatalf("not ready after 20 s: a text of %q", unit)
			}
		}
	}
}

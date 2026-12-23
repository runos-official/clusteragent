package logsafe

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

const canary = "plain-looking-canary"

func TestErrorKeepsTheReasonAndDropsTheValue(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		keep []string
	}{
		"url error": {fmt.Errorf("step 1: %w", &url.Error{Op: "Get", URL: "https://api.example.com/a/b?code=" + canary, Err: errors.New("refused")}),
			[]string{"step 1", "https://api.example.com/a/b", "refused"}},
		"url as text": {fmt.Errorf("error sending request: %v", &url.Error{Op: "Post", URL: "https://192.0.2.1:443/exec?command=" + canary, Err: errors.New("timeout")}),
			[]string{"https://192.0.2.1:443/exec", "timeout"}},
		"url user": {errors.New("unable to access 'https://user:" + canary + "@git.example.com/x.git/': 403"),
			[]string{"https://git.example.com/x.git/", "403"}},
		"url user with a question mark": {errors.New("bad https://user:a?" + canary + "@git.example.com/x"), []string{"https://git.example.com/x"}},
		"postgres":                      {fmt.Errorf("query failed: %w", &pq.Error{Code: "22P02", Message: `invalid input syntax for type integer: "` + canary + `"`}), []string{"query failed", "22P02"}},
		"mysql":                         {fmt.Errorf("query failed: %w", &mysql.MySQLError{Number: 1062, Message: "Duplicate entry '" + canary + "' for key"}), []string{"query failed", "1062"}},
		"plain":                         {errors.New("context deadline exceeded"), []string{"context deadline exceeded"}},
	} {
		got := Error(tc.err)
		if strings.Contains(got, canary) {
			t.Errorf("%s: the log text holds the value: %s", name, got)
		}
		for _, k := range tc.keep {
			if !strings.Contains(got, k) {
				t.Errorf("%s: %q lost %q", name, got, k)
			}
		}
	}
	if got := Error(nil); got != "" {
		t.Errorf("Error(nil) = %q", got)
	}
}

func TestAPIErrorNamesOnlyTheReason(t *testing.T) {
	refused := apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, "app-env",
		field.ErrorList{field.Invalid(field.NewPath("data"), canary, "too long")})
	if !strings.Contains(refused.Error(), canary) {
		t.Fatal("the example does not quote the value, so it proves nothing")
	}
	if got := APIError(fmt.Errorf("create: %w", refused)); strings.Contains(got, canary) || !strings.Contains(got, "Invalid (422)") {
		t.Errorf("APIError = %q", got)
	}
	if got := APIError(errors.New("no route to host")); got != "no route to host" {
		t.Errorf("APIError of a transport error = %q", got)
	}
}

func TestWriterCutsURLsAndKeepsTheRest(t *testing.T) {
	var out strings.Builder
	line := "Error: Get \"https://user:" + canary + "@api.example.com/x?a=" + canary + "\": refused\n"
	n, err := Writer(&out).Write([]byte(line))
	if err != nil || n != len(line) {
		t.Fatalf("Write = %d, %v; the log package needs %d", n, err, len(line))
	}
	if got, want := out.String(), "Error: Get \"https://api.example.com/x\": refused\n"; got != want {
		t.Errorf("line = %q, want %q", got, want)
	}
}

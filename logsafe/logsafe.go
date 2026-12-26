// Package logsafe gives the text of an error for the pod log: its reason and its
// code, and no content that the full text can quote. The full text still goes to
// the control plane.
package logsafe

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// Error is the text of err without the user and the query of any URL, and with
// the code of a database error in place of its message.
func Error(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var postgres *pq.Error
	if errors.As(err, &postgres) {
		text = swap(text, postgres.Error(), fmt.Sprintf("postgres error %s (%s)", postgres.Code, postgres.Code.Name()))
	}
	var my *mysql.MySQLError
	if errors.As(err, &my) {
		text = swap(text, my.Error(), fmt.Sprintf("mysql error %d", my.Number))
	}
	return bareURLs(text)
}

// APIError is for a refused write. The answer of the API server can quote the
// document, so only the reason and the status code stay.
func APIError(err error) string {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		s := status.Status()
		return fmt.Sprintf("Kubernetes API refused it: %s (%d)", s.Reason, s.Code)
	}
	return Error(err)
}

func swap(text, unsafe, safe string) string {
	if !strings.Contains(text, unsafe) {
		return safe
	}
	return strings.ReplaceAll(text, unsafe, safe)
}

// bareURLs is text without the user and the query of any URL in it.
func bareURLs(text string) string {
	return urlRe.ReplaceAllStringFunc(replaceUserInfo(text, "", true), bareURL)
}

var urlRe = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>]+`)

func bareURL(raw string) string {
	scheme, rest, _ := strings.Cut(raw, "://")
	authority, path, hasPath := strings.Cut(rest, "/")
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		if strings.ContainsAny(authority[:at], "?#") {
			return scheme + "://***" // the text behind the @ can belong to the query
		}
		authority = authority[at+1:]
	}
	if hasPath {
		authority += "/" + path
	}
	if cut := strings.IndexAny(authority, "?#"); cut >= 0 {
		authority = authority[:cut]
	}
	return scheme + "://" + authority
}

// Writer passes each log line on to out, without the user and the query of any
// URL in it. The log package writes one line per call.
func Writer(out io.Writer) io.Writer { return writer{out} }

type writer struct{ out io.Writer }

func (w writer) Write(line []byte) (int, error) {
	if _, err := io.WriteString(w.out, bareURLs(string(line))); err != nil {
		return 0, err
	}
	return len(line), nil
}

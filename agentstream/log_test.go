package agentstream

import (
	"bytes"
	"encoding/base64"
	"errors"
	"log"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/runos-official/clusteragent/agentstream/instructions"
	"github.com/runos-official/clusteragent/agentstream/l2sec"
	"github.com/runos-official/clusteragent/commons"
)

func logOf(t *testing.T, run func()) string {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	run()
	return buf.String()
}

// The error of a handler goes to the control plane whole. The pod log gets its
// reason.
func TestHandlerErrorIsLoggedWithItsReason(t *testing.T) {
	const canary = "plain-looking-canary"
	const typ = "TEST_ERROR_HANDLER_DO_NOT_USE"
	instructions.Map[typ] = func(string) (string, string, error) {
		return "", "", &url.Error{Op: "Get", URL: "https://api.example.com/cb?code=" + canary, Err: errors.New("connection refused")}
	}
	t.Cleanup(func() { delete(instructions.Map, typ) })

	tag := uuid.New().String()
	got := logOf(t, func() {
		handleInstruction(&l2sec.ToClusterAgent{Tag: tag, Type: typ}, newLifetime(&fakeBidiStream{}))
	})
	if strings.Contains(got, canary) {
		t.Errorf("the log holds the value:\n%s", got)
	}
	for _, want := range []string{typ, tag, "https://api.example.com/cb", "connection refused"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lost %q:\n%s", want, got)
		}
	}
}

func TestSecretFileIsLoggedWithItsName(t *testing.T) {
	expected := strings.Repeat("ab", 32)
	payload, err := commons.JsonB64Encode(map[string]string{
		"fileContents": base64.StdEncoding.EncodeToString([]byte("1234")), "filename": "pin.txt",
		"expectedSHA256": expected, "namespace": "app-ns", "secretName": "app-pin",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := logOf(t, func() {
		if _, _, err := instructions.PutSecretFile(payload); err != nil {
			t.Error(err)
		}
	})
	if strings.Contains(got, expected) || strings.Contains(got, "03ac674216f3") {
		t.Errorf("the log holds a digest of the contents:\n%s", got)
	}
	if !strings.Contains(got, "SHA256 mismatch") || !strings.Contains(got, "app-pin") {
		t.Errorf("the log lost the reason or the name:\n%s", got)
	}
}

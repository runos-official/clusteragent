package agentstream

import (
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/runos-official/clusteragent/agentstream/instructions"
	"github.com/runos-official/clusteragent/agentstream/l2sec"
	"github.com/runos-official/clusteragent/commons"
)

// logMarker stands for a value that must not reach the log. No rule for names
// or shapes knows it.
const logMarker = "plain-looking-marker"

// logPathPayloads holds one request for each instruction type. The marker stands
// in every field that carries content.
func logPathPayloads() map[string]any {
	encoded := base64.StdEncoding.EncodeToString([]byte(logMarker))
	buildArgs := []any{map[string]any{"key": "WORD", "value": logMarker, "source": "app"}}
	connection := map[string]any{"username": "user", "password": logMarker, "host": "127.0.0.1", "port": 1, "databaseType": "postgres"}
	address := "http://127.0.0.1:1/x?word=" + logMarker
	return map[string]any{
		"WEB_REQUEST": map[string]any{"url": address, "method": "POST", "postData": logMarker, "headers": map[string]string{"X-Word": logMarker}},
		"WEB_REQUEST_FOLLOW": map[string]any{"url": address, "method": "POST", "formData": map[string]string{"word": logMarker},
			"headers": map[string]string{"X-Word": logMarker}, "loginCredentials": map[string]string{"username": "user", "password": logMarker}},
		"POD_VIEWER":              map[string]any{"searchTerm": "x", "unknown": logMarker},
		"PUT_SECRET_FILE":         map[string]any{"fileContents": encoded, "filename": "a.txt", "expectedSHA256": "00", "namespace": "app-ns", "secretName": "app-file"},
		"LIST_BUILD_JOBS":         map[string]any{"unknown": logMarker},
		"LIST_BUILD_LOGS":         map[string]any{"jobId": "job-1", "unknown": logMarker},
		"CREATE_CLI_DEPLOY_TOKEN": map[string]any{"osid": "app1", "cliUploadId": "upload-1", "buildArgs": buildArgs},
		"CREATE_CLI_PULL_TOKEN":   map[string]any{"osid": "app1", "cliUploadId": "upload-1", "unknown": logMarker},
		"LIST_CLI_ARCHIVES":       map[string]any{"osid": "app1", "unknown": logMarker},
		"VCS_FETCH_SOURCE": map[string]any{"osid": "app1", "sha": strings.Repeat("a1", 20), "repoCloneUrl": "https://git.example.com/a/b.git",
			"authHeader": "Authorization: Bearer " + logMarker, "branch": "main"},
		"VCS_BUILD":            map[string]any{"osid": "app1", "sha": strings.Repeat("a1", 20), "jobId": "job-1", "buildArgs": buildArgs},
		"HARBOR_IMAGE_EXISTS":  map[string]any{"osid": "app1", "tag": "tag", "unknown": logMarker},
		"SQL_SCHEMA":           map[string]any{"connection": connection, "refresh": true},
		"SQL_QUERY":            map[string]any{"connection": connection, "query": "SELECT '" + logMarker + "'"},
		"LIST_INGRESSES":       map[string]any{"unknown": logMarker},
		"LIST_CERTIFICATES":    map[string]any{"unknown": logMarker},
		"RUN_ONESHOT_JOB":      map[string]any{"runId": "run-1", "osid": "app1", "image": "registry.example.com/a:b", "command": []string{"tool", logMarker}},
		"ONESHOT_JOB_STATUS":   map[string]any{"runId": "run-1", "unknown": logMarker},
		"CLEANUP_ONESHOT_JOB":  map[string]any{"runId": "run-1", "unknown": logMarker},
		"RUN_READONLY_KUBECTL": map[string]any{"args": []string{"get", "pods", logMarker}},
		// The instruction of the stream tests stays registered for the whole run.
		blockingType: map[string]any{"unknown": logMarker},
	}
}

// TestNoInstructionLeavesContentInTheLog runs every instruction with the marker
// in its request and in the answer of every program. A new instruction type
// fails until it has a payload.
func TestNoInstructionLeavesContentInTheLog(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\necho 'printed " + logMarker + "'\necho 'failed " + logMarker + "' >&2\nexit 1\n"
	for _, tool := range []string{"git", "kubectl", "buildctl"} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")

	payloads := logPathPayloads()
	for typ := range instructions.StreamingMap {
		if _, ok := payloads[typ]; !ok {
			t.Errorf("%s has no payload: add one with the marker in every field that carries content", typ)
		}
	}
	for typ := range instructions.Map {
		payload, ok := payloads[typ]
		if !ok {
			t.Errorf("%s has no payload: add one with the marker in every field that carries content", typ)
			continue
		}
		t.Run(typ, func(t *testing.T) {
			encoded, err := commons.JsonB64Encode(payload)
			if err != nil {
				t.Fatal(err)
			}
			got := capturePrinted(t, func() string {
				return logOf(t, func() {
					safeHandleInstruction(&l2sec.ToClusterAgent{Tag: uuid.New().String(), Type: typ, JsonB64: encoded}, newLifetime(&fakeBidiStream{}))
				})
			})
			if !strings.Contains(got, typ) {
				t.Errorf("the log does not name the instruction:\n%s", got)
			}
			for _, line := range strings.Split(got, "\n") {
				if strings.Contains(line, logMarker) {
					t.Errorf("a log line holds the marker: %s", line)
				}
			}
		})
	}
}

// capturePrinted adds what run prints to stdout to what it returns.
func capturePrinted(t *testing.T, run func() string) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	printed := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(r); printed <- b }()
	logged := func() string {
		defer func() { os.Stdout = stdout; w.Close() }()
		return run()
	}()
	return logged + string(<-printed)
}

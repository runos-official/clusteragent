package datastore_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runos-official/clusteragent/buildkitclient"
	"github.com/runos-official/clusteragent/datastore"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktest "k8s.io/client-go/testing"
)

func TestImagePushJobStatus(t *testing.T) {
	datastore.SetupBuildTestDB(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "buildctl"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	client := fake.NewSimpleClientset()
	client.PrependReactor("get", "pods", func(_ ktest.Action) (bool, runtime.Object, error) {
		return true, &corev1.Pod{Status: corev1.PodStatus{PodIP: "127.0.0.1", Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}, nil
	})
	for _, tc := range []struct {
		name       string
		wantStatus string
	}{{"deploy-image", datastore.JobStatusBusy}, {"standalone", datastore.JobStatusSuccess}} {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.name
			if err := datastore.CreateBuildKitJob(id, "app", "", "", "tag"); err != nil {
				t.Fatal(err)
			}
			if err := buildkitclient.Build(context.Background(), client, buildkitclient.BuildConfig{AwaitDeploymentPatch: tc.wantStatus == datastore.JobStatusBusy, JobID: id, OSID: "app", Commit: "tag", LocalContextPath: dir, HarborURL: "registry.example.test"}); err != nil {
				t.Fatal(err)
			}
			row, err := datastore.GetBuildKitJob(id)
			if err != nil {
				t.Fatal(err)
			}
			if row.Status != tc.wantStatus || (row.CompletedAt != nil) != (row.Status == datastore.JobStatusSuccess) {
				t.Fatalf("after buildctl success: status=%s completed_at=%v", row.Status, row.CompletedAt)
			}
		})
	}
}

// The build log of the job keeps the output. The pod log gets sizes only.
func TestBuildLogsNamesAndSizes(t *testing.T) {
	const canary = "plain-looking-canary"
	datastore.SetupBuildTestDB(t)
	client := fake.NewSimpleClientset()
	client.PrependReactor("get", "pods", func(_ ktest.Action) (bool, runtime.Object, error) {
		return true, &corev1.Pod{Status: corev1.PodStatus{PodIP: "127.0.0.1", Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}, nil
	})
	for _, exit := range []string{"0", "1"} {
		dir := t.TempDir()
		script := "#!/bin/sh\necho 'RUN printed " + canary + "'\necho 'step failed " + canary + "' >&2\nexit " + exit + "\n"
		if err := os.WriteFile(filepath.Join(dir, "buildctl"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		id := "build-exit-" + exit
		if err := datastore.CreateBuildKitJob(id, "app", "", "", "tag"); err != nil {
			t.Fatal(err)
		}
		var podLog bytes.Buffer
		old := log.Writer()
		log.SetOutput(&podLog)
		err := buildkitclient.Build(context.Background(), client, buildkitclient.BuildConfig{JobID: id, OSID: "app", Commit: "tag",
			LocalContextPath: dir, HarborURL: "registry.example.test", BuildArgs: []datastore.BuildArg{{Key: "NPM_WORD", Value: "arg-" + canary}}})
		log.SetOutput(old)
		if (err != nil) != (exit == "1") {
			t.Fatalf("exit %s: error = %v", exit, err)
		}
		if got := podLog.String(); strings.Contains(got, canary) || !strings.Contains(got, "build-arg:NPM_WORD=") || !strings.Contains(got, "stderr: ") {
			t.Errorf("exit %s: pod log:\n%s", exit, got)
		}
		rows, err := datastore.QueryBuildKitLogs(datastore.QueryBuildKitLogsOptions{JobID: id, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var stored strings.Builder
		for _, row := range rows {
			stored.WriteString(row.LogEntry + "\n")
		}
		for _, want := range []string{"RUN printed " + canary, "step failed " + canary, "build-arg:NPM_WORD="} {
			if !strings.Contains(stored.String(), want) {
				t.Errorf("exit %s: the build log lost %q:\n%s", exit, want, stored.String())
			}
		}
		if strings.Contains(stored.String(), "arg-"+canary) {
			t.Errorf("exit %s: the build log holds the value of a build argument", exit)
		}
	}
}

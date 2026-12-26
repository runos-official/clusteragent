package instructions

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// readerCluster is a cluster where each new object gets a UID and each new pod
// is Ready at once. The state of the package starts as in a new agent process.
func readerCluster(t *testing.T, objects ...runtime.Object) *fake.Clientset {
	t.Helper()
	readerMu.Lock()
	readerLastUsed, readerRBACReconciled = time.Time{}, false
	readerMu.Unlock()
	client := fake.NewSimpleClientset(objects...)
	made := 0
	client.PrependReactor("create", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		object := action.(k8stesting.CreateAction).GetObject()
		if meta, ok := object.(metav1.Object); ok {
			made++
			meta.SetUID(types.UID(fmt.Sprintf("new-%d", made)))
		}
		if pod, ok := object.(*corev1.Pod); ok {
			pod.Status = readyStatus()
		}
		return false, nil, nil // the store of the fake keeps the object
	})
	return client
}

func readyStatus() corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}
}

// olderReaderPod is the running pod of an agent before v1.4.2, with its account.
func olderReaderPod() []runtime.Object {
	return []runtime.Object{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: readerSA, Namespace: Namespace, UID: "account"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: readerPod, Namespace: Namespace, UID: "older"}, Status: readyStatus()},
	}
}

// readerPodNow reads the pod, or gives nil when there is none.
func readerPodNow(t *testing.T, client *fake.Clientset) *corev1.Pod {
	t.Helper()
	pod, err := client.CoreV1().Pods(Namespace).Get(context.Background(), readerPod, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return pod
}

// wantController fails when kubectl drain would stop at the pod: it moves a
// running pod only when the pod names a controller. The reference must name the
// account by its real UID, or Kubernetes removes the pod.
func wantController(t *testing.T, client *fake.Clientset, pod *corev1.Pod) {
	t.Helper()
	if pod == nil {
		t.Fatal("there is no reader pod")
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		t.Fatal("the reader pod names no controller")
	}
	account, err := client.CoreV1().ServiceAccounts(Namespace).Get(context.Background(), readerSA, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if owner.APIVersion != "v1" || owner.Kind != "ServiceAccount" || owner.Name != readerSA || owner.UID != account.UID || owner.UID == "" {
		t.Errorf("the reader pod names %+v as its controller, want the account with UID %q", *owner, account.UID)
	}
}

func TestReaderPodNamesAController(t *testing.T) {
	client := readerCluster(t)
	if err := ensureReaderExecPod(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	wantController(t, client, readerPodNow(t, client))
}

func TestReaderPodOfAnOlderAgentGetsAController(t *testing.T) {
	client := readerCluster(t, olderReaderPod()...)
	if err := ensureReaderExecPod(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	pod := readerPodNow(t, client)
	wantController(t, client, pod)
	if pod.UID != "older" {
		t.Errorf("the running pod was replaced by %s", pod.UID)
	}
}

// A drain ends the pod while the assistant is in use. The next read waits for a
// new pod and does not use the one that goes.
func TestReadDuringADrainWaitsForANewReaderPod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		objects := olderReaderPod()
		going := metav1.Now()
		objects[1].(*corev1.Pod).DeletionTimestamp = &going
		client := readerCluster(t, objects...)
		time.AfterFunc(5*time.Second, func() {
			if err := client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), Namespace, readerPod); err != nil {
				t.Error(err)
			}
		})
		if err := ensureReaderExecPod(context.Background(), client); err != nil {
			t.Fatal(err)
		}
		pod := readerPodNow(t, client)
		wantController(t, client, pod)
		if pod.UID == "older" || pod.DeletionTimestamp != nil {
			t.Errorf("the read got the pod %s that goes", pod.UID)
		}
	})
}

// A node that shuts down ends its pods, and an ended pod does not start again.
func TestReadReplacesAReaderPodThatHasEnded(t *testing.T) {
	for _, phase := range []corev1.PodPhase{corev1.PodFailed, corev1.PodSucceeded} {
		t.Run(string(phase), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				objects := olderReaderPod()
				objects[1].(*corev1.Pod).Status = corev1.PodStatus{Phase: phase}
				client := readerCluster(t, objects...)
				if err := ensureReaderExecPod(context.Background(), client); err != nil {
					t.Fatal(err)
				}
				pod := readerPodNow(t, client)
				wantController(t, client, pod)
				if pod.UID == "older" {
					t.Error("the read got the pod that has ended")
				}
			})
		})
	}
}

// The agent restarts while its pod exists, and nobody asks the assistant again.
func TestReaderPodGoesAfterItsIdleTimeWhenTheAgentRestarted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := readerCluster(t, olderReaderPod()...)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go WatchReaderPod(ctx, client, func() bool { return true })
		synctest.Wait()
		wantController(t, client, readerPodNow(t, client))

		time.Sleep(readerIdleTTL - time.Minute)
		synctest.Wait()
		if readerPodNow(t, client) == nil {
			t.Fatal("the reader pod is gone before its idle time")
		}
		time.Sleep(time.Minute + readerReapInterval)
		synctest.Wait()
		if readerPodNow(t, client) != nil {
			t.Error("the reader pod is still there after its idle time")
		}
	})
}

func TestReaderPodInUseStays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := readerCluster(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go WatchReaderPod(ctx, client, func() bool { return true })
		synctest.Wait() // its first look is over, so it does not wait for the lock of a read
		for range 6 {   // one hour, with a read every ten minutes
			if err := ensureReaderExecPod(ctx, client); err != nil {
				t.Fatal(err)
			}
			first := readerPodNow(t, client).UID
			time.Sleep(10 * time.Minute)
			synctest.Wait()
			if pod := readerPodNow(t, client); pod == nil || pod.UID != first {
				t.Fatal("the reader pod went while the assistant was in use")
			}
		}
		time.Sleep(readerIdleTTL)
		synctest.Wait()
		if readerPodNow(t, client) != nil {
			t.Error("the reader pod is still there after its idle time")
		}
	})
}

// In a rolling update two agents run, and only one of them answers the
// assistant. The other one does not know about the reads, so it removes nothing.
func TestAnAgentThatDoesNotServeKeepsTheReaderPod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := readerCluster(t, olderReaderPod()...)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var serving atomic.Bool
		go WatchReaderPod(ctx, client, serving.Load)
		time.Sleep(time.Hour)
		synctest.Wait()
		wantController(t, client, readerPodNow(t, client))

		serving.Store(true)
		time.Sleep(readerIdleTTL - time.Minute)
		synctest.Wait()
		if readerPodNow(t, client) == nil {
			t.Fatal("the reader pod is gone before its idle time")
		}
		time.Sleep(time.Minute + 2*readerReapInterval)
		synctest.Wait()
		if readerPodNow(t, client) != nil {
			t.Error("the reader pod is still there after its idle time")
		}
	})
}

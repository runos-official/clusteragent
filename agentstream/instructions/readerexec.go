package instructions

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"reflect"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	k8s "k8s.io/client-go/kubernetes"
)

// Reader-exec surface for the read-only cluster assistant.
//
// The assistant runs ARBITRARY kubectl on behalf of the LLM. Rather than trust
// an argv allowlist, we run it inside a dedicated pod whose ONLY identity is a
// read-only ServiceAccount: no admin token is present, so kubectl can neither
// escalate (nothing stronger to steal via a local-file read) nor write (RBAC on
// the reader SA is the hard floor). The cluster agent (admin) only creates the
// RBAC + pod and execs into it; the exec'd kubectl authenticates as the pod's
// reader SA via the mounted token (tokenFile in the kubeconfig, so rotation is
// handled). One shared pod per cluster, lazily spawned and idle-reaped. It names
// its account as its controller, so it moves with the other pods when its node
// is drained; the next read makes a new one elsewhere.
const (
	// Namespace the RunOS platform runs in. Redeclared here because the
	// instructions package cannot import agentstream (import cycle), mirroring
	// how newClientset is duplicated in run_oneshot_job.go.
	Namespace = "runos"

	readerSA           = "runos-assistant-reader"
	readerClusterRole  = "runos-assistant-reader"
	readerPod          = "runos-assistant-reader-exec"
	readerKubeconfigCM = "runos-assistant-reader-kubeconfig"
	readerContainer    = "kubectl"

	readerIdleTTL      = 15 * time.Minute
	readerReadyTimeout = 90 * time.Second
	readerReapInterval = 2 * time.Minute
	readerPollInterval = 2 * time.Second
	readerWatchTimeout = 30 * time.Second // one look of WatchReaderPod
)

// defaultReaderImage must contain both a `kubectl` binary and a `sleep` (to keep
// the container alive). Overridable for private registries / version pinning.
const defaultReaderImage = "alpine/k8s:1.34.1"

func readerImage() string {
	if v := os.Getenv("ASSISTANT_KUBECTL_IMAGE"); v != "" {
		return v
	}
	return defaultReaderImage
}

var (
	readerMu             sync.Mutex // serializes ensure + lastUsed access
	readerLastUsed       time.Time
	readerRBACReconciled bool // per-process guard: reconcile RBAC + kubeconfig once
)

func boolPtr(b bool) *bool { return &b }

// ensureReaderExecPod makes the reader RBAC + pod exist and Ready, and records
// the access time for the idle reaper. Serialized so concurrent requests do not
// race on creation.
func ensureReaderExecPod(ctx context.Context, clientset k8s.Interface) error {
	readerMu.Lock()
	defer readerMu.Unlock()

	readerLastUsed = time.Now()

	// Reconcile RBAC + kubeconfig once per agent process (not gated on the pod
	// being absent), so a newer agent version's rule set / kubeconfig takes
	// effect on upgrade even when the shared reader pod from a prior version is
	// still running. Cheap: a Create that already exists only Updates on drift.
	if !readerRBACReconciled {
		if err := ensureReaderRBAC(ctx, clientset); err != nil {
			return err
		}
		if err := ensureReaderKubeconfig(ctx, clientset); err != nil {
			return err
		}
		readerRBACReconciled = true
	}

	pod, err := clientset.CoreV1().Pods(Namespace).Get(ctx, readerPod, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("get reader pod: %w", err)
	}
	if err == nil {
		if err := ownReaderPod(ctx, clientset, pod); err != nil {
			log.Printf("reader-exec: %v", err) // the pod still works for this read
		}
		if readerPodUsable(pod) {
			return nil
		}
	}
	return waitReaderPodReady(ctx, clientset)
}

// readerPodUsable reports whether a read can run in the pod. A pod that is being
// deleted, for example by a drain, is still Ready for a moment.
func readerPodUsable(pod *corev1.Pod) bool {
	return pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning && podReady(pod)
}

// readerPodOwner names the reader account as the controller of the pod. A drain
// refuses a node with a pod that names no controller. The pod cannot work
// without the account, and Kubernetes removes it together with the account.
func readerPodOwner(ctx context.Context, clientset k8s.Interface) (metav1.OwnerReference, error) {
	sa, err := clientset.CoreV1().ServiceAccounts(Namespace).Get(ctx, readerSA, metav1.GetOptions{})
	if err != nil {
		return metav1.OwnerReference{}, fmt.Errorf("get reader SA: %w", err)
	}
	return metav1.OwnerReference{APIVersion: "v1", Kind: "ServiceAccount", Name: sa.Name, UID: sa.UID, Controller: boolPtr(true)}, nil
}

// ownReaderPod gives a pod that an older agent made its controller, without a
// restart of the pod.
func ownReaderPod(ctx context.Context, clientset k8s.Interface, pod *corev1.Pod) error {
	if metav1.GetControllerOf(pod) != nil || pod.DeletionTimestamp != nil {
		return nil
	}
	owner, err := readerPodOwner(ctx, clientset)
	if err != nil {
		return err
	}
	// The UID makes the API server refuse the change for any other pod.
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"uid": pod.UID, "ownerReferences": append(pod.OwnerReferences, owner),
	}})
	if err != nil {
		return err
	}
	if _, err := clientset.CoreV1().Pods(Namespace).Patch(ctx, readerPod, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("give the reader pod a controller: %w", err)
	}
	return nil
}

func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// waitReaderPodReady waits until the pod is usable, and makes it when there is
// none: at once, or after a pod that is being deleted has gone. A pod that has
// ended never starts again, so it is deleted.
func waitReaderPodReady(ctx context.Context, clientset k8s.Interface) error {
	deadline := time.Now().Add(readerReadyTimeout)
	for {
		pod, err := clientset.CoreV1().Pods(Namespace).Get(ctx, readerPod, metav1.GetOptions{})
		if err == nil && readerPodUsable(pod) {
			return nil
		}
		if err == nil && pod.DeletionTimestamp == nil && (pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded) {
			if err := deleteReaderPod(ctx, clientset, pod); err != nil {
				return err
			}
		}
		if apierrors.IsNotFound(err) {
			owner, err := readerPodOwner(ctx, clientset)
			if err != nil {
				return err
			}
			if _, err := clientset.CoreV1().Pods(Namespace).Create(ctx, buildReaderPod(owner), metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("create reader pod: %w", err)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("reader-exec pod not ready within %s", readerReadyTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(readerPollInterval):
		}
	}
}

// WatchReaderPod looks after the shared reader pod from the start of the agent
// until ctx ends, so a pod that an earlier agent process left behind goes too.
// It gives a pod without a controller its controller, and deletes the pod after
// its idle time. RBAC + ConfigMap are cheap and kept. serving reports whether
// this agent answers the assistant: during a rolling update a second agent does
// not see the reads, so for it the idle time does not run.
func WatchReaderPod(ctx context.Context, clientset k8s.Interface, serving func() bool) {
	readerMu.Lock()
	if readerLastUsed.IsZero() {
		readerLastUsed = time.Now() // the last read before this process is not known
	}
	readerMu.Unlock()
	ticker := time.NewTicker(readerReapInterval)
	defer ticker.Stop()
	for {
		if err := watchReaderPodOnce(ctx, clientset, serving()); err != nil {
			log.Printf("reader-exec: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// watchReaderPodOnce holds the lock, so no read starts in a pod that it deletes.
func watchReaderPodOnce(ctx context.Context, clientset k8s.Interface, serving bool) error {
	readerMu.Lock()
	defer readerMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, readerWatchTimeout)
	defer cancel()
	if !serving {
		readerLastUsed = time.Now()
	}
	pod, err := clientset.CoreV1().Pods(Namespace).Get(ctx, readerPod, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get reader pod: %w", err)
	}
	idle := time.Since(readerLastUsed)
	if idle < readerIdleTTL {
		return ownReaderPod(ctx, clientset, pod)
	}
	if err := deleteReaderPod(ctx, clientset, pod); err != nil {
		return err
	}
	log.Printf("reader-exec: reaped idle pod after %s", idle.Round(time.Second))
	return nil
}

// deleteReaderPod deletes this pod, and no newer one with the same name.
func deleteReaderPod(ctx context.Context, clientset k8s.Interface, pod *corev1.Pod) error {
	err := clientset.CoreV1().Pods(Namespace).Delete(ctx, readerPod, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(pod.UID))})
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return fmt.Errorf("delete the reader pod: %w", err)
	}
	return nil
}

func buildReaderPod(owner metav1.OwnerReference) *corev1.Pod {
	labels := map[string]string{
		"app.kubernetes.io/managed-by": "runos",
		"runos.com/type":               "assistant-reader-exec",
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: readerPod, Namespace: Namespace, Labels: labels, OwnerReferences: []metav1.OwnerReference{owner}},
		Spec: corev1.PodSpec{
			ServiceAccountName:           readerSA,
			AutomountServiceAccountToken: boolPtr(true),
			RestartPolicy:                corev1.RestartPolicyAlways,
			Containers: []corev1.Container{{
				Name:    readerContainer,
				Image:   readerImage(),
				Command: []string{"sleep", "infinity"},
				Env:     []corev1.EnvVar{{Name: "KUBECONFIG", Value: "/kube/config"}},
				VolumeMounts: []corev1.VolumeMount{{
					Name: "kubeconfig", MountPath: "/kube", ReadOnly: true,
				}},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("10m"),
						corev1.ResourceMemory: resource.MustParse("32Mi"),
					},
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("250m"),
						corev1.ResourceMemory: resource.MustParse("128Mi"),
					},
				},
			}},
			Volumes: []corev1.Volume{{
				Name: "kubeconfig",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: readerKubeconfigCM},
					},
				},
			}},
		},
	}
}

// readerKubeconfig points kubectl at the in-cluster API using the pod's own
// mounted reader-SA token (tokenFile => re-read each call, so rotation is fine)
// and CA. No token value is embedded; the identity is the pod's reader SA.
const readerKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: incluster
  cluster:
    server: https://kubernetes.default.svc
    certificate-authority: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
contexts:
- name: incluster
  context:
    cluster: incluster
    user: reader
current-context: incluster
users:
- name: reader
  user:
    tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token
`

// ensureReaderKubeconfig reconciles the kubeconfig ConfigMap. Reconcile (not
// create-if-missing) so a kubeconfig change in a newer agent version takes
// effect on upgrade instead of being pinned to whatever the first agent wrote.
func ensureReaderKubeconfig(ctx context.Context, clientset k8s.Interface) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: readerKubeconfigCM, Namespace: Namespace},
		Data:       map[string]string{"config": readerKubeconfig},
	}
	_, err := clientset.CoreV1().ConfigMaps(Namespace).Create(ctx, cm, metav1.CreateOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create reader kubeconfig configmap: %w", err)
	}
	existing, getErr := clientset.CoreV1().ConfigMaps(Namespace).Get(ctx, readerKubeconfigCM, metav1.GetOptions{})
	if getErr != nil {
		return fmt.Errorf("get reader kubeconfig configmap: %w", getErr)
	}
	if existing.Data["config"] == readerKubeconfig {
		return nil
	}
	existing.Data = cm.Data
	if _, err := clientset.CoreV1().ConfigMaps(Namespace).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update reader kubeconfig configmap: %w", err)
	}
	return nil
}

// readerClusterRoleRules is the read-only rule set for the assistant reader.
// get/list/watch only and deliberately excludes core Secrets; bound alongside
// the built-in `view` role. No Secret objects live in the CRD groups below, so a
// "*" resources grant there is safe and stays maintainable as operators add CRDs.
func readerClusterRoleRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		// Cluster-scoped core reads that the built-in `view` role misses. No
		// core "*" and no secrets.
		{APIGroups: []string{""}, Resources: []string{"nodes", "namespaces", "persistentvolumes", "componentstatuses"}, Verbs: []string{"get", "list", "watch"}},
		// Kubelet metrics and stats for health/capacity diagnostics. Never
		// nodes/proxy: `get` on it reaches every GET endpoint of each kubelet
		// through the API server.
		{APIGroups: []string{""}, Resources: []string{"nodes/metrics", "nodes/stats"}, Verbs: []string{"get"}},
		{APIGroups: []string{"metrics.k8s.io"}, Resources: []string{"nodes", "pods"}, Verbs: []string{"get", "list"}},
		{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{"apiregistration.k8s.io"}, Resources: []string{"apiservices"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{"storage.k8s.io"}, Resources: []string{"*"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{"snapshot.storage.k8s.io"}, Resources: []string{"*"}, Verbs: []string{"get", "list", "watch"}},
		// RunOS operator / platform CRD groups.
		{APIGroups: []string{
			"postgresql.cnpg.io", "barmancloud.cnpg.io", "moco.cybozu.com", "kafka.strimzi.io",
			"clickhouse.altinity.com", "clickhouse-keeper.altinity.com",
			"rabbitmq.com", "minio.min.io", "sts.min.io",
			"cert-manager.io", "acme.cert-manager.io", "acme.runos.com",
			"traefik.io", "traefik.containo.us", "monitoring.coreos.com",
			"linstor.linbit.com", "internal.linstor.linbit.com", "piraeus.io",
			"nvidia.com", "nfd.k8s-sigs.io",
		}, Resources: []string{"*"}, Verbs: []string{"get", "list", "watch"}},
	}
}

// ensureReaderRBAC creates the read-only ServiceAccount and bindings if missing,
// and RECONCILES the ClusterRole rules so a newer agent version's rule set (e.g.
// a newly added operator API group) takes effect on upgrade rather than being
// stuck at whatever the first agent to run wrote (the "sticky RBAC" trap).
func ensureReaderRBAC(ctx context.Context, clientset k8s.Interface) error {
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: readerSA, Namespace: Namespace}}
	if _, err := clientset.CoreV1().ServiceAccounts(Namespace).Create(ctx, sa, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create reader SA: %w", err)
	}

	if err := reconcileReaderClusterRole(ctx, clientset); err != nil {
		return err
	}

	saSubject := []rbacv1.Subject{{Kind: "ServiceAccount", Name: readerSA, Namespace: Namespace}}
	bindings := []*rbacv1.ClusterRoleBinding{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "runos-assistant-reader-view"},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "view"},
			Subjects:   saSubject,
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "runos-assistant-reader"},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: readerClusterRole},
			Subjects:   saSubject,
		},
	}
	for _, b := range bindings {
		if _, err := clientset.RbacV1().ClusterRoleBindings().Create(ctx, b, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create reader ClusterRoleBinding %s: %w", b.Name, err)
		}
	}
	return nil
}

// reconcileReaderClusterRole creates the ClusterRole, or updates its rules in
// place if it already exists (roleRef on bindings is immutable, but a role's
// Rules are freely updatable, so this is the safe reconcile point).
func reconcileReaderClusterRole(ctx context.Context, clientset k8s.Interface) error {
	desired := readerClusterRoleRules()
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: readerClusterRole},
		Rules:      desired,
	}
	_, err := clientset.RbacV1().ClusterRoles().Create(ctx, role, metav1.CreateOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create reader ClusterRole: %w", err)
	}
	return updateReaderClusterRole(ctx, clientset, desired)
}

// UpdateExistingReaderRole gives the reader ClusterRole that an older agent
// wrote the rules of this agent. The agent calls it at its start, so a right
// that a new version drops does not stay until the next assistant read. A
// cluster that has no reader yet stays without one.
func UpdateExistingReaderRole(ctx context.Context, clientset k8s.Interface) error {
	readerMu.Lock() // an assistant read can update the same role
	defer readerMu.Unlock()
	err := updateReaderClusterRole(ctx, clientset, readerClusterRoleRules())
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func updateReaderClusterRole(ctx context.Context, clientset k8s.Interface, desired []rbacv1.PolicyRule) error {
	existing, err := clientset.RbacV1().ClusterRoles().Get(ctx, readerClusterRole, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get reader ClusterRole: %w", err)
	}
	if reflect.DeepEqual(existing.Rules, desired) {
		return nil // already up to date; skip the write (no audit/resourceVersion churn)
	}
	existing.Rules = desired
	if _, err := clientset.RbacV1().ClusterRoles().Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update reader ClusterRole: %w", err)
	}
	return nil
}

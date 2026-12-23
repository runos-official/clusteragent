package instructions

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func grants(rules []rbacv1.PolicyRule, group, resource string) bool {
	return slices.ContainsFunc(rules, func(r rbacv1.PolicyRule) bool {
		return slices.Contains(r.APIGroups, group) && slices.Contains(r.Resources, resource)
	})
}

// An agent update takes nodes/proxy away from the role that an older agent
// wrote: with it, the reader reached every GET endpoint of each kubelet
// (FCR 1152).
func TestReaderClusterRoleLosesTheKubeletProxyOnUpdate(t *testing.T) {
	old := rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: readerClusterRole},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"nodes/metrics", "nodes/stats", "nodes/proxy"}, Verbs: []string{"get"}},
		},
	}
	var written *rbacv1.ClusterRole
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure, Reason: metav1.StatusReasonAlreadyExists, Code: http.StatusConflict,
			})
		case http.MethodPut:
			written = &rbacv1.ClusterRole{}
			if err := json.NewDecoder(r.Body).Decode(written); err != nil {
				t.Errorf("decode the update: %v", err)
			}
			_ = json.NewEncoder(w).Encode(written)
		default:
			_ = json.NewEncoder(w).Encode(old)
		}
	}))
	defer server.Close()
	client, err := k8s.NewForConfig(&rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}

	if err := reconcileReaderClusterRole(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if written == nil {
		t.Fatal("the existing role was not updated")
	}
	for _, denied := range []string{"nodes/proxy", "secrets", "pods/exec", "pods/attach", "*"} {
		if grants(written.Rules, "", denied) {
			t.Errorf("the reader is granted %s", denied)
		}
	}
	for _, needed := range []string{"nodes", "nodes/metrics", "nodes/stats"} {
		if !grants(written.Rules, "", needed) {
			t.Errorf("the reader lost %s", needed)
		}
	}
	if !grants(written.Rules, "metrics.k8s.io", "nodes") || !grants(written.Rules, "metrics.k8s.io", "pods") {
		t.Error("the reader lost the metrics API")
	}
}

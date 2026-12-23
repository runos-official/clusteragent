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

// roleServer stands in for the API server. It holds the role that an older
// agent wrote, or none, and records each role that the agent writes.
type roleServer struct {
	exists  bool
	created int
	written *rbacv1.ClusterRole
}

func (s *roleServer) client(t *testing.T) *k8s.Clientset {
	t.Helper()
	old := rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: readerClusterRole},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"nodes/metrics", "nodes/stats", "nodes/proxy"}, Verbs: []string{"get"}},
		},
	}
	refuse := func(w http.ResponseWriter, code int, reason metav1.StatusReason) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusFailure, Reason: reason, Code: int32(code),
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			s.created++
			refuse(w, http.StatusConflict, metav1.StatusReasonAlreadyExists)
		case http.MethodPut:
			s.written = &rbacv1.ClusterRole{}
			if err := json.NewDecoder(r.Body).Decode(s.written); err != nil {
				t.Errorf("decode the update: %v", err)
			}
			_ = json.NewEncoder(w).Encode(s.written)
		default:
			if !s.exists {
				refuse(w, http.StatusNotFound, metav1.StatusReasonNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(old)
		}
	}))
	t.Cleanup(server.Close)
	client, err := k8s.NewForConfig(&rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// An agent update takes nodes/proxy away from the role that an older agent
// wrote: with it, the reader reached every GET endpoint of each kubelet. The
// agent does so at its start, and also before an assistant read (FCR 1152).
func TestReaderClusterRoleLosesTheKubeletProxyOnUpdate(t *testing.T) {
	for name, update := range map[string]func(context.Context, *k8s.Clientset) error{
		"at the agent start":       func(ctx context.Context, c *k8s.Clientset) error { return UpdateExistingReaderRole(ctx, c) },
		"before an assistant read": reconcileReaderClusterRole,
	} {
		t.Run(name, func(t *testing.T) {
			server := &roleServer{exists: true}
			if err := update(context.Background(), server.client(t)); err != nil {
				t.Fatal(err)
			}
			if server.written == nil {
				t.Fatal("the existing role was not updated")
			}
			rules := server.written.Rules
			for _, denied := range []string{"nodes/proxy", "secrets", "pods/exec", "pods/attach", "*"} {
				if grants(rules, "", denied) {
					t.Errorf("the reader is granted %s", denied)
				}
			}
			for _, needed := range []string{"nodes", "nodes/metrics", "nodes/stats"} {
				if !grants(rules, "", needed) {
					t.Errorf("the reader lost %s", needed)
				}
			}
			if !grants(rules, "metrics.k8s.io", "nodes") || !grants(rules, "metrics.k8s.io", "pods") {
				t.Error("the reader lost the metrics API")
			}
		})
	}
}

// A cluster where nobody used the assistant has no reader, and the agent start
// must not make one.
func TestAgentStartCreatesNoReaderRole(t *testing.T) {
	server := &roleServer{}
	if err := UpdateExistingReaderRole(context.Background(), server.client(t)); err != nil {
		t.Fatalf("a missing role is an error: %v", err)
	}
	if server.created != 0 || server.written != nil {
		t.Errorf("the agent start wrote a reader role: %d creates, update %v", server.created, server.written)
	}
}

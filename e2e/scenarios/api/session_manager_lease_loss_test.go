//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type failoverMetadata struct {
	Name, Namespace, UID string
	DeletionTimestamp    *time.Time
	OwnerReferences      []struct {
		Kind, Name, UID string
		Controller      bool
	}
}

func (m failoverMetadata) controller(kind string) (string, string) {
	for _, o := range m.OwnerReferences {
		if o.Controller && o.Kind == kind {
			return o.Name, o.UID
		}
	}
	return "", ""
}

func TestSessionManagerLeaseLoss(t *testing.T) {
	ns, id := os.Getenv("E2E_PARAM_MANAGER_NAMESPACE"), os.Getenv("E2E_PARAM_MANAGER_ID")
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" || strings.TrimSpace(os.Getenv("E2E_KUBECTL")) == "" ||
		!regexp.MustCompile("^ccplant-pr-[1-9][0-9]*$").MatchString(ns) || strings.TrimSpace(id) == "" {
		t.Fatal("requires live_session=true, E2E_KUBECTL for ccplant-session-dev, manager_id and a dedicated ccplant-pr-<number> manager_namespace")
	}
	c := client(t)
	kubectl := func(input string, args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()
		cmd := apitest.KubectlCommand(ctx, ns, args...)
		if input != "" {
			cmd.Stdin = strings.NewReader(input)
		}
		data, err := cmd.Output()
		if err != nil {
			t.Fatalf("kubectl %s in %s: %v", args[0], ns, err)
		}
		return data
	}
	get := func(out any, args ...string) {
		t.Helper()
		if err := json.Unmarshal(kubectl("", append(append([]string{"get"}, args...), "-o", "json")...), out); err != nil {
			t.Fatal(err)
		}
	}
	online := func() bool {
		var result struct {
			Managers []struct {
				Manager struct{ ID string }
				Online  bool
			} `json:"session_managers"`
		}
		request(t, c, http.MethodGet, "/session-pools/status", nil, &result, http.StatusOK)
		for _, m := range result.Managers {
			if m.Manager.ID == id {
				return m.Online
			}
		}
		return false
	}
	const selector = "app.kubernetes.io/component=session-manager"
	type deployment struct {
		Metadata failoverMetadata
		Spec     struct{ Replicas int }
		Status   struct{ ReadyReplicas, AvailableReplicas, UpdatedReplicas, Replicas int }
	}
	current := func() deployment {
		var list struct{ Items []deployment }
		get(&list, "deployments", "-l", selector)
		if len(list.Items) != 1 {
			t.Fatal("expected exactly one preview Manager deployment")
		}
		d := list.Items[0]
		if d.Metadata.Namespace != ns || d.Metadata.UID == "" || d.Metadata.DeletionTimestamp != nil || d.Spec.Replicas < 1 {
			t.Fatal("invalid preview deployment")
		}
		return d
	}
	d := current()
	ready := func(now deployment) bool {
		n := d.Spec.Replicas
		if now.Metadata.UID != d.Metadata.UID || now.Spec.Replicas != n {
			t.Fatal("Manager deployment changed during failover")
		}
		s := now.Status
		return s.ReadyReplicas == n && s.AvailableReplicas == n && s.UpdatedReplicas == n && s.Replicas == n
	}
	lease := func() string {
		var l struct {
			Metadata failoverMetadata
			Spec     struct {
				HolderIdentity       string
				RenewTime            time.Time
				LeaseDurationSeconds int
			}
		}
		get(&l, "lease.coordination.k8s.io", d.Metadata.Name)
		if l.Metadata.Namespace != ns || l.Metadata.Name != d.Metadata.Name || l.Metadata.DeletionTimestamp != nil {
			t.Fatal("unexpected Manager lease")
		}
		if time.Since(l.Spec.RenewTime) >= time.Duration(l.Spec.LeaseDurationSeconds)*time.Second {
			return ""
		}
		return l.Spec.HolderIdentity
	}
	leader := func(name string) failoverMetadata {
		if !regexp.MustCompile("^[a-z0-9][-a-z0-9.]*$").MatchString(name) {
			t.Fatal("invalid lease holder")
		}
		var pod, rs struct{ Metadata failoverMetadata }
		get(&pod, "pod", name)
		p := pod.Metadata
		rsName, rsUID := p.controller("ReplicaSet")
		if p.Name != name || p.Namespace != ns || p.UID == "" || p.DeletionTimestamp != nil || rsName == "" || rsUID == "" {
			t.Fatal("invalid leader pod")
		}
		get(&rs, "replicaset", rsName)
		owner, uid := rs.Metadata.controller("Deployment")
		if rs.Metadata.Namespace != ns || rs.Metadata.UID != rsUID || owner != d.Metadata.Name || uid != d.Metadata.UID {
			t.Fatal("lease holder does not belong to preview Manager")
		}
		return p
	}
	// Observer logs the first accepted heartbeat on each new leadership term.
	target := regexp.MustCompile(`\btarget_id"?(?:=|:)\s*"?` + regexp.QuoteMeta(id) + `"?(?:[ ,}]|$)`)
	kind := regexp.MustCompile(`\bkind"?(?:=|:)\s*"?manager"?(?:[ ,}]|$)`)
	accepted := func(name string, since time.Time) time.Time {
		args := []string{"logs", name, "-c", "session-manager", "--timestamps"}
		if !since.IsZero() {
			args = append(args, "--since-time="+since.UTC().Format(time.RFC3339Nano))
		}
		var last time.Time
		for _, line := range strings.Split(string(kubectl("", args...)), "\n") {
			stamp, body, _ := strings.Cut(line, " ")
			if strings.Contains(body, "heartbeat accepted") && kind.MatchString(body) && target.MatchString(body) {
				at, err := time.Parse(time.RFC3339Nano, stamp)
				if err == nil && at.After(since) {
					last = at
				}
			}
		}
		return last
	}
	old := lease()
	if old == "" || !ready(d) || !online() {
		t.Fatal("preview must have a live lease, online Manager and all replicas ready")
	}
	pod := leader(old)
	if accepted(old, time.Time{}).IsZero() {
		t.Fatal("leader has no accepted heartbeat for requested Manager")
	}
	if lease() != old {
		t.Fatal("leadership changed before deletion")
	}
	start := time.Now()
	// Server-side preconditions protect against Pod name reuse between GET and DELETE.
	options, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"uid": pod.UID}})
	kubectl(string(options), "delete", "--raw", "/api/v1/namespaces/"+ns+"/pods/"+old, "-f", "-")
	for time.Since(start) < 4*time.Minute {
		time.Sleep(3 * time.Second)
		next := lease()
		if next == "" || next == old {
			continue
		}
		replacement := leader(next)
		if replacement.UID == pod.UID {
			t.Fatal("unchanged leader UID")
		}
		at := accepted(next, start)
		if !at.IsZero() && ready(current()) && online() && lease() == next {
			t.Logf("replicas=%d leader %s -> %s, heartbeat resumed after %s, online and fully ready after %s", d.Spec.Replicas, old, next, at.Sub(start), time.Since(start))
			return
		}
	}
	t.Fatalf("Manager %s did not recover after losing leader %s", id, old)
}

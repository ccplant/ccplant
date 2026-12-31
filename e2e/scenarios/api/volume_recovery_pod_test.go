//go:build e2e

package api_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

// Resolve a single managed session container and the actual claim mounted at
// workdir. A matching name alone cannot distinguish a newly-created PVC.
type volumePod struct{ Name, UID, Claim, ClaimUID, OwnerUID string }

func (s *volumeSession) pod(t *testing.T, previous string, timeout time.Duration) volumePod {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		data, err := apitest.KubectlCommand(ctx, s.namespace, "get", "pods", "-l", "agentapi.proxy/session-id="+s.runner, "-o", "json").Output()
		cancel()
		if err != nil {
			t.Fatalf("query test Pod: %v", err)
		}
		var list struct {
			Items []struct {
				Metadata struct {
					Name, Namespace, UID, DeletionTimestamp string
					Labels                                  map[string]string
					OwnerReferences                         []struct {
						Kind, UID  string
						Controller bool
					}
				}
				Spec struct {
					Volumes []struct {
						Name                  string
						PersistentVolumeClaim *struct{ ClaimName string }
					}
					Containers []struct {
						Name         string
						VolumeMounts []struct{ Name, MountPath string }
					}
				}
				Status struct {
					Phase             string
					ContainerStatuses []struct {
						Name  string
						Ready bool
					}
				}
			}
		}
		if json.Unmarshal(data, &list) != nil || len(list.Items) > 1 {
			t.Fatal("expected exactly one unambiguous Pod for the test runner")
		}
		if len(list.Items) == 1 {
			p := list.Items[0]
			meta := p.Metadata
			if meta.Namespace != s.namespace || meta.Name == "" || meta.UID == "" ||
				meta.Labels["agentapi.proxy/session-id"] != s.runner ||
				meta.Labels["app.kubernetes.io/name"] != "agentapi-session" ||
				meta.Labels["app.kubernetes.io/managed-by"] != "agentapi-proxy" {
				t.Fatal("refusing to touch a Pod without matching runner ownership")
			}
			ready := false
			for _, cs := range p.Status.ContainerStatuses {
				if cs.Name == "agentapi" {
					ready = cs.Ready
				}
			}
			if meta.UID != previous && meta.DeletionTimestamp == "" && ready && p.Status.Phase == "Running" {
				ref := volumePod{Name: meta.Name, UID: meta.UID}
				for _, o := range meta.OwnerReferences {
					if o.Kind == "ReplicaSet" && o.Controller {
						ref.OwnerUID = o.UID
					}
				}
				mount := false
				for _, c := range p.Spec.Containers {
					if c.Name == "agentapi" {
						for _, v := range c.VolumeMounts {
							if v.Name == "workdir" && v.MountPath == "/home/agentapi/workdir" {
								mount = true
							}
						}
					}
				}
				for _, v := range p.Spec.Volumes {
					if v.Name == "workdir" && v.PersistentVolumeClaim != nil {
						ref.Claim = v.PersistentVolumeClaim.ClaimName
					}
				}
				if ref.OwnerUID == "" || ref.Claim == "" || !mount {
					t.Fatal("test Pod lacks a ReplicaSet owner or a workspace PVC")
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				data, err := apitest.KubectlCommand(ctx, s.namespace, "get", "pvc", ref.Claim, "-o", "json").Output()
				cancel()
				var pvc struct {
					Metadata struct{ Name, Namespace, UID string }
					Status   struct{ Phase string }
				}
				if err != nil || json.Unmarshal(data, &pvc) != nil || pvc.Metadata.Name != ref.Claim || pvc.Metadata.Namespace != s.namespace || pvc.Metadata.UID == "" || pvc.Status.Phase != "Bound" {
					t.Fatal("could not verify the workspace PVC")
				}
				ref.ClaimUID = pvc.Metadata.UID
				return ref
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for a distinct, ready agent Pod")
		}
		time.Sleep(4 * time.Second)
	}
}

type volumeState struct {
	Archive, BootArchive string
	Unprompted           bool
	Calls, Prompts       int
}

//go:embed testdata/volume_recovery_inspector.cjs
var volumeInspector string

func (s *volumeSession) inspect(t *testing.T, pod volumePod, action string) volumeState {
	t.Helper()
	// A failed delete still needs SIGCONT, even if the test context expired.
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := apitest.KubectlCommand(ctx, s.namespace, "exec", pod.Name, "-c", "agentapi", "--", "node", "-e", volumeInspector,
		s.namespace, s.runner, s.id, s.thread, s.tag, pod.Name, s.original.Name, action)
	data, err := cmd.Output()
	var state volumeState
	if err != nil || json.Unmarshal(data, &state) != nil {
		t.Fatalf("verify workspace and volume in %s (%s): %v", pod.Name, action, err)
	}
	return state
}

func (s *volumeSession) replacePod(t *testing.T, digest string) volumePod {
	t.Helper()
	if os.Getenv("E2E_PARAM_LIVE_SESSION") != "true" || os.Getenv("E2E_PARAM_ALLOW_POD_REPLACEMENT") != "true" {
		t.Fatal("refusing Pod replacement without explicit opt-in")
	}
	// Revalidate ownership at all three boundaries before pausing any process.
	requireVolumePreview(t, s.c, s.namespace)
	requirePublicRoute(t, s.c, s.tag, s.id)
	owners := runnerOwners(t, s.c, s.id)
	if len(owners) != 1 || owners[0].ID != s.runner || owners[0].Pool != s.namespace || owners[0].Status != "running" {
		t.Fatal("test session no longer owns its original runner")
	}
	pod := s.original
	if s.pod(t, "", 30*time.Second) != pod {
		t.Fatal("test Pod changed before replacement")
	}
	// Zero grace may still let a SIGTERM handler run. The inspector checks
	// the per-run workspace proof and archive digest, then stops only the
	// main provisioner. If delete fails, immediately unfreeze that process.
	accepted := false
	defer func() {
		if !accepted {
			s.inspect(t, pod, "resume")
		}
	}()
	s.inspect(t, pod, "stop:"+digest)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	path := "/api/v1/namespaces/" + s.namespace + "/pods/" + url.PathEscape(pod.Name)
	opts, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "DeleteOptions", "gracePeriodSeconds": 0,
		"preconditions": map[string]string{"uid": pod.UID},
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := apitest.KubectlCommand(ctx, s.namespace, "delete", "--raw", path, "-f", "-")
	cmd.Stdin = bytes.NewReader(opts)
	if err := cmd.Run(); err != nil {
		t.Fatalf("UID-conditional Pod deletion failed: %v", err)
	}
	accepted = true
	t.Log("submitted UID-conditional zero-grace replacement with shutdown backup disabled")
	fresh := s.pod(t, pod.UID, 4*time.Minute)
	if fresh.UID == pod.UID || fresh.Name == pod.Name || fresh.ClaimUID != pod.ClaimUID || fresh.Claim != pod.Claim || fresh.OwnerUID != pod.OwnerUID {
		t.Fatal("expected a different Pod of the same ReplicaSet on the original PVC")
	}
	t.Logf("replacement %s (Pod UID %s, PVC UID %s)", fresh.Name, fresh.UID, fresh.ClaimUID)
	return fresh
}

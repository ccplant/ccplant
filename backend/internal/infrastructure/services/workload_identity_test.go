package services

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	corev1 "k8s.io/api/core/v1"
)

func TestBuildDeploymentAppliesOnlyBoundWorkloadIdentity(t *testing.T) {
	profile := workloadIdentityProfile{
		WorkloadIdentityPolicy: core.WorkloadIdentityPolicy{AllowedTeams: []string{"example/data"}},
		ServiceAccountName:     "analytics-runner",
		Env:                    []corev1.EnvVar{{Name: "AWS_ROLE_ARN", Value: "arn:aws:iam::123456789012:role/analytics"}},
		VolumeMounts:           []corev1.VolumeMount{{Name: "wif", MountPath: "/var/run/wif", ReadOnly: true}},
		Volumes: []corev1.Volume{{
			Name: "wif",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
				ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "sts.amazonaws.com", Path: "token"},
			}}}},
		}},
	}
	raw, err := json.Marshal(map[string]workloadIdentityProfile{"analytics": profile})
	require.NoError(t, err)
	t.Setenv("AGENTAPI_K8S_WORKLOAD_IDENTITY_PROFILES", string(raw))
	manager := newPodTemplateTestManager("")
	revision, err := manager.AuthorizeWorkloadIdentity(core.WorkloadIdentitySubject{
		Profile: "analytics", Scope: core.SubjectTeam, UserID: "alice", TeamID: "example/data",
	})
	require.NoError(t, err)

	session := newPodTemplateTestSession()
	plain, err := manager.buildDeployment(t.Context(), session, session.Request())
	require.NoError(t, err)
	require.NotEqual(t, profile.ServiceAccountName, plain.Spec.Template.Spec.ServiceAccountName)
	for _, volume := range plain.Spec.Template.Spec.Volumes {
		require.NotEqual(t, "wif", volume.Name)
	}

	session.workloadIdentity = &core.WorkloadIdentityRunner{Profile: "analytics", Revision: revision}
	deployment, err := manager.buildDeployment(t.Context(), session, session.Request())
	require.NoError(t, err)
	pod := deployment.Spec.Template.Spec
	require.Equal(t, profile.ServiceAccountName, pod.ServiceAccountName)
	require.Equal(t, boolPtr(false), pod.AutomountServiceAccountToken)
	require.Contains(t, pod.Volumes, profile.Volumes[0])
	for _, container := range pod.Containers {
		if container.Name == "agentapi" {
			require.Contains(t, container.Env, profile.Env[0])
			require.Contains(t, container.VolumeMounts, profile.VolumeMounts[0])
		} else {
			require.NotContains(t, container.VolumeMounts, profile.VolumeMounts[0])
		}
	}

	session.workloadIdentity.Revision = "obsolete"
	_, err = manager.buildDeployment(t.Context(), session, session.Request())
	require.ErrorContains(t, err, "revision no longer matches")
}

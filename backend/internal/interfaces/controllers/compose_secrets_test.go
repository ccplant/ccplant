package controllers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestComposeSecretsWithoutDecryption(t *testing.T) {
	const doc = `{"name":"alice","unrelated":true,"secret_settings":[
 {"id":"a","version":2,"encrypted_values":{"x":{"v":"opaque-a","kid":"unavailable","alg":"unknown"}}},
 {"id":"b","version":1,"encrypted_values":{"y":{"v":"opaque-b","kid":"other"}}},
 {"id":"system:environment","version":2,"encrypted_values":{"x":{"v":"reserved"}}}]}`
	const body = `{"outputs":[
 {"name":"merged","tags":["project"],"keys":{"TOKEN":{"secret_id":"a","version":2,"key":"x"},"CONFIG":{"secret_id":"b","version":1,"key":"y"}},"projections":[{"key":"TOKEN","type":"env","env_name":"TOKEN"}]},
 {"name":"copy","keys":{"renamed":{"secret_id":"a","version":2,"key":"x"}}}]}`
	name := repositories.SettingsSecretPrefix + "alice"
	client := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Data: map[string][]byte{repositories.SecretKeySettings: []byte(doc)}})
	ctrl := NewSettingsController(repositories.NewKubernetesSettingsRepository(client, "default"), nil)
	call := func(payload, owner string) (*httptest.ResponseRecorder, error) {
		req := httptest.NewRequest("POST", "/", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		ec := echo.New().NewContext(req, rec)
		ec.SetParamNames("name")
		ec.SetParamValues(owner)
		authenticateSecretRequest(t, ec, createTestUser("alice", false))
		return rec, ctrl.ComposeSecrets(ec)
	}
	read := func() []byte {
		stored, err := client.CoreV1().Secrets("default").Get(context.Background(), name, metav1.GetOptions{})
		require.NoError(t, err)
		return stored.Data[repositories.SecretKeySettings]
	}
	_, err := call(body, "bob")
	require.ErrorIs(t, err, echo.ErrForbidden)
	for _, invalid := range []string{
		strings.Replace(body, `"renamed":{"secret_id":"a","version":2`, `"renamed":{"secret_id":"a","version":1`, 1),
		strings.Replace(body, `"key":"y"`, `"key":"missing"`, 1),
		strings.Replace(body, `"secret_id":"a"`, `"secret_id":"system:environment"`, 1),
		strings.Replace(body, `"env_name":"TOKEN"`, `"env_name":"bad name"`, 1),
	} {
		_, err := call(invalid, "alice")
		require.Error(t, err)
		require.JSONEq(t, doc, string(read()))
	}
	rec, err := call(body, "alice")
	require.NoError(t, err)
	require.Equal(t, 201, rec.Code)
	require.NotContains(t, rec.Body.String(), "opaque")
	require.Contains(t, rec.Body.String(), `"keys":["CONFIG","TOKEN"]`)
	var got struct {
		Unrelated bool
		Secrets   []struct {
			Encrypted   map[string]json.RawMessage  `json:"encrypted_values"`
			Projections []entities.SecretProjection `json:"projections"`
		} `json:"secret_settings"`
	}
	require.NoError(t, json.Unmarshal(read(), &got))
	require.True(t, got.Unrelated)
	require.Len(t, got.Secrets, 5)
	require.JSONEq(t, `{"v":"opaque-a","kid":"unavailable","alg":"unknown"}`, string(got.Secrets[3].Encrypted["TOKEN"]))
	require.JSONEq(t, `{"v":"opaque-b","kid":"other"}`, string(got.Secrets[3].Encrypted["CONFIG"]))
	require.Equal(t, got.Secrets[0].Encrypted["x"], got.Secrets[4].Encrypted["renamed"])
	require.Len(t, got.Secrets[3].Projections, 1)
}

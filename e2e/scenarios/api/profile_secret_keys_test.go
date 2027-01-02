//go:build e2e

package api_test

import (
	"net/url"
	"slices"
	"testing"
)

func TestProfileSecretKeys(t *testing.T) {
	api, _ := githubFixtureServer(t)
	c := api.WithBearer("gho_fixture_admin")
	var user struct {
		ID string `json:"principal_id"`
	}
	request(t, c, "GET", "/user/info", nil, &user, 200)
	var secret struct {
		ID string `json:"id"`
	}
	request(t, c, "POST", "/settings/"+url.PathEscape(user.ID)+"/secrets", map[string]any{
		"name": "bundle", "values": map[string]string{"FILE": "one", "TOKEN": "two", "OTHER": "three"},
	}, &secret, 201)

	config := func(keys ...string) map[string]any {
		return map[string]any{"secret_ids": []string{secret.ID}, "secret_keys": map[string][]string{secret.ID: keys}}
	}
	var created struct {
		ID string `json:"id"`
	}
	request(t, c, "POST", "/session-profiles", map[string]any{"name": "key-test", "scope": "user", "config": config("TOKEN", "FILE")}, &created, 201)
	path := "/session-profiles/" + url.PathEscape(created.ID)
	check := func(want ...string) {
		t.Helper()
		var profile struct {
			Config struct {
				Keys map[string][]string `json:"secret_keys"`
			} `json:"config"`
		}
		request(t, c, "GET", path, nil, &profile, 200)
		if !slices.Equal(profile.Config.Keys[secret.ID], want) {
			t.Fatal("saved key selection differs from request")
		}
	}
	check("TOKEN", "FILE")
	for _, keys := range [][]string{{}, {"UNKNOWN"}, {""}} {
		request(t, c, "PUT", path, map[string]any{"config": config(keys...)}, nil, 400)
	}
	check("TOKEN", "FILE")
	request(t, c, "PUT", path, map[string]any{"config": config("FILE")}, nil, 200)
	check("FILE")
}

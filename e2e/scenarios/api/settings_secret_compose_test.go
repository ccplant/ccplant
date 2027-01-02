//go:build e2e

package api_test

import (
	"net/url"
	"slices"
	"testing"
)

func TestSettingsSecretCompose(t *testing.T) {
	api, _ := githubFixtureServer(t)
	c := api.WithBearer("gho_fixture_admin")
	var user struct {
		ID string `json:"principal_id"`
	}
	request(t, c, "GET", "/user/info", nil, &user, 200)
	if user.ID == "" {
		t.Fatal("missing principal")
	}
	path := "/settings/" + url.PathEscape(user.ID) + "/secrets"
	type secret struct {
		ID     string            `json:"id"`
		Keys   []string          `json:"keys"`
		Values map[string]string `json:"values"`
	}
	type response struct {
		Secrets []secret `json:"secrets"`
	}
	create := func(name string, values map[string]string) string {
		var s secret
		request(t, c, "POST", path, map[string]any{"name": name, "values": values}, &s, 201)
		if s.ID == "" {
			t.Fatal("missing source")
		}
		return s.ID
	}
	a := create("first", map[string]string{"a": "one", "b": "two"})
	b := create("second", map[string]string{"c": "three"})
	ref := func(id, key string) map[string]any { return map[string]any{"secret_id": id, "key": key, "version": 1} }
	last := ref(a, "b")
	payload := map[string]any{"outputs": []any{
		map[string]any{"name": "merged", "keys": map[string]any{"X": ref(a, "a"), "Y": ref(b, "c")}},
		map[string]any{"name": "split", "keys": map[string]any{"Z": last}},
		map[string]any{"name": "copy", "keys": map[string]any{"COPY": ref(a, "a")}},
	}}
	check := func(count int) map[string][]string {
		var list response
		request(t, c, "GET", path, nil, &list, 200)
		if len(list.Secrets) != count {
			t.Fatalf("got %d Secrets, want %d", len(list.Secrets), count)
		}
		keys := map[string][]string{}
		for _, s := range list.Secrets {
			if s.Values != nil {
				t.Fatal("unexpected values")
			}
			keys[s.ID] = s.Keys
		}
		return keys
	}
	last["version"] = 2
	request(t, c, "POST", path+"/compose", payload, nil, 409)
	check(2)
	last["version"] = 1
	var got response
	request(t, c, "POST", path+"/compose", payload, &got, 201)
	if len(got.Secrets) != 3 {
		t.Fatal("expected three outputs")
	}
	keys := check(5)
	if !slices.Equal(keys[a], []string{"a", "b"}) || !slices.Equal(keys[b], []string{"c"}) {
		t.Fatal("source changed")
	}
	for i, want := range [][]string{{"X", "Y"}, {"Z"}, {"COPY"}} {
		s := got.Secrets[i]
		if s.Values != nil || !slices.Equal(keys[s.ID], want) || !slices.Equal(s.Keys, want) {
			t.Fatalf("unexpected output %d", i)
		}
	}
}

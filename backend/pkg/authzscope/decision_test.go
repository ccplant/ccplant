package authzscope

import "testing"

func TestScopeAuthorization(t *testing.T) {
	user, team := UserScope("same-id"), TeamScope("same-id")
	if !Allows(user, team, user) || !Allows(team, user, team) {
		t.Fatal("exact grant was denied")
	}
	if Allows(user, team) || Allows(team, user) {
		t.Fatal("a grant from a different scope was accepted")
	}
	if Allows(UserScope(""), TeamScope(""), UserScope("")) || Allows(team) {
		t.Fatal("a missing scope or grant was accepted")
	}
}

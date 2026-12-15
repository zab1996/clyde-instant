package pms

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// A real server tells the apps the owner has Plex Pass; without it friends
// away from home are asked for a Remote Watch Pass (Stormy, 2026-12-12).
func TestRootShowsOwnersPlexPass(t *testing.T) {
	get := func(s *Server, path string) map[string]any {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Plex-Token", "test")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var out map[string]map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v: %s", path, err, rec.Body.String())
		}
		for _, v := range out {
			return v
		}
		return nil
	}
	s := testServer()
	if root := get(s, "/"); root["myPlexSubscription"] != false || root["ownerFeatures"] != "" {
		t.Fatalf("no subscription known: %v %v", root["myPlexSubscription"], root["ownerFeatures"])
	}
	s.OwnerSubscription = func() (bool, []string) { return true, []string{"uuid-1", "content_filter"} }
	root := get(s, "/")
	if root["myPlexSubscription"] != true || root["ownerFeatures"] != "uuid-1,content_filter" {
		t.Fatalf("root: %v %v", root["myPlexSubscription"], root["ownerFeatures"])
	}
	acct := get(s, "/myplex/account")
	if acct["subscriptionActive"] != true || acct["subscriptionState"] != "Active" || acct["subscriptionFeatures"] != "uuid-1,content_filter" {
		t.Fatalf("myplex/account: %v", acct)
	}
}

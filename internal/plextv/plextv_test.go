package plextv

import "testing"

// Shape of a claim/exchange reply: the account token is an attribute, the
// server token a child element. Values are made up.
const claimReply = `<?xml version="1.0" encoding="UTF-8"?>
<user email="owner@example.com" id="881054264" username="owner" authenticationToken="ACCOUNTTOKEN">
  <subscription active="0" status="Inactive" plan=""/>
  <authentication-token>SERVERTOKEN</authentication-token>
</user>`

func TestClaimKeepsServerTokenNotAccountToken(t *testing.T) {
	o, err := parseClaimResponse([]byte(claimReply))
	if err != nil {
		t.Fatal(err)
	}
	if o.Token != "SERVERTOKEN" {
		t.Errorf("token = %q, want the <authentication-token> element", o.Token)
	}
	if o.ID != 881054264 || o.Username != "owner" {
		t.Errorf("owner = %+v", o)
	}
}

func TestClaimWithoutServerTokenFails(t *testing.T) {
	if _, err := parseClaimResponse([]byte(`<user id="1" authenticationToken="ACCOUNTTOKEN"/>`)); err == nil {
		t.Error("an account-token-only reply must not be accepted as a claim")
	}
}

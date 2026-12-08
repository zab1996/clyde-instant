package debrid

import "net/http"

// trackClient is where mediastorm counted API usage per provider. Clyde Instant does
// not track usage yet, so the client is returned unchanged.
func trackClient(c *http.Client, provider, purpose string) *http.Client { return c }

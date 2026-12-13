package engine

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDesktopStandaloneIngress(t *testing.T) {
	for _, tc := range []struct {
		peer, host, origin string
		ok                 bool
	}{
		{"127.0.0.1:4231", "127.0.0.1:9188", "", true},
		{"[::1]:4231", "localhost:9188", "", true},
		{"192.0.2.1:4231", "127.0.0.1:9188", "", false},
		{"127.0.0.1:4231", "fixture.example:9188", "", false},
		{"127.0.0.1:4231", "127.0.0.1:9188", "https://fixture.example", false},
	} {
		request := httptest.NewRequest(http.MethodPost, "/call", nil)
		request.RemoteAddr, request.Host = tc.peer, tc.host
		request.Header.Set("Origin", tc.origin)
		if got := localDesktopCall(request); got != tc.ok {
			t.Errorf("peer=%s host=%s origin=%s: got %t, want %t", tc.peer, tc.host, tc.origin, got, tc.ok)
		}
	}
}

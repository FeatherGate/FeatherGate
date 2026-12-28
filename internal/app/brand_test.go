package app

import (
	"bytes"
	"testing"

	"github.com/FeatherGate/FeatherGate/assets/brand"
)

func TestConsoleBrandAssets(t *testing.T) {
	srv := testServer(t, testStore(t))
	get := func(host, method, path string, wantStatus int) []byte {
		t.Helper()
		w := request(srv.Handler(), method, path, host, "", nil)
		if w.Code != wantStatus {
			t.Fatalf("%s %s%s status %d", method, host, path, w.Code)
		}
		return w.Body.Bytes()
	}
	html := get(srv.cfg.AdminHost, "GET", "/", 200)
	if !bytes.Contains(html, []byte("FeatherGate")) {
		t.Fatal("embedded admin page is missing its product name")
	}
	for _, tc := range []struct{ name, mime string }{
		{"favicon.svg", "image/svg+xml"},
		{"favicon.ico", "image/x-icon"},
		{"apple-touch-icon.png", "image/png"},
	} {
		path := "/" + tc.name
		if !bytes.Contains(html, []byte(`href="`+path+`"`)) {
			t.Fatalf("missing icon link %s", path)
		}
		icon, err := brand.Icons.ReadFile(tc.name)
		if err != nil || len(icon) == 0 {
			t.Fatalf("missing embedded asset %s", path)
		}
		w := request(srv.Handler(), "GET", path, srv.cfg.AdminHost, "", nil)
		if w.Code != 200 || w.Header().Get("Content-Type") != tc.mime || !bytes.Equal(w.Body.Bytes(), icon) {
			t.Fatalf("wrong console icon or MIME type for %s", path)
		}
		if len(get(srv.cfg.AdminHost, "HEAD", path, 200)) != 0 {
			t.Fatalf("HEAD returned a body for %s", path)
		}
		get(srv.cfg.APIHost, "GET", path, 404)
		get("other.invalid", "GET", path, 404)
	}
}

func TestSelfHostedProbeHasNoAccountRequest(t *testing.T) {
	if _, ok := probeProfileFor("unknown-gateway"); ok {
		t.Fatal("unrelated preset inherited the local account note")
	}
	p, ok := probeProfileFor("feathergate")
	if !ok || p.Account != nil || p.Protocol != ProtocolOpenAI || p.NoteCode != "balance_unavailable.feathergate" {
		t.Fatal("unexpected self-hosted profile")
	}
}

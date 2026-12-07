// SPDX-License-Identifier: EUPL-1.2

package core_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core"
)

func TestTheProxyNeverDialsAnInternalAddressUnlessAllowed(t *testing.T) {
	refuse := core.OutboundControl(nil)
	for _, address := range []string{
		"127.0.0.1:80", "10.1.2.3:443", "172.16.0.1:443", "192.168.1.1:443", "169.254.169.254:80",
		"100.64.0.1:443", "0.0.0.0:80", "[::1]:80", "[fd00::1]:443", "[fe80::1]:443", "[::ffff:127.0.0.1]:80",
	} {
		if err := refuse("tcp", address, nil); err == nil {
			t.Errorf("%s was allowed", address)
		}
	}
	for _, address := range []string{"8.8.8.8:443", "[2001:4860:4860::8888]:443"} {
		if err := refuse("tcp", address, nil); err != nil {
			t.Errorf("%s was refused: %v", address, err)
		}
	}
	allow := core.OutboundControl([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	if err := allow("tcp", "10.1.2.3:443", nil); err != nil {
		t.Errorf("an allowed network was refused: %v", err)
	}
	if err := allow("tcp", "192.168.1.1:443", nil); err == nil {
		t.Error("the allow list opened another network")
	}
}

func TestAClientWithTheControlCannotReachALoopbackRemote(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer remote.Close()
	get := func(allowed []netip.Prefix) error {
		client := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Control: core.OutboundControl(allowed)}).DialContext}}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, remote.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		client.CloseIdleConnections()
		return err
	}
	if err := get(nil); err == nil {
		t.Error("a loopback remote was reached")
	}
	if err := get([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}); err != nil {
		t.Errorf("an allowed loopback remote was refused: %v", err)
	}
}

func TestAnAllowedRemoteCannotRedirectTheProxyToAnInternalAddress(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip("no second loopback address:", err)
	}
	internal := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	internal.Listener = ln
	internal.Start()
	defer internal.Close()
	remote := httptest.NewServer(http.RedirectHandler(internal.URL+"/latest/meta-data", http.StatusFound))
	defer remote.Close()
	allowed := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	client := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Control: core.OutboundControl(allowed)}).DialContext}}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, remote.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("the redirect to %s was followed: %s", internal.URL, resp.Status)
	}
}

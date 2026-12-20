package player

import (
	"bytes"
	"context"
	"io"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestOrderShareAddrsPutsDefaultRouteFirstThenPrivate(t *testing.T) {
	in := []ShareAddr{
		{IP: "127.0.0.1", Iface: "lo"},
		{IP: "100.82.164.25", Iface: "tailscale0"},
		{IP: "169.254.3.4", Iface: "eth1"}, // link-local: unreachable from a TV
		{IP: "172.17.0.1", Iface: "docker0"},
		{IP: "192.168.1.20", Iface: "wlan0"},
		{IP: "192.168.1.20", Iface: "wlan0"},
		{IP: "not-an-ip", Iface: "x"},
	}
	got := orderShareAddrs(in, "192.168.1.20")
	want := []ShareAddr{
		{IP: "192.168.1.20", Iface: "wlan0"},
		{IP: "172.17.0.1", Iface: "docker0"},
		{IP: "100.82.164.25", Iface: "tailscale0"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("orderShareAddrs = %v, want %v", got, want)
	}

	// Interfaces unreadable (Android): the default-route address still shows.
	if got := orderShareAddrs(nil, "10.0.0.5"); !reflect.DeepEqual(got, []ShareAddr{{IP: "10.0.0.5"}}) {
		t.Fatalf("default route alone = %v", got)
	}
	// No default route (offline LAN): private networks lead.
	got = orderShareAddrs([]ShareAddr{{IP: "100.82.164.25", Iface: "tailscale0"}, {IP: "10.0.0.5", Iface: "eth0"}}, "")
	if got[0].IP != "10.0.0.5" || len(got) != 2 {
		t.Fatalf("without a default route private must lead: %v", got)
	}
}

func TestPickShareAddrPrefersIPThenInterfaceThenDefault(t *testing.T) {
	addrs := []ShareAddr{
		{IP: "172.28.103.148", Iface: "eth0"},
		{IP: "100.82.164.25", Iface: "tailscale0"},
		{IP: "192.168.1.30", Iface: "wlan0"},
	}
	cases := []struct {
		ip, iface, want string
	}{
		{"", "", "172.28.103.148"},
		{"100.82.164.25", "tailscale0", "100.82.164.25"},
		{"192.168.1.20", "wlan0", "192.168.1.30"}, // DHCP moved the address
		{"10.9.9.9", "tun0", "172.28.103.148"},    // network gone: default route
		{" 100.82.164.25 ", "", "100.82.164.25"},
	}
	for _, c := range cases {
		a, ok := PickShareAddr(addrs, c.ip, c.iface)
		if !ok || a.IP != c.want {
			t.Errorf("PickShareAddr(%q, %q) = %v %v, want %s", c.ip, c.iface, a, ok, c.want)
		}
	}
	if _, ok := PickShareAddr(nil, "1.2.3.4", ""); ok {
		t.Fatalf("no addresses must report !ok")
	}
	if i := ShareAddrIndex(addrs, "10.9.9.9", "tun0"); i != -1 {
		t.Fatalf("a missing preference must give -1, got %d", i)
	}
	if s := (ShareAddr{IP: "1.2.3.4", Iface: "eth0"}).String(); s != "1.2.3.4 (eth0)" {
		t.Fatalf("String = %q", s)
	}
	if s := (ShareAddr{Iface: "wlan0"}).String(); s != "wlan0" {
		t.Fatalf("String without IP = %q", s)
	}
}

func TestLANSessionSwitchesTheSharedIP(t *testing.T) {
	data := pattern(4096, 3)
	lib := &Library{Items: []Item{{
		Name: "ep01.mkv", Size: int64(len(data)),
		OpenAt: func(_ context.Context, off int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data[off:])), nil
		},
	}, {
		Name: "ep02.mkv", Size: int64(len(data)),
		OpenAt: func(_ context.Context, off int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data[off:])), nil
		},
	}}}
	sess, err := Serve(context.Background(), lib, ServeOptions{Bind: "lan", ShareIP: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if !sess.Shared() || !sess.ShareIPSelectable() {
		t.Fatalf("a lan bind must be shared and let the IP be picked")
	}
	hostOf := func(u string) string {
		t.Helper()
		pu, err := url.Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		return pu.Hostname()
	}
	if sess.ShareIP() != "192.0.2.10" || hostOf(sess.ShareItemURL(0)) != "192.0.2.10" {
		t.Fatalf("ShareIP option must reach the URLs: %s %s", sess.ShareIP(), sess.ShareItemURL(0))
	}
	pu, _ := url.Parse(sess.ShareItemURL(0))
	port := pu.Port()
	if port == "" || port == "0" {
		t.Fatalf("shared URL must carry the listening port: %s", sess.ShareItemURL(0))
	}

	if !sess.SetShareIP("100.82.164.25") {
		t.Fatalf("SetShareIP must apply on a lan bind")
	}
	for _, u := range []string{sess.ShareItemURL(1), sess.SharePlaylistURL(1), sess.IndexURL()} {
		if !strings.HasPrefix(u, "http://100.82.164.25:"+port+"/") {
			t.Fatalf("shared URL must follow the picked IP and keep the port: %s", u)
		}
	}
	if !sess.SetShareIP("fd7a::1") || !strings.HasPrefix(sess.ShareItemURL(0), "http://[fd7a::1]:"+port+"/") {
		t.Fatalf("IPv6 share addresses need brackets: %s", sess.ShareItemURL(0))
	}
	if sess.SetShareIP("0.0.0.0") || sess.SetShareIP("tailscale0") || sess.ShareIP() != "fd7a::1" {
		t.Fatalf("unusable addresses must be refused and leave the URLs alone: %s", sess.ShareIP())
	}
	// This device keeps using loopback, whatever the shared IP.
	resp, body := get(t, "GET", sess.ItemURL(1), "")
	if resp.StatusCode != 200 || !bytes.Equal(body, data) {
		t.Fatalf("local URL must still serve: %d", resp.StatusCode)
	}

	local, err := Serve(context.Background(), &Library{Items: lib.Items}, ServeOptions{ShareIP: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	before := local.ShareItemURL(0)
	if local.ShareIPSelectable() || local.SetShareIP("192.0.2.10") || local.ShareItemURL(0) != before || hostOf(before) != "127.0.0.1" {
		t.Fatalf("a local-only server must not switch its shared IP: %s", local.ShareItemURL(0))
	}
}

package handler

import "testing"

func TestPublicIPv4(t *testing.T) {
	for remote, want := range map[string]string{"8.8.8.8:0": "8.8.8.8", "[::ffff:8.8.8.8]:1": "8.8.8.8", "[2001:db8::1]:0": "", "192.168.1.2:80": "", "127.0.0.1:80": "", "": ""} {
		got := ""
		if ip := publicIPv4(remote); ip != nil {
			got = *ip
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", remote, got, want)
		}
	}
}

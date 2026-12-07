package browser

import (
	"net/netip"
	"testing"
)

func TestRestrictedAddress(t *testing.T) {
	for _, tc := range []struct {
		restricted bool
		addresses  []string
	}{
		{true, []string{
			"0.0.0.0", "127.0.0.2", "10.0.0.1", "172.16.0.1", "192.168.1.1",
			"169.254.0.1", "100.64.0.0", "100.127.255.255", "::", "::1",
			"fd00::1", "fc00::1", "fe80::1%en0", "ff02::1",
			"::ffff:0.0.0.0", "::ffff:127.0.0.1", "::ffff:192.168.1.1",
			"64:ff9b::7f00:1", "64:ff9b:1::1", "::ffff:100.64.0.1", "::ffff:169.254.0.1",
			"0.1.2.3", "192.0.0.1", "198.18.0.1", "198.19.255.255", "240.0.0.1", "fec0::1", "::ffff:198.18.0.1",
		}},
		{false, []string{
			"1.1.1.1", "100.63.255.255", "100.128.0.0", "172.32.0.1", "192.0.1.1", "198.20.0.1", "223.255.255.254",
			"64:ff9b::808:808", "::ffff:8.8.8.8", "2606:4700:4700::1111",
		}},
	} {
		for _, address := range tc.addresses {
			if got := restrictedAddress(netip.MustParseAddr(address)); got != tc.restricted {
				t.Errorf("restrictedAddress(%s) = %t, want %t", address, got, tc.restricted)
			}
		}
	}
}

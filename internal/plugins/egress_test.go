package plugins

import "testing"

func TestEgressRefusesNonPublicAddresses(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:443": false, "[::1]:443": false, "10.1.2.3:443": false, "192.168.1.1:443": false, "172.16.0.9:443": false,
		"169.254.169.254:443": false, "[fe80::1]:443": false, "0.0.0.0:443": false, "100.64.1.1:443": false, "[::ffff:127.0.0.1]:443": false,
		"[fd00::1]:443": false, "93.184.216.34:443": true, "[2606:2800:220:1::248]:443": true,
	} {
		if err := publicOnly("tcp", addr, nil); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

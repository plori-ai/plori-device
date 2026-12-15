package devicewire

import "testing"

func TestValidReturnURI(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://plori.ai/app/connection-return":                      true,
		"https://plori.ai/app/callback":                               false,
		"https://plori.ai/app/connection-return?x=1":                  false,
		"https://plori.ai/app/connection-return#fragment":             false,
		"https://plori.ai.example.org/app/connection-return":          false,
		"http://plori.ai/app/connection-return":                       false,
		"http://127.0.0.1:49152/plori-desktop/connected":              true,
		"http://127.0.0.1:1024/plori-desktop/connected":               true,
		"http://127.0.0.1:65535/plori-desktop/connected":              true,
		"http://127.0.0.1:1023/plori-desktop/connected":               false,
		"http://127.0.0.1:65536/plori-desktop/connected":              false,
		"http://127.0.0.1:080/plori-desktop/connected":                false,
		"http://127.0.0.1/plori-desktop/connected":                    false,
		"https://127.0.0.1:49152/plori-desktop/connected":             false,
		"http://localhost:49152/plori-desktop/connected":              false,
		"http://[::1]:49152/plori-desktop/connected":                  false,
		"http://127.0.0.2:49152/plori-desktop/connected":              false,
		"http://evil.example:49152/plori-desktop/connected":           false,
		"http://user@127.0.0.1:49152/plori-desktop/connected":         false,
		"http://127.0.0.1:49152/plori-desktop/connected?x=1":          false,
		"http://127.0.0.1:49152/plori-desktop/connected#x":            false,
		"http://127.0.0.1:49152/plori-desktop/connected/":             false,
		"http://127.0.0.1:49152/plori-desktop/callback":               false,
		"http://127.0.0.1:49152/plori-desktop%2Fconnected":            false,
		"http://127.0.0.1:49152@evil.example/plori-desktop/connected": false,
		"": false,
	} {
		if got := ValidReturnURI(raw); got != want {
			t.Errorf("ValidReturnURI(%q) = %v, want %v", raw, got, want)
		}
	}
}

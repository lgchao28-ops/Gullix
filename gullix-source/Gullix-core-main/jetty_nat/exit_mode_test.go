package JettyNat

import "testing"

func TestIsExitTunRequest(t *testing.T) {
	if !isExitTunRequest([]string{"10.240.1.0/24", exitTunMarker}) {
		t.Fatal("exit marker was not detected")
	}
	if isExitTunRequest([]string{"10.240.1.0/24"}) {
		t.Fatal("ordinary TUN request was treated as an exit request")
	}
}

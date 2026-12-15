package proc

import (
	"net"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// A real listening socket, not a DNS failure or an absent server.
func TestOfflineLauncher(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unsupported platform")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires python3")
	}
	const launcher = "../../scripts/offline"
	if out, err := exec.Command(launcher, "true").CombinedOutput(); err != nil {
		if runtime.GOOS == "linux" {
			t.Skipf("network namespaces unavailable: %s", out)
		}
		t.Fatal(err, string(out))
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	c, err := net.DialTimeout("tcp4", listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	code := `import socket,sys
s=socket.socket()
s.settimeout(1)
try:
    s.connect(("127.0.0.1",int(sys.argv[1])))
except OSError:
    print("blocked")
else:
    sys.exit("connected")
`
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	out, err := exec.Command(launcher, "sh", "-c", `exec "$@"`, "probe", python, "-c", code, port).CombinedOutput()
	if err != nil || string(out) != "blocked\n" {
		t.Fatalf("%v: %s", err, out)
	}
}

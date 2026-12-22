package archive

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sharkusmanch/protect-clips/internal/clipname"
	"github.com/sharkusmanch/protect-clips/internal/event"
)

// obscure returns a password as rclone's configuration wants it.
func obscure(t *testing.T, r Rclone, password string) string {
	t.Helper()
	out, err := exec.Command(r.Bin, "obscure", password).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// serve lets rclone itself be the server, so that no account and no network is needed. It returns the port.
func serve(t *testing.T, r Rclone, protocol, folder string, args ...string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.CommandContext(t.Context(), r.Bin, append([]string{"serve", protocol, folder, "--addr", addr, "--config", os.DevNull, "--dir-cache-time", "0s"}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "XDG_CACHE_HOME="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			_, port, _ := net.SplitHostPort(addr)
			return port
		}
	}
	t.Fatalf("rclone serve %s did not start", protocol)
	return ""
}

// Every kind of remote must do, not only the one we happen to use: a plain folder, encrypted names, an
// object store without real folders, and two file servers.
func TestEveryKindOfRemote(t *testing.T) {
	t.Parallel()
	for name, section := range map[string]func(t *testing.T, r Rclone, dir string) (config, root string){
		"local": func(_ *testing.T, _ Rclone, dir string) (string, string) { return "", dir + "/clips" },
		"crypt": func(t *testing.T, r Rclone, dir string) (string, string) {
			return "[r]\ntype = crypt\nremote = " + dir + "\npassword = " + obscure(t, r, "a") + "\n", "r:/clips"
		},
		"s3": func(t *testing.T, r Rclone, dir string) (string, string) {
			port := serve(t, r, "s3", dir, "--auth-key", "key,secret")
			return "[r]\ntype = s3\nprovider = Rclone\nendpoint = http://127.0.0.1:" + port +
				"\naccess_key_id = key\nsecret_access_key = secret\nuse_multipart_uploads = false\n", "r:bucket/clips"
		},
		"webdav": func(t *testing.T, r Rclone, dir string) (string, string) {
			port := serve(t, r, "webdav", dir, "--user", "u", "--pass", "p")
			return "[r]\ntype = webdav\nvendor = rclone\nurl = http://127.0.0.1:" + port + "\nuser = u\npass = " + obscure(t, r, "p") + "\n", "r:clips"
		},
		"sftp": func(t *testing.T, r Rclone, dir string) (string, string) {
			port := serve(t, r, "sftp", dir, "--user", "u", "--pass", "p")
			return "[r]\ntype = sftp\nhost = 127.0.0.1\nport = " + port + "\nuser = u\npass = " + obscure(t, r, "p") + "\nshell_type = none\n", "r:clips"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := real(t)
			config, root := section(t, r, t.TempDir())
			if err := os.WriteFile(r.Config, []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			r.Root = root
			lifecycle(t, r)
		})
	}
}

// lifecycle does everything the service does, on a new archive.
func lifecycle(t *testing.T, r Rclone) {
	ctx := t.Context()
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	list := func(want ...string) {
		t.Helper()
		files, err := r.List(ctx)
		must("List", err)
		got := map[string]bool{}
		for _, f := range files {
			got[fmt.Sprintf("%s %d", f.Path, f.Size)] = true
		}
		for _, w := range want {
			if !got[w] {
				t.Errorf("%q is not in %v", w, got)
			}
		}
		if len(files) != len(want) {
			t.Errorf("List() = %v, want %q", got, want)
		}
	}
	must("Init", r.Init(ctx))
	must("CleanIncoming before any upload", r.CleanIncoming(ctx, 24*time.Hour))
	list()

	first, other := clip(), clip()
	// The longest name there is. Encryption makes names longer, and most file systems stop at 255 bytes.
	first.Kind = clipname.Kind(event.Event{Type: "smartDetectZone", Detections: strings.Fields("person vehicle animal package licensePlate face alrmSmoke")})
	first.Seconds, first.Short, first.LowRes = 3600, true, true
	other.EventID = "0123456789abcdef01234567"
	must("Put", r.Put(ctx, local(t, "first"), first))
	must("Put again", r.Put(ctx, local(t, "second one"), first))
	must("PutLost", r.PutLost(ctx, other, "gone"))
	other.Lost = true
	files, err := r.List(ctx)
	must("List", err)
	var record int64
	for _, f := range files {
		if f.Path == other.Path() {
			record = f.Size
		}
	}
	list(first.Path()+" 10", fmt.Sprint(other.Path(), " ", record))

	must("Init of an existing archive", r.Init(ctx))
	must("CleanIncoming", r.CleanIncoming(ctx, 24*time.Hour))
	must("Delete", r.Delete(ctx, first.Path()))
	list(fmt.Sprint(other.Path(), " ", record))
}

// On an object store every modification time costs a request, and we need none of them.
func TestListAsksForNoTimes(t *testing.T) {
	t.Parallel()
	args := filepath.Join(t.TempDir(), "args")
	if _, err := wrap(t, real(t), `echo "$*" >`+args+`; echo '[]'`).List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(args); !strings.Contains(string(got), "--no-modtime") {
		t.Errorf("rclone %s", got)
	}
}
